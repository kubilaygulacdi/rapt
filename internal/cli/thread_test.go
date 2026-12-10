package cli

// Tests of slice 7b, the thread lifecycle: follow-up, note, close, status,
// the read-side rules for every kind, and approve's lost reply, renumbering
// and --seq.

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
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
		t.Logf("%s: rapt status %s\n%s", name, strings.Join(args, " "), out)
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
		&orphan: "the thread has no valid request or document that opens it before it",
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
// and deletes the draft. Other bytes of the sender's at that path are not
// the draft: it moves to the next seq. The same bytes signed by someone
// else are not the draft either, and since that file holds the draft's id,
// approve refuses to send a copy that would read as invalid (re-check of
// PR #12).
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
	mine := draft("003-note.v1.md")
	r.tm.push(r.signed(r.tm.ids["carol"], mine), nil)
	out := r.tm.run("ada", "no\n", exitError, "Your draft moved from seq 3 to seq 4", "its id "+mine.ID+" is taken on the hub, by 003-note.v1.md", "approve", thread)
	if strings.Contains(out, "Type "+thread) {
		t.Errorf("approve offered to send a copy whose id the hub has:\n%s", out)
	}

	r.tm.push(r.signed(r.tm.ids["ada"], draft("004-note.v1.md")), nil)
	out = r.tm.run("ada", "\n", exitOK, "/004-note.v1.md is on the hub already: an earlier approve sent it, and its reply was lost. Deleted the draft.\n", "", "approve", thread)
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
// moves the draft to seq 4 and shows it again. Ada pasted the id twice:
// the second one, typed before the new bytes appeared, is discarded (review
// of PR #12), so nothing is sent and the moved draft is kept. The next
// approve sends it.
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
	code, out, stderr := runWith(r.tm, "ada", thread+"\n"+thread+"\n", map[string]string{"PAGER": pager}, "approve", "--full", thread)
	t.Logf("ada: rapt approve %s (pasted %s twice)\n%s", thread, thread, out)
	first, second, _ := strings.Cut(out, "Your draft moved from seq 3 to seq 4")
	if code != exitError || !strings.Contains(first, "seq: 3\n") || !strings.Contains(first, "/003-note.v1.md is taken: someone else wrote seq 3 of the thread first") ||
		!strings.Contains(second, "\n"+flow.Gutter+"seq: 4\n") || !strings.Contains(second, "Type "+thread+" to sign and send it") || !strings.Contains(stderr, `you typed ""`) {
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

// staged commits files in a clone of remote, as a hub writer outside rapt,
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

// Regression tests from the independent review of PR #12, and two from that
// of PR #11 (ported without the MCP server).

// TestSymlinkAtNextSeq: a symlink at 002-note.v1.md claims seq 2 for the
// flow as for the hub's commit, so Bora's answer goes at seq 3 instead of
// being refused at seq 2 forever, and the symlink is listed invalid.
func TestSymlinkAtNextSeq(t *testing.T) {
	r := newReview(t)
	thread, p, _ := r.send(reqBody)
	r.tm.push(nil, map[string]string{path.Dir(p) + "/002-note.v1.md": "nowhere"})
	r.tm.run("bora", "", exitOK, "Drafted the answer in thread "+thread+" at seq 3", "", "reply", "--file", r.file(ansBody), thread)
	r.tm.run("bora", thread+"\n", exitOK, "/003-answer.v1.md (hub commit", "", "approve", thread)
	r.tm.run("ada", "", exitOK, "/002-note.v1.md\nINVALID, never acted on: read hub file "+path.Dir(p)+"/002-note.v1.md: not a regular file", "", "show", thread)
}

// TestVersionInsertCloses: Bora adds a close as version 2 of his answer,
// which sorts before Ada's follow-up; corrections don't exist yet, so it is
// invalid and the follow-up stays valid.
func TestVersionInsertCloses(t *testing.T) {
	r := newReview(t)
	thread, _, req := r.send(reqBody)
	ans := r.hubMsg(r.answered(thread, ansBody))
	r.tm.run("ada", "", exitOK, "at seq 3", "", "followup", "--file", r.file(fupBody), thread)
	r.tm.run("ada", thread+"\n", exitOK, "/003-followup.v1.md (hub commit", "", "approve", thread)
	now := time.Now().UTC().Truncate(time.Second)
	cl := message.Message{ID: message.NewID(now), Thread: thread, Kind: message.KindClose, Seq: 2, Version: 2, Supersedes: ans.ID,
		From: "bora", To: req.To, Created: now, Body: "Closed.\n"}
	r.tm.push(r.signed(r.tm.ids["bora"], cl), nil)
	out := r.tm.run("ada", "", exitOK, "002-close.v2.md\nINVALID, never acted on: corrections are not supported yet", "", "show", thread)
	check(t, "show", out, "003-followup.v1.md\nvalid, signed by ada")
	r.tm.run("bora", "", exitOK, "Requests to your projects (1):", "", "inbox")
}

// TestVersionInsertRetargets: Ada adds a follow-up with other questions as
// version 2 of seq 2, under the id of her real follow-up, which Bora's
// answer replies to. It is invalid, and Bora's answer still answers what he
// was asked.
func TestVersionInsertRetargets(t *testing.T) {
	r := newReview(t)
	thread, _, req := r.send(reqBody)
	ans := r.hubMsg(r.answered(thread, ansBody))
	r.tm.run("ada", "", exitOK, "at seq 3", "", "followup", "--file", r.file(fupBody), thread)
	fup := r.hubMsg(sentRe.FindStringSubmatch(r.tm.run("ada", thread+"\n", exitOK, "/003-followup.v1.md", "", "approve", thread))[1])
	r.answered(thread, ans2Body)
	now := time.Now().UTC().Truncate(time.Second)
	fake := message.Message{ID: fup.ID, Thread: thread, Kind: message.KindFollowup, Seq: 2, Version: 2, Supersedes: ans.ID,
		From: "ada", To: req.To, Created: now, InReplyTo: ans.ID, Questions: []int{3, 4},
		Body: strings.NewReplacer("Which refund states exist?", "May we drop the refunds table in production?",
			"Is a failed refund retried?", "Do you waive the review for it?").Replace(fupBody)}
	r.tm.push(r.signed(r.tm.ids["ada"], fake), nil)
	out := r.tm.run("bora", "", exitOK, "002-followup.v2.md\nINVALID, never acted on: ", "", "show", thread)
	check(t, "show", out, "003-followup.v1.md\nvalid, signed by ada")
	check(t, "show", out, "004-answer.v1.md\nvalid, signed by bora")
}

// TestRequestVersionTakesID: a later request version is the requester's to
// write, but not under an id the hub had first: Ada's version 2 reuses her
// follow-up's id and sorts before it. The follow-up, added first, keeps the
// id, and Bora's answer to it stays valid.
func TestRequestVersionTakesID(t *testing.T) {
	r := newReview(t)
	thread, _, req := r.send(reqBody)
	r.answered(thread, ansBody)
	r.tm.run("ada", "", exitOK, "at seq 3", "", "followup", "--file", r.file(fupBody), thread)
	fup := r.hubMsg(sentRe.FindStringSubmatch(r.tm.run("ada", thread+"\n", exitOK, "/003-followup.v1.md", "", "approve", thread))[1])
	r.answered(thread, ans2Body)
	v2 := req
	v2.ID, v2.Version, v2.Supersedes, v2.Created = fup.ID, 2, req.ID, time.Now().UTC().Truncate(time.Second)
	r.tm.push(r.signed(r.tm.ids["ada"], v2), nil)
	out := r.tm.run("bora", "", exitOK, "001-request.v2.md\nINVALID, never acted on: its id "+fup.ID+" is 003-followup.v1.md's, which the hub added first", "", "show", thread)
	check(t, "show", out, "004-answer.v1.md\nvalid, signed by bora")
}

// TestStatusGoesOn: a thread that can't be read is listed invalid in
// 'rapt status', and the other threads are still shown. Carol's thread to
// core-api gets 100,001 junk files in its home folder, more than a hub
// folder may hold, and Ada a request of her own under the same id in a
// later folder: the thread stays unreadable, never Ada's.
func TestStatusGoesOn(t *testing.T) {
	r := newReview(t)
	thread, _, _ := r.send(reqBody)
	cth := threadRe.FindString(r.tm.run("carol", "", exitOK, "Drafted the request", "", "ask", "--file", r.file(reqBody), "core-api"))
	creq := r.hubMsg(sentRe.FindStringSubmatch(r.tm.run("carol", cth+"\n", exitOK, "Sent threads/", "", "approve", cth))[1])
	wide(t, r.tm.remote, path.Dir(message.LocationOf(creq.Created.Year(), creq).Path()), 100_001)
	takeover := creq
	takeover.ID, takeover.From, takeover.Created = message.NewID(time.Now()), "ada", time.Date(2000, 1, 2, 3, 4, 5, 0, time.UTC)
	r.tm.push(r.signed(r.tm.ids["ada"], takeover), nil)
	for _, name := range []string{"bora", "ada"} {
		out := r.tm.run(name, "", exitOK, fmt.Sprintf("%s  %-15s  ada asked core-api  open: Q1 Q2\n", thread, "open"), "", "status")
		check(t, name+"'s status", out, "Invalid, never acted on (1):\n  threads/*/"+cth+": list hub directory ")
		if strings.Contains(out, cth+"  open") {
			t.Errorf("%s's status shows a thread whose home folder can't be read:\n%s", name, out)
		}
	}
	r.tm.run("carol", "", exitError, "", "more than 100000 entries", "status", cth)
}

// wide adds n junk files under dir on the hub's main, as a hub pusher
// outside rapt can.
func wide(t *testing.T, remote, dir string, n int) {
	t.Helper()
	w := t.TempDir()
	git := func(stdin string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=x", "-c", "user.email=x@example.com"}, args...)...)
		cmd.Dir, cmd.Env = w, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + w, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("", "clone", "-q", "--no-checkout", remote, ".")
	git("", "read-tree", "HEAD")
	blob := git("x\n", "hash-object", "-w", "--stdin")
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "100644 %s\t%s/j%06d\n", blob, dir, i)
	}
	git(b.String(), "update-index", "--index-info")
	git("", "commit", "-q", "-m", "junk")
	git("", "push", "-q", "origin", "HEAD:main")
}

