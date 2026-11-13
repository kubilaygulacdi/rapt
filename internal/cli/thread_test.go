package cli

// Tests of slice 7b, the thread lifecycle: follow-up, note, close, status,
// the read-side rules for every kind, and approve's lost reply, renumbering
// and --seq.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/poke/internal/audit"
	"github.com/kubilaygulacdi/poke/internal/message"
)

const fupBody = `# Follow-up: refund webhook

## Why

A2 found no field list yet.

## Questions

**Q3.** Which refund states exist?
**Q4.** Is a failed refund retried?

## Rules for the answering agent

Cite file:line.
`

const ans2Body = `# Answer: refund states

## Sources used

- src/refunds/state.go

## Read first

src/refunds/state.go lists the states.

## Answers

**A3.** [answered] pending, done and failed, src/refunds/state.go:12.
**A4.** [by_human] No, a failed refund is retried by hand.

## Still open

Q2.
`

// answered has Bora answer thread from body and send it.
func (r *review) answered(thread, body string) string {
	r.tm.run("bora", "", exitOK, "Drafted the answer", "", "reply", "--file", r.file(body), thread)
	return sentRe.FindStringSubmatch(r.tm.run("bora", thread+"\n", exitOK, "Sent threads/", "", "approve", thread))[1]
}

// hubMsg parses the message at p on the hub's main.
func (r *review) hubMsg(p string) message.Message {
	m, err := message.Parse([]byte(gitIn(r.t, r.tm.remote, "cat-file", "blob", "main:"+p)))
	if err != nil {
		r.t.Fatal(err)
	}
	return m
}

// TestThreadLife is a thread's whole life on a local bare hub, with
// status at each step: Ada asks Q1-Q2 and Bora answers; Ada follows up
// with Q3-Q4 and Bora answers them; Bora adds a note; Ada closes the thread.
func TestThreadLife(t *testing.T) {
	r := newReview(t)
	status := func(name string, args ...string) string {
		t.Helper()
		out := r.tm.run(name, "", exitOK, "", "", append([]string{"status"}, args...)...)
		t.Logf("%s: poke status %s\n%s", name, strings.Join(args, " "), out)
		return out
	}
	send := func(name, thread, want string) {
		t.Helper()
		r.tm.run(name, thread+"\n", exitOK, "/"+want+" (hub commit", "", "approve", thread)
	}
	thread, _, _ := r.send(reqBody)
	line := func(state, open string) string {
		return fmt.Sprintf("%s  %-15s  ada asked core-api  open: %s\n", thread, state, open)
	}
	check(t, "ada's status", status("ada"), line("open", "Q1 Q2"))
	check(t, "bora's status", status("bora"), line("open", "Q1 Q2"))
	check(t, "carol's status", status("carol"), "You have no threads on the hub.\n")
	r.tm.run("ada", "", exitError, "", "thread "+thread+" has no valid answer to follow up on", "followup", "--file", r.file(fupBody), thread)

	r.answered(thread, ansBody)
	check(t, "status after the answer", status("ada", thread), line("partly_answered", "Q2")+"  Q2  not_found\n")

	r.tm.run("bora", "", exitError, "", "only the thread's requester, ada, may follow up", "followup", "--file", r.file(fupBody), thread)
	r.tm.run("ada", "", exitError, "", "its questions start at Q1, not at the thread's next, Q3", "followup", "--file",
		r.file(strings.NewReplacer("**Q3.**", "**Q1.**", "**Q4.**", "**Q2.**").Replace(fupBody)), thread)
	r.tm.run("ada", "", exitOK, "Drafted the followup in thread "+thread+" at seq 3", "", "followup", "--file", r.file(fupBody), thread)
	send("ada", thread, "003-followup.v1.md")
	check(t, "status after the follow-up", status("bora"), line("open", "Q2 Q3 Q4"))
	r.tm.run("bora", "", exitOK, "Requests to your projects (1):\n  "+thread+"  followup from ada to core-api", "", "inbox")

	r.tm.run("bora", "", exitError, "", "which the message it replies to does not ask", "reply", "--file", r.file(ansBody), thread)
	if p := r.answered(thread, ans2Body); !strings.HasSuffix(p, "/004-answer.v1.md") || r.hubMsg(p).InReplyTo != r.hubMsg(strings.Replace(p, "004-answer", "003-followup", 1)).ID {
		t.Errorf("Bora's second answer is %s, not a reply to the follow-up", p)
	}
	check(t, "status after the second answer", status("ada", thread), line("partly_answered", "Q2")+"  Q2  not_found\n")
	r.tm.run("bora", "", exitOK, "Requests to your projects (0):", "", "inbox")

	r.tm.run("bora", "", exitOK, "Drafted the note in thread "+thread+" at seq 5", "", "note", "--file", r.file("Q2 needs a field list; we write one next week.\n"), thread)
	send("bora", thread, "005-note.v1.md")
	check(t, "status after the note", status("ada"), line("partly_answered", "Q2"))

	r.tm.run("carol", "", exitError, "", "carol is neither the thread's requester nor an owner of core-api", "close", thread)
	r.tm.run("ada", "", exitOK, "Drafted the close in thread "+thread+" at seq 6", "", "close", "--reason", "We keep polling for now.", thread)
	send("ada", thread, "006-close.v1.md")
	check(t, "status after the close", status("bora", thread), line("closed", "Q2")+"  Q2  not_found\n")
	check(t, "ada's status at the end", status("ada"), line("closed", "Q2"))
	r.tm.run("bora", "", exitError, "", "the thread was closed at seq 6", "note", "--file", r.file("One more thing.\n"), thread)
	if out := r.tm.run("bora", "", exitOK, "", "", "show", thread); strings.Contains(out, "INVALID") {
		t.Errorf("the thread has invalid files:\n%s", out)
	}
}

