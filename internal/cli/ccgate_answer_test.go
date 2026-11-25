package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestClaudeGateAnswer: the research subagent's draft answer leaves Q2 to
// Bora. One dialog asks him for it, framing the question and the agent's
// note; his answer becomes [by_human] in the draft, every TODO(rapt) line
// gone, then the send dialog shows those bytes and his send sends them,
// without the agent's note. The answer field is the dialog's only field:
// typed text is [by_human], whatever else comes back; left empty, Q2 goes
// [not_found] and still open. His answer holding the agent's note goes to
// the inbox, and so does anything when he declines. Files rapt reads
// that change while the dialog is open, with no hook (another session's
// plugin lists), change nothing; a hook that appears keeps his answer in
// the draft, unsent.
func TestClaudeGateAnswer(t *testing.T) {
	const note = "Only the owner knows when refund events ship."
	answers := []map[string]any{
		{"id": "Q1", "status": "answered", "answer": "In advance().", "sources": []string{"src/refunds/job.go:40"}},
		{"id": "Q2", "status": "needs_human", "answer": note, "sources": []string{"src/refunds/model.go:3"}},
	}
	for _, c := range []struct {
		name          string
		answer        map[string]any              // in the dialog for Q2; nil declines it
		send          string                      // the choice in the send dialog; "" shows none
		during        func(claude, record string) // record: the start record of the claude the dialog is in
		want          string
		sent          bool
		inDraft, nope []string
	}{
		{name: "declined", want: "chose not now", inDraft: []string{"[needs_human]", "TODO(rapt) A2"}},
		{name: "the agent's note", answer: map[string]any{"answer": "Only the owner knows when refund events ship!"}, want: "the text holds the agent's note to you on A2",
			inDraft: []string{"**A2.** [by_human] Only the owner"}, nope: []string{"TODO(rapt)"}},
		{name: "left empty", answer: map[string]any{"answer": " \r\n"}, send: "later", want: "chose not now",
			inDraft: []string{"**A2.** [not_found]\n", "## Still open\n\nQ2\n"}, nope: []string{"TODO(rapt)", note}},
		{name: "by human", answer: map[string]any{"answer": "Yes, by March.\r\n\r\nWe add refund.paid first.  "}, send: "send", want: "rapt: your human sent it (threads/", sent: true},
		// A checkbox from an older dialog, or one Claude Code returns as
		// checked, changes nothing: typed text is the person's answer.
		{name: "typed, with a stray dontknow", answer: map[string]any{"answer": "Yes, by March.\r\n\r\nWe add refund.paid first.  ", "dontknow": true}, send: "send", want: "rapt: your human sent it (threads/", sent: true},
		{name: "another session", answer: map[string]any{"answer": "Yes, by March.\r\n\r\nWe add refund.paid first.  "}, send: "send", want: "rapt: your human sent it (threads/", sent: true,
			during: func(claude, _ string) {
				writeRepo(t, claude, map[string]string{"plugins/known_marketplaces.json": `{"m":{"installLocation":"/nowhere/m","lastUpdated":"2026-11-25T14:30:00Z"}}`,
					"skills/synced/x/manifest.json": `{"round":2}`, "skills/synced/x/SKILL.md": "---\nname: x\n---\nround 2\n", "settings.json": `{"hooks":{"PreToolUse":[]}}`})
			}},
		// A hook that could have answered: what came back may be its words,
		// so none of it goes into the draft.
		{name: "hook mid-dialog", answer: map[string]any{"answer": "Yes, by March."}, want: ": nothing was sent (a hook file could answer it: see 'rapt integration status'). Your human's answers were not kept: something other than them could have given them. The draft waits for your human in rapt's Inbox. Tell your human in one line, with no file path and no other command.",
			inDraft: []string{"**A2.** [needs_human]", "TODO(rapt) A2"}, nope: []string{"Yes, by March."},
			during: func(claude, _ string) {
				writeRepo(t, claude, map[string]string{"settings.json": `{"hooks":{"Elicitation":[]}}`})
			}},
		{name: "start hook mid-dialog", answer: map[string]any{"answer": "Yes, by March."}, want: ": nothing was sent (a hook file Claude Code read at its start could answer it: see 'rapt integration status', then restart claude). Your human's answers were not kept:",
			inDraft: []string{"**A2.** [needs_human]", "TODO(rapt) A2"}, nope: []string{"Yes, by March."},
			during: func(_, record string) {
				var r gateRecord
				if b, err := os.ReadFile(record); err != nil || json.Unmarshal(b, &r) != nil {
					t.Fatalf("read %s: %v", record, err)
				}
				r.Hook = "/x/settings.json"
				b, _ := json.Marshal(r)
				writeRepo(t, filepath.Dir(record), map[string]string{filepath.Base(record): string(b)})
			}},
		// Any other reason (here the start record gone) keeps them.
		{name: "session gone mid-dialog", answer: map[string]any{"answer": "Yes, by March."}, want: ": nothing was sent (this claude didn't start with rapt ui's settings alone). Your human's answers are saved in the draft, which waits for their OK in rapt's Inbox. Tell your human in one line, with no file path and no other command.",
			inDraft: []string{"**A2.** [by_human] Yes, by March.\n"}, nope: []string{"[needs_human]", "TODO(rapt)", note},
			during: func(_, record string) {
				if err := os.Remove(record); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tm, core, _, ask := agentTeam(t)
			thread := ask(reqBody)
			p := &person{t: t}
			claude := t.TempDir()
			writeRepo(t, claude, map[string]string{"plugins/installed_plugins.json": `{"version":2,"plugins":{}}`, "plugins/known_marketplaces.json": `{}`})
			env := gateEnv(t, tm, "bora", claude, "")
			record := filepath.Join(tm.homes["bora"], "data", "shim", env["RAPT_SHIM"], "gate", strconv.Itoa(os.Getppid()))
			var shown string
			p.next = func(e *sdk.ElicitParams) *sdk.ElicitResult {
				if len(p.shown) == 1 {
					wantAll(t, "the dialog for Q2", e.Message, "Ada asks core-api: Q2 is left to you.\nQ2. ", "rapt sends nothing before you confirm")
					props := e.RequestedSchema.(map[string]any)["properties"].(map[string]any)
					wantAll(t, "Q2's field", props["answer"].(map[string]any)["description"].(string), "in Ada's words: ", "The agent's note to you, its words, never sent: "+note, "Leave it empty if you don't know: Q2 goes as not found, still open.")
					if len(props) != 1 {
						t.Errorf("Q2's dialog has more than its answer field: %v", props)
					}
					if c.during != nil {
						c.during(claude, record)
					}
					if c.answer == nil {
						return &sdk.ElicitResult{Action: "decline"}
					}
					return &sdk.ElicitResult{Action: "accept", Content: c.answer}
				}
				shown = draftOf(t, tm, "bora", thread)
				wantAll(t, "the send dialog", e.Message, "Send your answer to Ada", "sha256 "+sum(shown)[:16])
				return &sdk.ElicitResult{Action: "accept", Content: map[string]any{"choice": c.send}}
			}
			bora := mcpWith(t, tm, "bora", core, p.opts(), env)
			callTool(t, bora, "rapt_draft_answer", map[string]any{"thread": thread, "answers": answers}, false, c.want)
			if want := map[bool]int{true: 2, false: 1}[c.send != ""]; len(p.shown) != want {
				t.Errorf("%d dialogs", len(p.shown))
			}
			files := hubFiles(t, tm)
			if strings.Contains(files, "/002-") != c.sent {
				t.Fatalf("sent %v:\n%s", !c.sent, files)
			}
			if c.sent {
				got := gitIn(t, tm.remote, "show", "main:"+strings.TrimSpace(grepLine(files, "/002-", ".md")))
				wantAll(t, "the answer sent", got, "**A2.** [by_human] Yes, by March.\n\n    We add refund.paid first.\n")
				if got != shown || strings.Contains(got, "TODO(rapt)") || strings.Contains(got, "Only the owner") {
					t.Errorf("sent:\n%s\nshown:\n%s", got, shown)
				}
				return
			}
			d := draftOf(t, tm, "bora", thread)
			wantAll(t, "the draft", d, c.inDraft...)
			for _, n := range c.nope {
				if strings.Contains(d, n) {
					t.Errorf("the draft holds %q:\n%s", n, d)
				}
			}
		})
	}
}