// TestUnreadableFolder (re-check of PR #12): a folder of a thread that is
// not its home and can't be read (100,001 junk files) is listed invalid;
// the thread itself reads as before.
func TestUnreadableFolder(t *testing.T) {
	r := newReview(t)
	thread, _, _ := r.send(reqBody)
	wide(t, r.tm.remote, "threads/2000/"+thread, 100_001)
	out := r.tm.run("bora", "", exitOK, "Requests to your projects (1):\n  "+thread, "", "inbox")
	check(t, "inbox", out, "Invalid, never acted on (1):\n  threads/2000/"+thread+": this folder of thread "+thread+" can't be read: list hub directory ")
	r.tm.run("bora", "", exitOK, "/001-request.v1.md\nvalid, signed by ada: request", "", "show", thread)
}

// TestBadYearFolder (re-check of PR #12): a year folder whose name
// CheckPath refuses, holding a real thread's id, is left out, not even
// listed: the thread reads as before.
func TestBadYearFolder(t *testing.T) {
	r := newReview(t)
	thread, _, _ := r.send(reqBody)
	r.tm.push(map[string][]byte{"threads/20 26/" + thread + "/x": []byte("x")}, nil)
	if out := r.tm.run("bora", "", exitOK, "Requests to your projects (1):", "", "inbox"); strings.Contains(out, "Invalid") {
		t.Errorf("the inbox reads a folder whose path CheckPath refuses:\n%s", out)
	}
	r.tm.run("bora", "", exitOK, "valid, signed by ada: request", "", "show", thread)
}

