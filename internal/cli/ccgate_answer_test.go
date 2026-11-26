package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/drafts"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// TestClaudeGateAnswer: the research subagent's draft answer leaves Q2 to
// Bora. One dialog, the only one, asks him for it, framing the question
// and the agent's note, and whether to send: his text becomes [by_human],
// every TODO(rapt) line gone, and Send sends exactly the draft he was
// shown with his answer written in, without the agent's note. The answer
// field is the question's only field: typed text is [by_human], whatever
// else comes back; left empty, Send sends Q2 [not_found] and still open.
// Not now keeps what he typed in the draft; Discard deletes it. His answer
// holding the agent's note stays in the draft, unsent. Files rapt reads
// that change while the dialog is open, with no hook (another session's
// plugin lists), change nothing; a hook that appears keeps his answer in
// the draft, unsent.
func TestClaudeGateAnswer(t *testing.T) {
	const note = "Only the owner knows when refund events ship."
	const typed = "Yes, by March.\r\n\r\nWe add refund.paid first.  "
	answers := []map[string]any{
		{"id": "Q1", "status": "answered", "answer": "In advance().", "sources": []string{"src/refunds/job.go:40"}},
		{"id": "Q2", "status": "needs_human", "answer": note, "sources": []string{"src/refunds/model.go:3"}},
	}
	byHuman, tell := "**A2.** [by_human] Yes, by March.\n\n    We add refund.paid first.\n", " Tell your human in at most two short plain lines, with no headings, no sources, no file paths and no commands."
	var changeDraft bool // set by a case's during
	for _, c := range []struct {
		name          string
		form          map[string]any              // what the dialog returns; nil declines it
		during        func(claude, record string) // record: the start record of the claude the dialog is in
		want          string
		sent          string // in the answer sent, "" for none sent
		inDraft, nope []string
	}{
		{name: "declined", want: "rapt: your human chose not now; nothing was sent. The draft in T-", inDraft: []string{"[needs_human]", "TODO(rapt) A2"}},
		{name: "not now", form: map[string]any{"A2": "", "choice": "later"}, want: "chose not now; nothing was sent. The draft in T-", inDraft: []string{"[needs_human]", "TODO(rapt) A2"}},
		{name: "not now, typed", form: map[string]any{"A2": typed, "choice": "later"}, want: "chose not now; nothing was sent. Their answers are saved in the draft in T-",
			inDraft: []string{byHuman}, nope: []string{"[needs_human]", "TODO(rapt)", note}},
		{name: "discard", form: map[string]any{"A2": typed, "choice": "discard"}, want: "rapt: your human discarded the draft in T-"},
		{name: "send", form: map[string]any{"A2": typed, "choice": "send"}, want: "rapt: your human sent it (threads/", sent: byHuman},
		// A checkbox from an older dialog, or one Claude Code returns as
		// checked, changes nothing: typed text is the person's answer.
		{name: "send, a stray dontknow", form: map[string]any{"A2": typed, "dontknow": true, "choice": "send"}, want: "rapt: your human sent it (threads/", sent: byHuman},
		// A field left out is one left empty: Claude Code 2.1.332 returns no
		// untouched text field (the SDK refuses one of another type).
		{name: "send, a field left out", form: map[string]any{"choice": "send"}, want: "rapt: your human sent it (threads/", sent: "**A2.** [not_found]\n"},
		{name: "send, left empty", form: map[string]any{"A2": " \r\n", "choice": "send"}, want: "rapt: your human sent it (threads/", sent: "**A2.** [not_found]\n"},
		{name: "the agent's note", form: map[string]any{"A2": "Only the owner knows when refund events ship!", "choice": "send"}, want: "the text holds the agent's note to you on A2",
			inDraft: []string{"**A2.** [by_human] Only the owner"}, nope: []string{"TODO(rapt)"}},
		{name: "another session", form: map[string]any{"A2": typed, "choice": "send"}, want: "rapt: your human sent it (threads/", sent: byHuman,
			during: func(claude, _ string) {
				writeRepo(t, claude, map[string]string{"plugins/known_marketplaces.json": `{"m":{"installLocation":"/nowhere/m","lastUpdated":"2026-11-25T14:30:00Z"}}`,
					"skills/synced/x/manifest.json": `{"round":2}`, "skills/synced/x/SKILL.md": "---\nname: x\n---\nround 2\n", "settings.json": `{"hooks":{"PreToolUse":[]}}`})
			}},
		// A hook that could have answered: what came back may be its words,
		// so none of it goes into the draft.
		{name: "hook mid-dialog", form: map[string]any{"A2": typed, "choice": "send"}, want: ": nothing was sent (a hook file could answer it: see 'rapt integration status'). Your human's answers were not kept: something other than them could have given them. The draft waits for your human in rapt's Inbox." + tell,
			inDraft: []string{"**A2.** [needs_human]", "TODO(rapt) A2"}, nope: []string{"Yes, by March."},
			during: func(claude, _ string) {
				writeRepo(t, claude, map[string]string{"settings.json": `{"hooks":{"Elicitation":[]}}`})
			}},
		{name: "start hook mid-dialog", form: map[string]any{"A2": typed, "choice": "send"}, want: ": nothing was sent (a hook file Claude Code read at its start could answer it: see 'rapt integration status', then restart claude). Your human's answers were not kept:",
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
		// Any other reason (here the start record gone) keeps them...
		{name: "session gone mid-dialog", form: map[string]any{"A2": typed, "choice": "send"}, want: ": nothing was sent (this claude didn't start with rapt ui's settings alone). Your human's answers are saved in the draft, which waits for their OK in rapt's Inbox." + tell,
			inDraft: []string{byHuman}, nope: []string{"[needs_human]", "TODO(rapt)", note},
			during: func(_, record string) {
				if err := os.Remove(record); err != nil {
					t.Fatal(err)
				}
			}},
		// A draft that changed under the dialog takes nothing of it.
		{name: "draft changed", form: map[string]any{"A2": typed, "choice": "send"}, want: ": nothing was sent (the draft changed after the dialog showed it). The draft waits for your human in rapt's Inbox.",
			inDraft: []string{"In advance(), and only there.", "**A2.** [needs_human]"}, nope: []string{"Yes, by March."},
			during: func(string, string) { changeDraft = true }},
		// ...unless a hook is there too, whichever reason comes first.
		{name: "session gone, and a hook", form: map[string]any{"A2": typed, "choice": "send"}, want: ": nothing was sent (this claude didn't start with rapt ui's settings alone). Your human's answers were not kept:",
			inDraft: []string{"**A2.** [needs_human]", "TODO(rapt) A2"}, nope: []string{"Yes, by March."},
			during: func(claude, record string) {
				writeRepo(t, claude, map[string]string{"settings.json": `{"hooks":{"Elicitation":[]}}`})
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
			var shown message.Message
			p.next = func(e *sdk.ElicitParams) *sdk.ElicitResult {
				shown = draftMsg(t, tm, "bora", thread)
				b, _ := message.Render(shown)
				wantAll(t, "the dialog", e.Message, "Press → to choose, then Enter.\nSend your answer to Ada", "\nQ2 left to you: write your answer below, then choose. rapt sends", "with your answers written in and its TODO(rapt) lines removed;", "sha256 "+sum(string(b))[:16])
				props := e.RequestedSchema.(map[string]any)["properties"].(map[string]any)
				wantAll(t, "Q2's field", props["A2"].(map[string]any)["description"].(string), "in Ada's words: ", "The agent's note to you, its words, never sent: "+note, "Leave it empty if you don't know: on Send, Q2 goes as not found, still open.")
				choice := props["choice"].(map[string]any)
				if _, def := choice["default"]; len(props) != 2 || def {
					t.Errorf("the dialog's fields: %v", props)
				}
				changeDraft = false
				if c.during != nil {
					c.during(claude, record)
				}
				if changeDraft {
					shown.Body = strings.Replace(shown.Body, "In advance().", "In advance(), and only there.", 1)
					paths := config.Paths{Data: filepath.Join(tm.homes["bora"], "data")}
					if err := drafts.New(drafts.Dir(paths), audit.New(audit.Path(paths))).Save(shown); err != nil {
						t.Fatal(err)
					}
				}
				if c.form == nil {
					return &sdk.ElicitResult{Action: "decline"}
				}
				return &sdk.ElicitResult{Action: "accept", Content: c.form}
			}
			bora := mcpWith(t, tm, "bora", core, p.opts(), env)
			if out := callTool(t, bora, "rapt_draft_answer", map[string]any{"thread": thread, "answers": answers}, false, c.want); !strings.HasSuffix(out, tell) {
				t.Errorf("the outcome doesn't end in how to tell: %q", out)
			}
			if len(p.shown) != 1 {
				t.Errorf("%d dialogs", len(p.shown))
			}
			files := hubFiles(t, tm)
			if strings.Contains(files, "/002-") != (c.sent != "") {
				t.Fatalf("sent %v:\n%s", c.sent == "", files)
			}
			if c.sent != "" {
				got := gitIn(t, tm.remote, "show", "main:"+strings.TrimSpace(grepLine(files, "/002-", ".md")))
				wantAll(t, "the answer sent", got, c.sent)
				// Exactly the draft shown, with his answer written in (the
				// header's answer states follow it).
				mine := map[int]flow.Human{2: {Text: flow.Typed(typed)}}
				if !strings.Contains(c.sent, "by_human") {
					mine = map[int]flow.Human{2: {DontKnow: true}}
				}
				if want := flow.Fill(shown.Body, mine); !strings.HasSuffix(got, "\n---\n"+want) || strings.Contains(got, "TODO(rapt)") || strings.Contains(got, "Only the owner") {
					t.Errorf("sent:\n%s\nshown, filled:\n%s", got, want)
				}
				return
			}
			d := draftOf(t, tm, "bora", thread)
			if c.name == "discard" != (d == "") {
				t.Errorf("draft kept %v", d != "")
			}
			wantAll(t, "the draft", d, c.inDraft...)
			for _, n := range c.nope {
				if strings.Contains(d, n) {
					t.Errorf("the draft holds %q:\n%s", n, d)
				}
			}
		})
	}
}

// draftMsg is name's draft in thread.
func draftMsg(t *testing.T, tm *team, name, thread string) message.Message {
	t.Helper()
	ds, err := drafts.New(drafts.Dir(config.Paths{Data: filepath.Join(tm.homes[name], "data")}), nil).List()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if d.Thread == thread {
			return d
		}
	}
	t.Fatalf("no draft of %s in %s", name, thread)
	return message.Message{}
}