// TestThreadRules: messages pushed by hand that break a read-side rule are
// listed invalid, with the reason, and never count.
func TestThreadRules(t *testing.T) {
	r := newReview(t)
	thread, _, req := r.send(reqBody)
	ans := r.hubMsg(r.answered(thread, ansBody))
	now := time.Now().UTC().Truncate(time.Second)
	msg := func(seq int, kind message.Kind, from, replyTo string, body string) message.Message {
		return message.Message{ID: message.NewID(now), Thread: thread, Kind: kind, Seq: seq, Version: 1, From: from, To: req.To,
			Created: now, InReplyTo: replyTo, Body: body}
	}
	byBora := msg(3, message.KindFollowup, "bora", ans.ID, fupBody)
	byBora.Questions = []int{3, 4}
	wrongReply := msg(4, message.KindAnswer, "bora", ans.ID, ansBody)
	wrongReply.Ref, wrongReply.Answers = ans.Ref, map[int]message.AnswerStatus{1: message.Answered}
	skips := msg(5, message.KindFollowup, "ada", ans.ID, fupBody)
	skips.Questions = []int{5, 6}
	toRequest := msg(6, message.KindFollowup, "ada", req.ID, fupBody)
	toRequest.Questions = []int{3, 4}
	elsewhere := msg(8, message.KindNote, "ada", "", "About billing.\n")
	elsewhere.To.Project = "billing"
	closeBy := msg(10, message.KindClose, "ada", "", "Done.\n")
	// Another thread whose request starts at Q2, and a note in it.
	other := message.Message{ID: message.NewID(now), Thread: message.NewThreadID(), Kind: message.KindRequest, Seq: 1, Version: 1, From: "ada",
		To: req.To, Created: now, Questions: []int{2, 3}, Body: reqBody}
	orphan := other
	orphan.ID, orphan.Kind, orphan.Seq, orphan.Questions, orphan.Body = message.NewID(now), message.KindNote, 2, nil, "Hello.\n"
	files := map[string][]byte{}
	invalid := map[string]string{}
	for m, why := range map[*message.Message]string{
		&byBora:     "only the thread's requester, ada, may follow up",
		&wrongReply: "it does not reply to a valid request or follow-up of the thread",
		&skips:      "its questions start at Q5, not at the thread's next, Q3",
		&toRequest:  "it does not reply to a valid answer of the thread",
		new(msg(7, message.KindNote, "bora", message.NewID(now), "Re.\n")): "it replies to no valid earlier message of the thread",
		&elsewhere: "it is about billing, its thread about core-api",
		new(msg(9, message.KindClose, "carol", "", "Mine now.\n")): "carol is neither the thread's requester nor an owner of core-api",
		&closeBy: "",
		new(msg(11, message.KindNote, "bora", "", "Late.\n")): "the thread was closed at seq 10",
		new(msg(13, message.KindNote, "ada", "", "Gap.\n")):   "its seq 13 comes after seq 12, which no file of the thread holds",
		&other:  "its questions start at Q2, not Q1",
		&orphan: "the thread has no valid request before it",
	} {
		for p, b := range r.signed(r.tm.ids[m.From], *m) {
			files[p] = b
			if !strings.HasSuffix(p, ".sig") && why != "" {
				invalid[p] = why
			}
		}
	}
	r.tm.push(files, nil)
	// A later file at the close's seq never takes it, though it sorts first.
	late := msg(10, message.KindAnswer, "bora", req.ID, ansBody)
	late.Ref, late.Answers = ans.Ref, map[int]message.AnswerStatus{1: message.Answered}
	lateFiles := r.signed(r.tm.ids["bora"], late)
	r.tm.push(lateFiles, nil)
	for p := range lateFiles {
		if !strings.HasSuffix(p, ".sig") {
			invalid[p] = "its seq 10 is 010-close.v1.md's, which the hub added first"
		}
	}
	out := r.tm.run("bora", "", exitOK, "", "", "show", thread) + r.tm.run("bora", "", exitOK, "", "", "show", other.Thread)
	for p, why := range invalid {
		check(t, "show", out, "== "+p+"\nINVALID, never acted on: "+why+"\n")
	}
	check(t, "show", out, "010-close.v1.md\nvalid, signed by ada: close")
	check(t, "status", r.tm.run("ada", "", exitOK, "", "", "status", thread), fmt.Sprintf("%s  %-15s  ada asked core-api  open: Q2\n", thread, "closed"))
	r.tm.run("bora", "", exitOK, "Invalid, never acted on (12):", "", "inbox")
}