// TestDeepJunk (re-check of PR #12): 420 nested folders of 200-character
// names in a junk thread folder: rapt never reads below
// threads/<year>/<thread>, so inbox and show go on for everyone.
func TestDeepJunk(t *testing.T) {
	r := newReview(t)
	thread, _, _ := r.send(reqBody)
	w := t.TempDir()
	git := func(stdin string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=x", "-c", "user.email=x@example.com"}, args...)...)
		cmd.Dir, cmd.Env = w, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + w, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("", "clone", "-q", "--bare", r.tm.remote, ".")
	tree := git("100644 blob "+git("x", "hash-object", "-w", "--stdin")+"\tx\n", "mktree")
	for range 420 {
		tree = git("040000 tree "+tree+"\t"+strings.Repeat("d", 200)+"\n", "mktree")
	}
	for _, level := range []string{"T-junk01", "2026x"} {
		tree = git("040000 tree "+tree+"\t"+level+"\n", "mktree")
	}
	years := git("", "ls-tree", "main:threads")
	threads := git(strings.Replace(git("", "ls-tree", tree), "\n", "", -1)+"\n"+years+"\n", "mktree")
	var top []string
	for _, l := range strings.Split(git("", "ls-tree", "main"), "\n") {
		if strings.HasSuffix(l, "\tthreads") {
			l = "040000 tree " + threads + "\tthreads"
		}
		top = append(top, l)
	}
	commit := git("", "commit-tree", git(strings.Join(top, "\n")+"\n", "mktree"), "-p", "main", "-m", "junk")
	git("", "push", "-q", r.tm.remote, commit+":refs/heads/main")
	r.tm.run("bora", "", exitOK, "Requests to your projects (1):", "", "inbox")
	r.tm.run("bora", "", exitOK, "valid, signed by ada: request", "", "show", thread)
	r.tm.run("ada", "", exitOK, thread+"  open", "", "status")
}

// TestLateRequestVersion (re-check of PR #12): Ada adds a request version 2
// asking Q1-Q5 after her follow-up (Q3-Q4) and Bora's answer to it. Until
// corrections, no version above 1 is valid, so both stay valid.
func TestLateRequestVersion(t *testing.T) {
	r := newReview(t)
	thread, _, req := r.send(reqBody)
	r.answered(thread, ansBody)
	r.tm.run("ada", "", exitOK, "at seq 3", "", "followup", "--file", r.file(fupBody), thread)
	r.tm.run("ada", thread+"\n", exitOK, "/003-followup.v1.md", "", "approve", thread)
	r.answered(thread, ans2Body)
	v2 := req
	v2.ID, v2.Version, v2.Supersedes, v2.Questions = message.NewID(time.Now()), 2, req.ID, []int{1, 2, 3, 4, 5}
	v2.Body = strings.Replace(reqBody, "**Q2.** Which refund fields are safe to send?\n", "**Q2.** Which refund fields are safe to send?\n**Q3.** a?\n**Q4.** b?\n**Q5.** c?\n", 1)
	r.tm.push(r.signed(r.tm.ids["ada"], v2), nil)
	out := r.tm.run("bora", "", exitOK, "/001-request.v2.md\nINVALID, never acted on: corrections are not supported yet", "", "show", thread)
	check(t, "show", out, "003-followup.v1.md\nvalid, signed by ada")
	check(t, "show", out, "004-answer.v1.md\nvalid, signed by bora")
}

// TestSeqPast999: from seq 1000 on, file names no longer sort as seqs do.
// Junk .sig names push Bora's answer to seq 999 and Ada's follow-up to
// 1000, which is checked after the answer it replies to and stays valid.
func TestSeqPast999(t *testing.T) {
	r := newReview(t)
	thread, p, _ := r.send(reqBody)
	junk := map[string][]byte{}
	for s := 2; s <= 998; s++ {
		junk[fmt.Sprintf("%s/%03d-note.v1.md.sig", path.Dir(p), s)] = []byte("x")
	}
	r.tm.push(junk, nil)
	if a := r.answered(thread, ansBody); !strings.HasSuffix(a, "/999-answer.v1.md") {
		t.Fatalf("the answer went to %s", a)
	}
	r.tm.run("ada", "", exitOK, "at seq 1000", "", "followup", "--file", r.file(fupBody), thread)
	r.tm.run("ada", thread+"\n", exitOK, "/1000-followup.v1.md (hub commit", "", "approve", thread)
	r.tm.run("bora", "", exitOK, "/1000-followup.v1.md\nvalid, signed by ada", "", "show", thread)
	r.tm.run("bora", "", exitOK, "Requests to your projects (1):", "", "inbox")
	r.tm.run("ada", "", exitOK, fmt.Sprintf("%s  %-15s  ada asked core-api  open: Q2 Q3 Q4\n", thread, "open"), "", "status")
}

// TestAnswerRefProject (review of PR #11): an owner of core-api signs an
// answer whose ref names another project; it is invalid, so nothing
// presents it as that project's code.
func TestAnswerRefProject(t *testing.T) {
	r := newReview(t)
	thread, _, req := r.send(reqBody)
	now := time.Now().UTC().Truncate(time.Second)
	a := message.Message{ID: message.NewID(now), Thread: thread, Kind: message.KindAnswer, Seq: 2, Version: 1, From: "bora", To: req.To, Created: now,
		Ref: message.Ref{Project: "auth-service", Commit: "0123456789abcdef0123456789abcdef01234567"}, InReplyTo: req.ID,
		Answers: map[int]message.AnswerStatus{1: message.Answered, 2: message.NotFound}, Body: ansBody}
	r.tm.push(r.signed(r.tm.ids["bora"], a), nil)
	r.tm.run("ada", "", exitOK, "/002-answer.v1.md\nINVALID, never acted on: its ref is auth-service's code, not core-api's\n", "", "show", thread)
	r.tm.run("ada", "", exitOK, "Answers to your requests (0):", "", "inbox")
}

// TestJunkYearsFastThread (review of PR #11): 2,000 junk year folders
// under threads/ cost flow.Thread one listing, not a git call each.
func TestJunkYearsFastThread(t *testing.T) {
	r := newReview(t)
	thread, _, _ := r.send(reqBody)
	files := map[string][]byte{}
	for i := range 2000 {
		files[fmt.Sprintf("threads/j%05d/x", i)] = []byte("x")
	}
	r.tm.push(files, nil)
	f, err := openFlow(context.Background(), r.env(io.Discard, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	dir, _, err := f.Thread(thread)
	took := time.Since(start)
	t.Logf("flow.Thread with 2,000 junk year folders: %v", took)
	if err != nil || dir == "" || took > time.Second {
		t.Errorf("flow.Thread with 2,000 junk year folders took %v: %q, %v", took, dir, err)
	}
}

// fatPush has a hub pusher outside rapt add, on main, 4,200 folders with
// 4,000-character names (16 MiB of names, almost nothing to push) to each
// of the year folders years, keeping what they hold; with flood, also
// 4,200 such year folders right under threads/.
func fatPush(t *testing.T, remote string, years []string, flood bool) {
	t.Helper()
	w := t.TempDir()
	git := func(stdin string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=x", "-c", "user.email=x@example.com"}, args...)...)
		cmd.Dir, cmd.Env = w, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + w, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%.300s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("", "clone", "-q", "--bare", remote, ".")
	sub := git("100644 blob "+git("x", "hash-object", "-w", "--stdin")+"\tx\n", "mktree")
	var junk strings.Builder
	for i := range 4200 {
		fmt.Fprintf(&junk, "040000 tree %s\t%s%04d\n", sub, strings.Repeat("d", 3996), i)
	}
	entries := map[string]string{} // name in threads/ -> its ls-tree line
	for _, l := range strings.Split(git("", "ls-tree", "main:threads"), "\n") {
		_, name, _ := strings.Cut(l, "\t")
		entries[name] = l
	}
	for _, y := range years {
		have := ""
		if _, ok := entries[y]; ok {
			have = git("", "ls-tree", "main:threads/"+y) + "\n"
		}
		entries[y] = "040000 tree " + git(have+junk.String(), "mktree") + "\t" + y
	}
	lines := slices.Collect(maps.Values(entries))
	if flood {
		lines = append(lines, strings.TrimSpace(junk.String()))
	}
	threads := git(strings.Join(lines, "\n")+"\n", "mktree")
	var top []string
	for _, l := range strings.Split(git("", "ls-tree", "main"), "\n") {
		if strings.HasSuffix(l, "\tthreads") {
			l = "040000 tree " + threads + "\tthreads"
		}
		top = append(top, l)
	}
	commit := git("", "commit-tree", git(strings.Join(top, "\n")+"\n", "mktree"), "-p", "main", "-m", "junk")
	git("", "push", "-q", remote, commit+":refs/heads/main")
}

// TestFatYear (final check of PR #12): a junk year folder threads/2099 of
// 16 MiB of names is read on its own budget: inbox and status list it
// invalid and show the real thread, and show, reply and approve work. Then
// 4,200 such year folders right under threads/ make threads/ itself too
// large to read: rapt then checks all 10,000 four-digit years, and nothing
// changes.
func TestFatYear(t *testing.T) {
	r := newReview(t)
	thread, _, _ := r.send(reqBody)
	check := func(phase string) {
		t.Helper()
		r.tm.run("bora", "", exitOK, "valid, signed by ada: request", "", "show", thread)
		out := r.tm.run("bora", "", exitOK, "Requests to your projects (1):\n  "+thread, "", "inbox")
		want := "  threads/2099: year folder threads/2099 is too large to read\n"
		if !strings.Contains(out, "Invalid, never acted on (1):\n"+want) {
			t.Errorf("%s: bora's inbox:\n%.600s", phase, out)
		}
		out = r.tm.run("ada", "", exitOK, fmt.Sprintf("%s  %-15s  ada asked core-api", thread, "open"), "", "status")
		check(t, phase+": ada's status", out, "Invalid, never acted on (1):\n"+want)
	}
	fatPush(t, r.tm.remote, []string{"2099"}, false)
	check("a fat year")
	r.tm.run("bora", "", exitOK, "at seq 2", "", "reply", "--file", r.file(ansBody), thread)
	fatPush(t, r.tm.remote, nil, true)
	check("a fat threads/")
	r.tm.run("bora", thread+"\n", exitOK, "/002-answer.v1.md (hub commit", "", "approve", thread)
	r.tm.run("ada", "", exitOK, fmt.Sprintf("%s  %-15s  ada asked core-api  open: Q2\n", thread, "partly_answered"), "", "status")
}

// TestFatHomeYear (final check of PR #12): 16 MiB of junk names in the
// real thread's own year folder: a thread lookup checks only its own path
// in each year, so show, reply and approve work; inbox lists the year as
// too large to read.
func TestFatHomeYear(t *testing.T) {
	r := newReview(t)
	thread, p, _ := r.send(reqBody)
	year := path.Dir(path.Dir(p))
	fatPush(t, r.tm.remote, []string{path.Base(year)}, false)
	r.tm.run("bora", "", exitOK, "valid, signed by ada: request", "", "show", thread)
	r.tm.run("bora", "", exitOK, "at seq 2", "", "reply", "--file", r.file(ansBody), thread)
	r.tm.run("bora", thread+"\n", exitOK, "/002-answer.v1.md (hub commit", "", "approve", thread)
	r.tm.run("bora", "", exitOK, "Invalid, never acted on (1):\n  "+year+": year folder "+year+" is too large to read\n", "", "inbox")
	r.tm.run("ada", "", exitOK, fmt.Sprintf("%s  %-15s  ada asked core-api  open: Q2\n", thread, "partly_answered"), "", "status", thread)
}