// TestClaudeGateNotFound: an answer the agent found nothing for gets a
// field in the one dialog too, whatever the agent judged: typed, it goes
// [by_human] and leaves Still open; left empty, it stays as the agent
// wrote it. The dialog's short view says "not found" once. Once his answer
// is sent, rapt_draft_status says so.
func TestClaudeGateNotFound(t *testing.T) {
	answers := []map[string]any{
		{"id": "Q1", "status": "not_found", "answer": "(not found) The repo has no deploy config.", "sources": []string{"src/refunds/job.go:40"}},
		{"id": "Q2", "status": "needs_human", "answer": "Only the owner knows.", "sources": []string{}},
	}
	for _, c := range []struct {
		name    string
		a1      string
		sent    []string
		notSent []string
	}{
		{"typed", "Next Monday.", []string{"**A1.** [by_human] Next Monday.\n", "**A2.** [by_human] Ada's fields.\n", "## Still open\n\nNone.\n"}, []string{"no deploy config"}},
		{"left empty", "", []string{"**A1.** [not_found] (not found) The repo has no deploy config.\n", "**A2.** [by_human] Ada's fields.\n", "## Still open\n\nQ1\n"}, nil},
		// Claude Code returns no untouched field: left out is left empty.
		{"left out", "-", []string{"**A1.** [not_found] (not found) The repo has no deploy config.\n", "**A2.** [by_human] Ada's fields.\n", "## Still open\n\nQ1\n"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			tm, core, _, ask := agentTeam(t)
			thread := ask(reqBody)
			p := &person{t: t}
			claude := t.TempDir()
			writeRepo(t, claude, map[string]string{"plugins/installed_plugins.json": `{"version":2,"plugins":{}}`, "plugins/known_marketplaces.json": `{}`})
			p.next = func(e *sdk.ElicitParams) *sdk.ElicitResult {
				wantAll(t, "the dialog", e.Message, "\nQ1, Q2 left to you: write your answer below, then choose. rapt sends")
				props := e.RequestedSchema.(map[string]any)["properties"].(map[string]any)
				wantAll(t, "Q1's field", props["A1"].(map[string]any)["description"].(string), "Q1, in Ada's words: Where does a refund change state?\nNot in the code. Add it if you know; leave empty to send it as not found.")
				wantAll(t, "Q2's field", props["A2"].(map[string]any)["description"].(string), "The agent's note to you, its words, never sent: Only the owner knows.")
				sum := props["choice"].(map[string]any)["description"].(string)
				if wantAll(t, "the short view", sum, "not found: The repo has no deploy config."); strings.Contains(sum, "(not found)") {
					t.Errorf("the short view says not found twice: %q", sum)
				}
				form := map[string]any{"A1": c.a1, "A2": "Ada's fields.", "choice": "send"}
				if c.a1 == "-" {
					delete(form, "A1")
				}
				return &sdk.ElicitResult{Action: "accept", Content: form}
			}
			bora := mcpWith(t, tm, "bora", core, p.opts(), gateEnv(t, tm, "bora", claude, ""))
			callTool(t, bora, "rapt_draft_answer", map[string]any{"thread": thread, "answers": answers}, false, "rapt: your human sent it (threads/")
			files := hubFiles(t, tm)
			got := gitIn(t, tm.remote, "show", "main:"+strings.TrimSpace(grepLine(files, "/002-", ".md")))
			wantAll(t, "the answer sent", got, c.sent...)
			for _, n := range c.notSent {
				if strings.Contains(got, n) {
					t.Errorf("the answer sent holds %q:\n%s", n, got)
				}
			}
			callTool(t, bora, "rapt_draft_status", map[string]any{"thread": thread}, false, "rapt: your answer to "+thread+" was sent.")
			// A draft of his deleted since, not the one sent (discarded):
			// no longer "sent".
			paths := config.Paths{Data: filepath.Join(tm.homes["bora"], "data")}
			if _, err := audit.New(audit.Path(paths)).Append(audit.Entry{Event: audit.DraftDeleted, Thread: thread, MsgID: "01M8ZZZZZZZZZZZZZZZZZZZZZZ"}); err != nil {
				t.Fatal(err)
			}
			callTool(t, bora, "rapt_draft_status", map[string]any{"thread": thread}, false, "rapt: no draft answer to "+thread+" waits in rapt.")
		})
	}
}