// TestLostReply: when the draft's exact bytes are on the hub at its path
// under the sender's signature, approve finishes: it audits message.pushed
// and deletes the draft. Other bytes of the sender's at that path, or the
// same bytes signed by someone else, are not the draft: it moves to the
// next seq instead.
func TestLostReply(t *testing.T) {
	r := newReview(t)
	thread, _, _ := r.send(reqBody)
	r.tm.run("ada", "", exitOK, "at seq 2", "", "note", "--file", r.file("Polling stays until the webhook ships.\n"), thread)
	draft := func(name string) message.Message {
		raw, err := os.ReadFile(filepath.Join(r.tm.homes["ada"], "data", "drafts", thread, name))
		m, perr := message.Parse(raw)
		if err != nil || perr != nil {
			t.Fatal(err, perr)
		}
		return m
	}
	other := draft("002-note.v1.md")
	other.ID, other.Body = message.NewID(time.Now()), "Another note.\n"
	r.tm.push(r.signed(r.tm.ids["ada"], other), nil)
	r.tm.run("ada", "no\n", exitError, "Your draft moved from seq 2 to seq 3", "you typed", "approve", thread)
	r.tm.push(r.signed(r.tm.ids["carol"], draft("003-note.v1.md")), nil)
	r.tm.run("ada", "no\n", exitError, "Your draft moved from seq 3 to seq 4", "you typed", "approve", thread)

	r.tm.push(r.signed(r.tm.ids["ada"], draft("004-note.v1.md")), nil)
	out := r.tm.run("ada", "\n", exitOK, "/004-note.v1.md is on the hub already: an earlier approve sent it, and its reply was lost. Deleted the draft.\n", "", "approve", thread)
	if strings.Contains(out, "Type "+thread) {
		t.Errorf("approve asked to send a message the hub has:\n%s", out)
	}
	r.tm.run("ada", "x\n", exitError, "", "you have 0 drafts in thread "+thread, "approve", thread)
	entries, _ := audit.New(filepath.Join(r.tm.homes["ada"], "data", "audit.jsonl")).Read()
	if n := len(entries); n < 2 || events(entries[n-2:]) != "message.pushed draft.deleted" || !strings.Contains(entries[n-2].Detail, "its reply was lost") {
		t.Errorf("ada's audit log ends with %s: %+v", events(entries), entries[max(n-2, 0):])
	}
}

