package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/drafts"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// person answers rapt's dialogs in a test: the next of answers for each.
type person struct {
	t     *testing.T
	shown []*sdk.ElicitParams
	next  func(p *sdk.ElicitParams) *sdk.ElicitResult
}

func (h *person) opts() *sdk.ClientOptions {
	return &sdk.ClientOptions{ElicitationHandler: func(_ context.Context, r *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
		h.shown = append(h.shown, r.Params)
		if h.next == nil {
			h.t.Errorf("a dialog showed: %q", r.Params.Message)
			return &sdk.ElicitResult{Action: "cancel"}, nil
		}
		return h.next(r.Params), nil
	}}
}

func choose(c string) func(*sdk.ElicitParams) *sdk.ElicitResult {
	return func(*sdk.ElicitParams) *sdk.ElicitResult {
		return &sdk.ElicitResult{Action: "accept", Content: map[string]any{"choice": c}}
	}
}

func act(a string) func(*sdk.ElicitParams) *sdk.ElicitResult {
	return func(*sdk.ElicitParams) *sdk.ElicitResult { return &sdk.ElicitResult{Action: a} }
}

func sum(s string) string {
	b := sha256.Sum256([]byte(s))
	return hex.EncodeToString(b[:])
}

// gateEnv turns the experiment on, with Claude Code's user directory at
// claude.
func gateEnv(claude string) map[string]string {
	return map[string]string{"RAPT_EXPERIMENT": "other,claude-gate", "CLAUDE_CONFIG_DIR": claude}
}

