package cli

import (
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestClaudeGateAnswer: the research subagent's draft answer leaves Q2 to
// Bora. One dialog asks him for it, framing the question and the agent's
// note; his answer becomes [by_human] in the draft, every TODO(rapt) line
// gone, then the send dialog shows those bytes and his send sends them,
// without the agent's note. "I don't know" makes Q2 [not_found] and still
// open. His answer holding the agent's note goes to the inbox, and so does
// anything when he declines or leaves the answer empty.
func TestClaudeGateAnswer(t *testing.T) {
	const note = "Only the owner knows when refund events ship."
	answers := []map[string]any{
		{"id": "Q1", "status": "answered", "answer": "In advance().", "sources": []string{"src/refunds/job.go:40"}},
		{"id": "Q2", "status": "needs_human", "answer": note, "sources": []string{"src/refunds/model.go:3"}},
	}
	for _, c := range []struct {
		name          string
		answer        map[string]any // in the dialog for Q2; nil declines it
		send          string         // the choice in the send dialog; "" shows none
		want          string
		sent          bool
		inDraft, nope []string
	}{
		{name: "declined", want: "chose not now", inDraft: []string{"[needs_human]", "TODO(rapt) A2"}},
		{name: "empty", answer: map[string]any{"answer": " \r\n", "dontknow": false}, want: ": nothing was sent (you left A2 empty). The draft waits for your human in rapt's Inbox. Tell your human in one line, with no file path and no other command.", inDraft: []string{"[needs_human]"}},
		{name: "the agent's note", answer: map[string]any{"answer": "Only the owner knows when refund events ship!"}, want: "the text holds the agent's note to you on A2",
			inDraft: []string{"**A2.** [by_human] Only the owner"}, nope: []string{"TODO(rapt)"}},
		{name: "don't know", answer: map[string]any{"answer": "", "dontknow": true}, send: "later", want: "chose not now",
			inDraft: []string{"**A2.** [not_found]\n", "## Still open\n\nQ2\n"}, nope: []string{"TODO(rapt)", note}},
		{name: "by human", answer: map[string]any{"answer": "Yes, by March.\r\n\r\nWe add refund.paid first.  ", "dontknow": false}, send: "send", want: "rapt: your human sent it (threads/", sent: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			tm, core, _, ask := agentTeam(t)
			thread := ask(reqBody)
			p := &person{t: t}
			var shown string
			p.next = func(e *sdk.ElicitParams) *sdk.ElicitResult {
				if len(p.shown) == 1 {
					wantAll(t, "the dialog for Q2", e.Message, "Ada asks core-api: Q2 is left to you.\nQ2. ", "rapt sends nothing before you confirm")
					props := e.RequestedSchema.(map[string]any)["properties"].(map[string]any)
					wantAll(t, "Q2's field", props["answer"].(map[string]any)["description"].(string), "in Ada's words: ", "The agent's note to you, its words, never sent: "+note)
					if c.answer == nil {
						return &sdk.ElicitResult{Action: "decline"}
					}
					return &sdk.ElicitResult{Action: "accept", Content: c.answer}
				}
				shown = draftOf(t, tm, "bora", thread)
				wantAll(t, "the send dialog", e.Message, "Send your answer to Ada", "sha256 "+sum(shown)[:16])
				return &sdk.ElicitResult{Action: "accept", Content: map[string]any{"choice": c.send}}
			}
			bora := mcpWith(t, tm, "bora", core, p.opts(), gateEnv(t, tm, "bora", t.TempDir(), ""))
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