// TestRenumber: Bora's note takes seq 3 while Ada reads her follow-up at
// seq 3 (her pager pushes it). The push finds the seq taken, and approve
// moves the draft to seq 4 and shows it again: it needs the typed id again,
// and "no" stops it with the draft kept. The next approve sends it.
func TestRenumber(t *testing.T) {
	r := newReview(t)
	thread, _, req := r.send(reqBody)
	r.answered(thread, ansBody)
	r.tm.run("ada", "", exitOK, "at seq 3", "", "followup", "--file", r.file(fupBody), thread)
	now := time.Now().UTC().Truncate(time.Second)
	note := message.Message{ID: message.NewID(now), Thread: thread, Kind: message.KindNote, Seq: 3, Version: 1, From: "bora", To: req.To, Created: now, Body: "Back on Monday.\n"}
	clone := staged(t, r.tm.remote, r.signed(r.tm.ids["bora"], note))
	pager := r.file("#!/bin/sh\nHOME=" + clone + " git -C " + clone + " push -q origin HEAD:main >/dev/null 2>&1\ncat\n")
	if err := os.Chmod(pager, 0o700); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := runWith(r.tm, "ada", thread+"\nno\n", map[string]string{"PAGER": pager}, "approve", thread)
	t.Logf("ada: poke approve %s (typed %s, then no)\n%s", thread, thread, out)
	first, second, _ := strings.Cut(out, "Your draft moved from seq 3 to seq 4")
	if code != exitError || !strings.Contains(first, "seq: 3\n") || !strings.Contains(first, "/003-note.v1.md is taken: someone else wrote seq 3 of the thread first") ||
		!strings.Contains(second, "\n"+gutter+"seq: 4\n") || !strings.Contains(second, "Type "+thread+" to sign and send it") || !strings.Contains(stderr, `you typed "no"`) {
		t.Fatalf("approve exited %d; stderr %s", code, stderr)
	}
	if files := hubFiles(t, r.tm); strings.Contains(files, "004-") || strings.Contains(files, "003-followup") {
		t.Fatalf("the hub has the follow-up:\n%s", files)
	}
	out = r.tm.run("ada", thread+"\n", exitOK, "/004-followup.v1.md (hub commit", "", "approve", thread)
	sent(t, r.tm, out)
	entries, _ := audit.New(filepath.Join(r.tm.homes["ada"], "data", "audit.jsonl")).Read()
	if got := events(entries); !strings.Contains(got, "draft.created message.approved draft.edited message.approved message.pushed draft.deleted") {
		t.Errorf("ada's audit log: %s", got)
	}
}

// staged commits files in a clone of remote, as a hub writer outside poke,
// without pushing them, and returns the clone.
func staged(t *testing.T, remote string, files map[string][]byte) string {
	t.Helper()
	w := t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.name=x", "-c", "user.email=x@example.com"}, args...)...)
		cmd.Dir, cmd.Env = w, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + w, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("clone", "-q", remote, ".")
	for p, b := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(w, p)), 0o700)
		if err := os.WriteFile(filepath.Join(w, p), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "-A")
	git("commit", "-q", "-m", "by hand")
	return w
}

// TestApproveSeq: with two drafts in a thread, approve lists them and --seq
// picks one. The note at seq 4 goes first: it moves to seq 3 and the
// follow-up out of its way; then the follow-up, the one draft left, goes
// without --seq. Once Ada closes the thread, its follow-up leaves Bora's
// inbox.
func TestApproveSeq(t *testing.T) {
	r := newReview(t)
	thread, _, _ := r.send(reqBody)
	r.answered(thread, ansBody)
	r.tm.run("ada", "", exitOK, "at seq 3", "", "followup", "--file", r.file(fupBody), thread)
	r.tm.run("ada", "", exitOK, "at seq 4", "", "note", "--file", r.file("Polling stays until the webhook ships.\n"), thread)
	r.tm.run("ada", thread+"\n", exitError, "", "you have 2 drafts in thread "+thread+": seq 3 (followup), seq 4 (note); pick one with --seq", "approve", thread)
	r.tm.run("ada", thread+"\n", exitError, "", "you have no draft at seq 9 in thread "+thread, "approve", "--seq", "9", thread)
	out := r.tm.run("ada", thread+"\n", exitOK, "Your draft moved from seq 4 to seq 3", "", "approve", "--seq", "4", thread)
	if p := sentRe.FindStringSubmatch(out); p == nil || !strings.HasSuffix(p[1], "/003-note.v1.md") {
		t.Fatalf("approve --seq 4:\n%s", out)
	}
	sent(t, r.tm, out)
	out = r.tm.run("ada", thread+"\n", exitOK, "Your draft moved from seq 5 to seq 4", "", "approve", thread)
	check(t, "approve", out, "/004-followup.v1.md (hub commit")
	sent(t, r.tm, out)
	r.tm.run("ada", "", exitOK, fmt.Sprintf("%s  %-15s  ada asked core-api  open: Q2 Q3 Q4\n", thread, "open"), "", "status")
	r.tm.run("bora", "", exitOK, "Requests to your projects (1):\n  "+thread+"  followup from ada", "", "inbox")
	r.tm.run("ada", "", exitOK, "at seq 5", "", "close", thread)
	r.tm.run("ada", thread+"\n", exitOK, "/005-close.v1.md (hub commit", "", "approve", thread)
	r.tm.run("bora", "", exitOK, "Requests to your projects (0):", "", "inbox")
}
