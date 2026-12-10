package cli

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestTUINextStep: an older rapt's agent left Q2 of a draft answer to Bora.
// Her row and its thread say so in plain words, never that the thread
// waits for an answer; its actions are Open, Edit and Delete, never
// Approve: Edit opens the draft in her editor, and the answer she writes
// there makes it ready to check and send. Ada's row says the thread is at
// Bora's side.
func TestTUINextStep(t *testing.T) {
	tm, _, tip, ask := agentTeam(t)
	thread := ask(reqBody)
	agentDraft(tm, thread, tip, "needs_human", "Which fields may leave core-api is the owners' call.", false)
	before := draftOf(t, tm, "bora", thread)
	edits, write := 0, false
	bora := newTUI(t, tm, "bora")
	bora.editor = func(file string) error {
		if edits++; !write {
			return nil
		}
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		b = regexp.MustCompile(`(?m)^TODO\(rapt\).*\n`).ReplaceAll(b, nil)
		return os.WriteFile(file, regexp.MustCompile(`(?m)^\*\*A2\.\*\* .*$`).ReplaceAll(b, []byte("**A2.** [by_human] id and state; never the amount.")), 0o600)
	}
	bora.want("· Ada  answer Q2", "↑↓ select · enter open · m actions · ? keys")
	bora.not("waiting for", "needs your OK")
	bora.pick(thread, "answer Q2")
	bora.keys("enter")
	bora.want("│Q2 needs your answer · " + thread)
	bora.keys("m")
	bora.want("│ Open   │", "│ Edit   │", "│ Delete │")
	bora.not("Approve", "Answer Q2")
	bora.keys("down", "enter") // Edit: her editor, the draft as it is
	bora.want("No change: the draft is as it was.")
	if bora.m.Gated() || edits != 1 || draftOf(t, tm, "bora", thread) != before {
		t.Fatalf("Edit: gated %v, %d edits", bora.m.Gated(), edits)
	}
	write = true
	bora.pick(thread, "answer Q2")
	bora.keys("m", "down", "enter")
	bora.want("Saved your edit of ", "· Ada  check and send")
	if d := draftOf(t, tm, "bora", thread); !strings.Contains(d, "\n**A2.** [by_human] id and state; never the amount.\n") || strings.Contains(d, "TODO(rapt)") {
		t.Fatalf("the draft:\n%s", d)
	}

	ada := newTUI(t, tm, "ada")
	ada.want("· Bora  waiting for Bora")
	ada.pick(thread, "waiting for Bora")
	ada.keys("enter")
	ada.want("│At Bora's side: waiting for the answer · " + thread)
}

// TestTUITwoUnfinished: two runs of an older rapt's agent on one request
// each left Q2 to Bora: two drafts in one thread. Her inbox lists the
// thread once and reads on, sync after sync.
func TestTUITwoUnfinished(t *testing.T) {
	tm, _, tip, ask := agentTeam(t)
	thread := ask(reqBody)
	for range 2 {
		agentDraft(tm, thread, tip, "needs_human", "Which fields may leave core-api is the owners' call.", false)
	}
	u := newTUI(t, tm, "bora")
	u.want("· Ada  answer Q2")
	if n := strings.Count(u.view(), "· Ada"); n != 1 {
		t.Fatalf("%d rows for the thread, want 1:\n%s", n, u.view())
	}
	u.poll()
	u.want("· Ada  answer Q2")
}

// calm fires the last tick of the wait for no key on a send screen that
// opened by itself.
func (u *tui) calm() { u.send(u.quiets[len(u.quiets)-1](u.now)) }