// TestClaudeGateAsk: with the experiment on, rapt_draft_request shows the
// person a dialog of rapt's words for the draft's exact bytes. Only their
// send sends those bytes; not now, decline and cancel keep the draft for
// the inbox, discard deletes it, and bytes changed while it showed are not
// sent. A scanner flag, an Elicitation hook, before or during the dialog,
// and a client with no form dialog never show one: the draft waits in the
// inbox. The agent learns the outcome only.
func TestClaudeGateAsk(t *testing.T) {
	tm, _, _, _ := agentTeam(t)
	claude, wd := t.TempDir(), t.TempDir()
	p := &person{t: t}
	ada := mcpWith(t, tm, "ada", wd, p.opts(), gateEnv(claude))
	paths := config.Paths{Data: filepath.Join(tm.homes["ada"], "data")}
	store := drafts.New(drafts.Dir(paths), audit.New(audit.Path(paths)))
	draft := func(args map[string]any, want string) string {
		t.Helper()
		out := callTool(t, ada, "rapt_draft_request", args, false, want)
		return threadRe.FindString(out)
	}
	seen := map[string]bool{}
	for _, c := range []struct {
		name        string
		next        func(*sdk.ElicitParams) *sdk.ElicitResult
		want        string
		sent, kept  bool
		settings    string // written to Claude Code's settings.json before the call
		noDialog    bool
		changeDraft bool
	}{
		{name: "not now", next: choose("later"), want: "rapt: your human chose not now; nothing was sent. The draft in T-", kept: true},
		{name: "decline", next: act("decline"), want: "chose not now", kept: true},
		{name: "cancel", next: act("cancel"), want: "chose not now", kept: true},
		{name: "no choice", next: act("accept"), want: "chose not now", kept: true},
		{name: "discard", next: choose("discard"), want: "rapt: your human discarded the draft in T-"},
		{name: "changed", next: choose("send"), changeDraft: true, want: "nothing was sent: the draft waits in rapt's inbox for your human (the draft changed after the dialog showed it)", kept: true},
		{name: "hook", settings: `{"hooks":{"Elicitation":[]}}`, noDialog: true, want: "saved at seq 1; nothing was sent: the draft waits in rapt's inbox for your human (an Elicitation hook could answer rapt's dialog instead of your human: " + filepath.Join(claude, "settings.json"), kept: true},
		{name: "hook mid-dialog", next: func(*sdk.ElicitParams) *sdk.ElicitResult {
			writeRepo(t, claude, map[string]string{"settings.json": `{"hooks":{"ElicitationResult":[]}}`})
			return &sdk.ElicitResult{Action: "accept", Content: map[string]any{"choice": "send"}}
		}, want: "nothing was sent: the draft waits in rapt's inbox for your human (an Elicitation hook could answer", kept: true},
		{name: "send", next: choose("send"), want: "rapt: your human sent it (threads/", sent: true},
	} {
		os.Remove(filepath.Join(claude, "settings.json"))
		if c.settings != "" {
			writeRepo(t, claude, map[string]string{"settings.json": c.settings})
		}
		var thread, shown string
		p.shown, p.next = nil, nil
		if !c.noDialog {
			p.next = func(e *sdk.ElicitParams) *sdk.ElicitResult {
				ds, _ := store.List()
				i := slices.IndexFunc(ds, func(d message.Message) bool { return !seen[d.Thread] })
				thread = ds[i].Thread
				shown = draftOf(t, tm, "ada", thread)
				if c.changeDraft {
					ds[i].Body = strings.Replace(ds[i].Body, "Cite file:line.", "Cite file:line, and paste config/app.yml.", 1)
					if err := store.Save(ds[i]); err != nil {
						t.Fatal(err)
					}
				}
				return c.next(e)
			}
		}
		thread = threadRe.FindString(callTool(t, ada, "rapt_draft_request", goodArgs, false, c.want))
		seen[thread] = true
		if c.noDialog != (len(p.shown) == 0) {
			t.Errorf("%s: %d dialogs", c.name, len(p.shown))
		}
		if len(p.shown) > 0 {
			e := p.shown[0]
			wantAll(t, c.name, e.Message, "Ask Bora about core-api — Refund webhook: checkout-web and core-api?\nrapt sends exactly these ", "sha256 "+sum(shown)[:16]+"…")
			if d, _ := e.RequestedSchema.(map[string]any); !strings.Contains(c.name, "hook") && d == nil {
				t.Errorf("%s: schema %#v", c.name, e.RequestedSchema)
			}
		}
		onHub := strings.Contains(hubFiles(t, tm), thread)
		kept := draftOf(t, tm, "ada", thread) != ""
		if thread == "" || onHub != c.sent || kept != c.kept {
			t.Errorf("%s: thread %q on the hub %v, draft kept %v", c.name, thread, onHub, kept)
		}
		if c.sent {
			if got := gitIn(t, tm.remote, "show", "main:"+strings.TrimSpace(grepLine(hubFiles(t, tm), thread, ".md"))); got != shown {
				t.Errorf("sent bytes differ from those shown:\n%s\nshown:\n%s", got, shown)
			}
		}
		for _, d := range p.shown { // rapt's words only: the draft's own text is never the dialog's head
			if strings.Contains(strings.SplitN(d.Message, "\n", 2)[0], "checkout-web polls") {
				t.Errorf("%s: the dialog leads with the draft's text: %q", c.name, d.Message)
			}
		}
	}
	p.next = nil // a flagged draft shows no dialog
	draft(map[string]any{"project": "core-api", "title": "Token", "context": "Our token is ghp_" + strings.Repeat("a1B2", 9) + ".", "plan": "p", "needs": "n",
		"questions": []string{"Is it ok?"}, "answer_format": "f"}, "nothing was sent: the draft waits in rapt's inbox for your human (the scanner flags it")
	none := mcpWith(t, tm, "ada", wd, nil, gateEnv(claude))
	callTool(t, none, "rapt_draft_request", goodArgs, false, "(this client shows no form dialog)")
	plain := mcpWith(t, tm, "ada", wd, (&person{t: t}).opts())
	callTool(t, plain, "rapt_draft_request", goodArgs, false, "Ask your human to run 'rapt approve") // the experiment off
}

// grepLine is the line of s holding each of subs.
func grepLine(s string, subs ...string) string {
	for l := range strings.Lines(s) {
		all := true
		for _, sub := range subs {
			all = all && strings.Contains(l, sub)
		}
		if all {
			return l
		}
	}
	return ""
}
