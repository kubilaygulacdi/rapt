package cli

import (
	"strings"
	"testing"
)

// Both views keep their own list. Removing a row must not give a document
// to an agent, recall a sent message or swallow a later reply.
func TestDeleteForMe(t *testing.T) {
	tm := newReview(t).tm
	a, b := mcpSession(t, tm, "ada"), mcpSession(t, tm, "bora")
	thread := sendDocument(t, tm, a, "ada", "", docBody)
	head := gitIn(t, tm.remote, "rev-parse", "main")
	in, out := newTUI(t, tm, "bora"), newTUI(t, tm, "ada")
	defer in.m.Close()
	defer out.m.Close()
	other := newTUI(t, tm, "bora")
	defer other.m.Close()

	in.pick(thread, "New document · Ada")
	in.keys("enter", "m")
	in.click("Delete for me", false)
	in.want("Delete for me? y / n")
	in.click("[ No ]", true)
	in.want("NEEDS YOU (1)", "Refund webhook")
	in.menu(2)
	in.click("[ Yes ]", true)
	in.want("NEEDS YOU (0)", "Deleted here")
	in.not("Refund webhook")
	if in.m.Wide() || in.m.Needs() != 0 {
		t.Fatal("deleted row still open or counted")
	}
	other.poll()
	other.not("Refund webhook")
	reopened := newTUI(t, tm, "bora")
	defer reopened.m.Close()
	reopened.not("Refund webhook")
	tm.runTerm("bora", "", exitOK, "Documents to you (0)", "", "inbox")
	callTool(t, b, "rapt_read", map[string]any{"thread": thread}, false, "from: ada\n") // asked for by its id, as rapt show
	in.poll()
	in.not("Refund webhook")
	tm.runTerm("bora", "", exitOK, "Refund webhook", "", "show", thread)

	out.poll()
	out.pick(thread, "Waiting for Bora")
	out.menu(1)
	out.keys("esc")
	out.pick(thread, "Waiting for Bora")
	out.menu(1)
	out.keys("y")
	out.not("Refund webhook")
	if got := gitIn(t, tm.remote, "rev-parse", "main"); got != head {
		t.Fatalf("deleting locally changed the shared hub")
	}

	// A fresh draft always takes priority over a local deletion.
	reply := "# Refund update\n\nThe event is refund.updated.\n"
	callTool(t, b, "rapt_draft_document", map[string]any{"thread": thread, "body": reply}, false, "saved")
	in.poll()
	in.pick(thread, "Approve draft")
	in.keys("m")
	in.want("Approve", "Edit", "Delete")
	in.not("Delete for me")
	in.keys("esc")
	tm.run("bora", thread+"\n", exitOK, "Sent threads/", "", "approve", thread)
	out.poll()
	if got, _ := out.m.Selected(); got != thread {
		t.Fatal("new reply was not selected after the last row was deleted")
	}
	out.not("Deleted here.")
	out.pick(thread, "replied")
	out.want("NEEDS YOU (1)", "refund.updated")
	if len(out.alerts) != 1 || !strings.Contains(out.alerts[0], "replied") {
		t.Fatalf("unexpected alerts after a reply: %q", out.alerts)
	}
	out.menu(2)
	out.keys("y")
	out.not("Refund webhook", "refund.updated")
	if out.m.Needs() != 0 {
		t.Fatal("deleted reply still counted")
	}
}

func TestDeleteForMeWhileReplyArrives(t *testing.T) {
	tm := newReview(t).tm
	thread := sendDocument(t, tm, mcpSession(t, tm, "ada"), "ada", "", docBody)
	a, b := newTUI(t, tm, "ada"), newTUI(t, tm, "ada")
	defer a.m.Close()
	defer b.m.Close()
	a.keys("m")
	b.menu(1)
	b.want("Delete for me?")
	sendDocument(t, tm, mcpSession(t, tm, "bora"), "bora", thread, "# Reply\n\nUse refund.updated.\n")
	a.poll()
	b.poll()
	a.keys("down", "enter")
	b.keys("y")
	for _, u := range []*tui{a, b} {
		u.want("That thread changed", "NEEDS YOU (1)", "refund.updated")
		u.not("Delete for me?")
	}
}
