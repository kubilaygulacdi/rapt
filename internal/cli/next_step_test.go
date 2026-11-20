package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
)

// TestTUINextStep: Bora's agent left Q2 to her. Her row and its thread say
// so in plain words, never that the thread waits for an answer; the main
// button opens the draft in her editor. Left as it was there, the inbox
// says in one sentence what is still left, with no command to run, as
// with the agent's note copied as her answer; answered, the send screen
// opens, [ Send ] first. Each screen lists its
// keys on ?. A draft whose check fails says so. Ada's row says the thread
// is at Bora's side.
func TestTUINextStep(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	thread := ask(reqBody)
	agent := &fakeAgent{status: "success", output: fmt.Sprintf(answered, "needs_human", "Which fields may leave core-api is the owners' call.")}
	raptAs(tm, "bora", agent, nil, nil, "reply", "--agent", thread)
	edits, answer := 0, ""
	bora := newTUIWith(t, tm, "bora", nil, func(d *inbox.Deps) {
		d.Exec = func(c tea.ExecCommand, fn tea.ExecCallback) tea.Cmd { return func() tea.Msg { return fn(c.Run()) } }
		d.Edit = func(_ context.Context, f *flow.Flow, m message.Message) (message.Message, error) {
			if edits++; answer == "" {
				return m, nil
			}
			b, err := message.Render(m)
			b = regexp.MustCompile(`(?m)^TODO\(rapt\).*\n`).ReplaceAll(b, nil)
			b = regexp.MustCompile(`(?m)^\*\*A2\.\*\* .*$`).ReplaceAll(b, []byte("**A2.** [by_human] "+answer))
			if err != nil {
				return m, err
			}
			return f.Edit(m, b)
		}
	})
	bora.want("· Ada  answer Q2", "↑↓ select · enter open · ? keys")
	bora.not("waiting for", "needs your OK")
	bora.keys("?")
	bora.want("Keys in the inbox", "  tab          on a thread, go to the next button", "Any key closes this list.")
	bora.keys("x")
	bora.not("Keys in the inbox")
	bora.pick(thread, "answer Q2")
	bora.keys("enter")
	bora.want("│Q2 needs your answer · "+thread, "[ Answer Q2 ] [ Full text ] [ Back ] [ ? keys ]")
	bora.keys("enter") // [ Answer Q2 ]: her editor, left as it was
	bora.want("Q2 needs your answer: choose Answer Q2 to write it in your editor.")
	bora.not("rapt approve", "TODO(rapt)")
	if edits != 1 || bora.m.Gated() {
		t.Fatalf("%d edits, gated %v, want 1, false:\n%s", edits, bora.m.Gated(), bora.view())
	}
	answer = "Which fields may leave core-api is the owners' call."
	bora.keys("enter")
	bora.want("Your answer repeats the agent's note, which never goes out: choose Rewrite answer to write it in your editor.")
	bora.keys("esc")
	bora.want("· Ada  rewrite answer")
	bora.keys("enter")
	bora.want("[ Rewrite answer ] [ Full text ]")
	answer = "id and state; never the amount."
	bora.keys("enter")
	bora.want("Send your answer to Ada", "[ Send ] [ Full text ] [ Back ] [ ? keys ]")
	bora.not("[ Edit ]", "a approve")
	bora.keys("?")
	bora.want("Keys on this screen", "  e              edit the draft in your editor", "  A              acknowledge every flag", "Any key closes this list.")
	bora.keys("x")
	bora.want("[ Send ] [ Full text ] [ Back ] [ ? keys ]")
	bora.keys("q")
	bora.want("· Ada  check and send")

	// The agent's notes can't be read: the row says so, never that her
	// answer repeats one.
	notes, _ := filepath.Glob(filepath.Join(tm.homes["bora"], "data", "agent-notes", thread, "*.json"))
	if len(notes) != 1 {
		t.Fatalf("agent notes %v, want one file", notes)
	}
	if err := os.WriteFile(notes[0], []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	newTUI(t, tm, "bora").want("· Ada  can't check")

	ada := newTUI(t, tm, "ada")
	ada.want("· Bora  waiting for Bora")
	ada.pick(thread, "waiting for Bora")
	ada.keys("enter")
	ada.want("│At Bora's side: waiting for the answer · " + thread)
}

// TestTUITwoUnfinished: two runs of Bora's agent on one request each left
// Q2 to her: two drafts in one thread. Her inbox lists the thread once and
// reads on, sync after sync.
func TestTUITwoUnfinished(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	thread := ask(reqBody)
	agent := &fakeAgent{status: "success", output: fmt.Sprintf(answered, "needs_human", "Which fields may leave core-api is the owners' call.")}
	for range 2 {
		raptAs(tm, "bora", agent, nil, nil, "reply", "--agent", thread)
	}
	u := newTUI(t, tm, "bora")
	u.want("· Ada  answer Q2")
	if n := strings.Count(u.view(), "· Ada"); n != 1 {
		t.Fatalf("%d rows for the thread, want 1:\n%s", n, u.view())
	}
	u.poll()
	u.want("· Ada  answer Q2")
}
