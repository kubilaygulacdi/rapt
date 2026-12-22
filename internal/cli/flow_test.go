package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

const reqBody = `# Refund webhook: checkout-web and core-api

## Context

checkout-web polls core-api for refund states.

## What we plan

A webhook that core-api calls when a refund changes state.

## What we need from core-api

Where refunds change state, and what a call could carry.

## Questions

**Q1.** Where does a refund change state?
**Q2.** Which refund fields are safe to send?

## Rules for the answering agent

Cite file:line.

## Answer format

One section per question.
`

const ansBody = `# Answer: refund webhook

## Sources used

- src/refunds/job.go

## Read first

src/refunds/job.go drives every state change.

## Answers

**A1.** [answered] In advance(), src/refunds/job.go:40.
**A2.** [not_found] There is no field list yet.

## Still open

Q2, Q3.
`

// wholeAns is ansBody as a short view shows whole: no text of its own
// outside its answers, each answer one sentence, so approve and deliver
// show it short (flow.Unshown).
const wholeAns = "## Sources used\n\nNone.\n\n## Read first\n\nNone.\n\n## Answers\n\n**A1.** [answered] In advance(), src/refunds/job.go:40.\n**A2.** [not_found] There is no field list yet.\n\n## Still open\n\nQ2.\n"

var (
	threadRe = regexp.MustCompile(`T-[0-9a-z]{6}`)
	sentRe   = regexp.MustCompile(`Sent (\S+ \S+)\.`) // "Sent bora 7.", "Sent Bora #7.", "Sent your note."
)

// TestFlow is the first end-to-end flow on a local bare hub: Ada sends a
// document to core-api, Bora's project, through the gate; in a question
// thread an older rapt asked, Bora sees the request in her inbox and sends
// her answer through the gate; Ada sees the answer. Forged messages are
// listed as invalid.
func TestFlow(t *testing.T) {
	tm := newTeam(t, "ada", "bora", "carol")
	tm.run("ada", "", exitOK, "", "", "hub", "init", tm.remote)
	for _, name := range []string{"bora", "carol"} {
		tm.run(name, "", exitOK, "", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
		tm.run("ada", "", exitOK, "", "", "team", "approve", "--fingerprint", tm.fp(name), name)
	}
	core := repo(t, "core-api", "https://example.com/team/core-api.git")
	tm.wd["bora"] = core
	tm.run("bora", "", exitOK, "", "", "register", "project", "--allow", "ada,bora")
	tm.run("ada", "", exitOK, "Approved core-api v1.", "", "project", "approve", "--fingerprint", tm.fp("bora"), "core-api")
	dir := t.TempDir()
	file := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// Ada's document, drafted: nothing reaches the hub.
	doc := tm.draftDocument("ada", "core-api", reqBody)
	noThreads := func() {
		t.Helper()
		if files := hubFiles(t, tm); strings.Contains(files, "threads/") {
			t.Fatalf("the hub has messages:\n%s", files)
		}
	}
	noThreads()

	// The gate: no terminal, no --yes, the front matter is rapt's, and
	// anything but the thread id stops it.
	tm.run("ada", "", exitError, "", "approve shows the draft and reads your confirmation only on the terminal it runs in the foreground of, and this process has no controlling terminal: run 'rapt approve "+doc+"' yourself in a terminal, not through an agent or a '!' shell. Nothing was sent", "approve", doc)
	tm.run("ada", "", exitUsage, "", "flag provided but not defined: -yes", "approve", "--yes", doc)
	clobber, addQ3 := file("clobber", "#!/bin/sh\necho hi >\"$1\"\n"), file("add-q3", "#!/bin/sh\necho '**Q3.** Is the refund job retried?' >>\"$1\"\n")
	code, _, stderr := runWith(tm, "ada", "", map[string]string{"EDITOR": clobber}, "approve", "--edit", doc)
	check(t, "approve --edit stderr", stderr, "the front matter, between the --- lines, is rapt's")
	code2, out, stderr := runWith(tm, "ada", doc[:5]+"\n", map[string]string{"EDITOR": addQ3, "PAGER": "cat"}, "approve", "--full", "--edit", doc)
	if code != exitError || code2 != exitError || !strings.Contains(out, "kind: document\n") || !strings.Contains(out, "\n"+flow.Gutter+"**Q3.** Is the refund job retried?\n") {
		t.Fatalf("approve --edit: codes %d, %d; stdout:\n%s", code, code2, out)
	}
	check(t, "approve stderr", stderr, "nothing was sent and the draft is kept")
	noThreads()

	// Typing the thread id sends exactly the bytes shown.
	out = tm.run("ada", doc+"\n", exitOK, "Sent ", "", "approve", doc)
	t.Logf("ada: rapt approve %s (typed %s)\n%s", doc, doc, out)
	if strings.Contains(out, "hub commit") {
		t.Fatal("send confirmation shows a hub commit")
	}
	shown := sent(t, tm, out)
	tm.run("ada", doc+"\n", exitError, "", "you have no draft in that thread", "approve", doc)
	entries, err := audit.New(filepath.Join(tm.homes["ada"], "data", "audit.jsonl")).Read()
	sum := sha256.Sum256([]byte(shown))
	if events(entries) != "draft.created draft.edited message.approved message.pushed draft.deleted" || err != nil || entries[2].ContentSHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("ada's audit log: %s, %v; %+v", events(entries), err, entries)
	}

	// Ada's request, as an older rapt sent it: Bora sees it, answers it and
	// sends the answer through the gate.
	thread, _, _ := tm.askedBy("ada", "core-api", reqBody)
	out = tm.runTerm("bora", "", exitOK, "Requests to your projects (1):\n  ada 2  request from ada to core-api (owners bora), ", "", "inbox")
	t.Logf("bora: rapt inbox\n%s", out)
	check(t, "bora's inbox", out, `, Q1-Q2  "Refund webhook: checkout-web and core-api"`+"\nAnswers to your requests (0):\n")
	// To her agent's shell, no title Ada wrote: neither her request's nor
	// her document's, not given to it.
	out = tm.run("bora", "", exitOK, "Requests to your projects (1):\n  ada 2  request from ada to core-api (owners bora), ", "", "inbox")
	check(t, "bora's inbox to her agent", out, ", Q1-Q2\nAnswers to your requests (0):\nDocuments to you (1):\n  ada 1  document from ada to core-api (owners bora), ")
	if strings.Contains(out, "Refund") {
		t.Errorf("bora's agent reads Ada's titles:\n%s", out)
	}
	tm.run("bora", "", exitOK, "", "", "inbox")
	tm.draftReply("bora", thread, ansBody)
	out = tm.run("bora", thread+"\n", exitOK, "Sent ada 3.", "", "approve", thread)
	t.Logf("bora: rapt approve %s (typed %s)\n%s", thread, thread, out)
	sent(t, tm, out)
	tm.run("bora", "", exitOK, "Requests to your projects (0):\n", "", "inbox")
	entries, _ = audit.New(filepath.Join(tm.homes["bora"], "data", "audit.jsonl")).Read()
	// The two arrivals in the order the inbox read their threads, which
	// their random ids decide.
	got := strings.Fields(events(entries))
	if len(got) != 6 || !slices.Equal(slices.Sorted(slices.Values(got[:2])), []string{"document.received", "request.received"}) ||
		strings.Join(got[2:], " ") != "draft.created message.approved message.pushed draft.deleted" {
		t.Errorf("bora's audit log: %s", strings.Join(got, " "))
	}

	head := strings.TrimSpace(gitIn(t, core, "rev-parse", "HEAD"))
	out = tm.runTerm("ada", "", exitOK, "Answers to your requests (1):\n  bora 3  answer from bora to core-api (owners bora), ", "", "inbox")
	t.Logf("ada: rapt inbox\n%s", out)
	check(t, "ada's inbox", out, ", at core-api@"+head[:12]+", 1 answered, 1 not_found  \"Answer: refund webhook\"\n")
	for name, text := range map[string]string{"ada": "\nnot delivered to your agent: your human delivers it in rapt\n", "bora": "\n" + flow.Gutter + "**A1.** [answered] In advance()"} {
		out = tm.run(name, "", exitOK, "== ", "", "show", thread) // to an agent's shell: Ada's has not had it delivered
		for _, want := range []string{"\nvalid, signed by ada: request from ada to core-api", "\nvalid, signed by bora: answer from bora to core-api", text} {
			check(t, name+"'s show", out, want)
		}
	}

	// Forgeries, pushed by hand, are listed invalid and never acted on.
	hubID := hubOf(t, tm, "ada").ID()
	mallory, _, err := identity.Create(filepath.Join(t.TempDir(), "identity"), "mallory", "Mallory")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	request := func(from string) message.Message {
		return message.Message{ID: message.NewID(now), Thread: message.NewThreadID(), Kind: message.KindRequest, Seq: 1, Version: 1, From: from,
			To: message.To{Project: "core-api", Owners: []string{"bora"}}, Created: now, Questions: []int{1, 2}, Body: reqBody}
	}
	files := map[string][]byte{}
	forge := func(by identity.Identity, m message.Message, tamper bool) string {
		b, err := message.Render(m)
		p := message.LocationOf(now.Year(), m).Path()
		sig, serr := by.Sign(identity.Target{Hub: hubID, Path: p, Purpose: identity.Author}, b)
		if err != nil || serr != nil {
			t.Fatal(err, serr)
		}
		if tamper {
			b = bytes.Replace(b, []byte("safe"), []byte("SAFE"), 1)
		}
		files[p], files[p+".sig"] = b, sig
		return p
	}
	byAda := request("ada")
	forge(tm.ids["ada"], byAda, false)
	invalid := map[string]string{
		forge(mallory, request("mallory"), false):       "its sender mallory is not a member",
		forge(tm.ids["carol"], request("carol"), false): "carol is not on project core-api's allow list",
		forge(tm.ids["ada"], request("ada"), true):      "verify: signature does not match",
		forge(tm.ids["carol"], message.Message{ID: message.NewID(now), Thread: byAda.Thread, Kind: message.KindAnswer, Seq: 2, Version: 1, From: "carol",
			To: byAda.To, Created: now, Ref: message.Ref{Project: "core-api", Commit: "4d5e6f7"}, InReplyTo: byAda.ID,
			Answers: map[int]message.AnswerStatus{1: message.Answered}, Body: ansBody}, false): "carol is not an owner of core-api",
	}
	tm.push(files, nil)
	for _, name := range []string{"ada", "bora"} {
		out = tm.runTerm(name, "", exitOK, "Invalid, never acted on (4):\n", "", "inbox")
		for p, why := range invalid {
			check(t, name+"'s inbox", out, "  "+p+": "+why+"\n")
		}
		// To an agent's shell, counted, never named or why.
		agent := tm.run(name, "", exitOK, "Invalid, never acted on (4):\n  not shown to your agent: your human reads them in rapt, or in their own terminal\n", "", "inbox")
		for p, why := range invalid {
			if strings.Contains(agent, p) || strings.Contains(agent, why) {
				t.Errorf("%s's agent reads the invalid %s: %s", name, p, why)
			}
		}
	}
	t.Logf("bora: rapt inbox, after the forgeries\n%s", out)
	check(t, "bora's inbox", out, "Requests to your projects (1):\n  "+tm.ref("bora", byAda.Thread, 1)+"  request from ada")
	tm.run("ada", "", exitOK, "Answers to your requests (1):\n  "+tm.ref("ada", thread, 2)+"  answer from bora", "", "inbox")
	tm.runTerm("ada", "", exitOK, "INVALID, never acted on: carol is not an owner of core-api", "", "show", "--full", byAda.Thread)
	if out = tm.run("ada", "", exitOK, "== an invalid file of the thread\nINVALID, never acted on: not shown to your agent: your human reads it in rapt, or in their own terminal\n", "", "show", byAda.Thread); strings.Contains(out, "carol") {
		t.Errorf("ada's agent reads why a file is invalid:\n%s", out)
	}
}

// sent checks that approve showed the bytes it sent: a short view of the
// file now on the hub's main, every line of it at column 0 rapt's own (its
// question, its note on the flagged lines, a flag, its last line), the
// rest indented or after a gutter. If the short view would omit lines,
// compare the entire displayed file to the signed file on the hub.
func sent(t *testing.T, tm *team, out string) string {
	t.Helper()
	if strings.Contains(out, "bytes, sha256 ") {
		t.Error("approve printed the byte count and digest")
	}
	m := sentRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("approve stdout:\n%s", out)
	}
	m[1] = tm.lastSent()
	blob := gitIn(t, tm.remote, "cat-file", "blob", "main:"+m[1])
	if full := regexp.MustCompile(`(?m)^The short view leaves out [0-9]+ lines?, so here is the full text\.\nrapt will sign and send this text as ` +
		regexp.QuoteMeta(m[1]) + `; each line follows .*\n`).FindStringIndex(out); full != nil {
		if !strings.HasPrefix(out[full[1]:], exact([]byte(blob))) {
			t.Errorf("the hub has %s as %q; approve showed:\n%s", m[1], blob, out)
		}
		return blob
	}
	end := fmt.Sprintf("--full shows all %d lines, exactly.\n", strings.Count(blob, "\n"))
	view, _, ok := strings.Cut(out, end)
	if !ok {
		t.Errorf("the hub has %s as %q; approve showed:\n%s", m[1], blob, out)
	}
	lines := strings.Split(view, "\n")
	for i := len(lines) - 1; i > 0 && ok; i-- {
		if l := lines[i-1]; regexp.MustCompile(`^(Ask|Follow up with|Send|Close) .*\?$`).MatchString(l) {
			break
		} else if !strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, flow.Gutter) && !strings.HasPrefix(l, flow.More) && l != "Each line with a scanner flag, in full:" {
			t.Errorf("approve showed a line of the message at column 0: %q", l)
		}
	}
	return blob
}

// exact is blob, a message file, as approve and deliver show it with
// --full on an 80-column terminal: each line after the gutter.
func exact(blob []byte) string {
	var b strings.Builder
	for _, l := range flow.Exact(blob) {
		b.WriteString(flow.Screen(l.Text+"\n", 80))
	}
	return b.String()
}

// runWith runs rapt as name on a terminal where typed is typed, with env
// on top of RAPT_HOME.
func runWith(tm *team, name, typed string, env map[string]string, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := Run(context.Background(), args, Env{
		Stdout: &out, Stderr: &errOut,
		Getenv: func(k string) string {
			if k == "RAPT_HOME" {
				return tm.homes[name]
			}
			return env[k]
		},
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		},
		Stdin:      strings.NewReader(typed),
		IsTerminal: func() bool { return true },
		TTY:        func() (io.ReadWriteCloser, error) { return fakeTTY{strings.NewReader(typed), &out}, nil },
	})
	return code, out.String(), errOut.String()
}

func hubOf(t *testing.T, tm *team, name string) *hub.Git {
	t.Helper()
	home := tm.homes[name]
	g, err := hub.Open(hub.Opts{Paths: config.Paths{Config: filepath.Join(home, "config"), Data: filepath.Join(home, "data")},
		Handle: tm.ids[name].Handle, Env: []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// hubFiles lists the files on the hub's main.
func hubFiles(t *testing.T, tm *team) string {
	t.Helper()
	return gitIn(t, tm.remote, "ls-tree", "-r", "--name-only", "main")
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

func events(es []audit.Entry) string {
	var s []string
	for _, e := range es {
		s = append(s, string(e.Event))
	}
	return strings.Join(slices.Clip(s), " ")
}

// lastSent is the hub path of the message pushed last.
func (tm *team) lastSent() string {
	tm.t.Helper()
	for p := range strings.Lines(gitIn(tm.t, tm.remote, "log", "-1", "--format=", "--name-only", "main", "--", "threads/")) {
		if p = strings.TrimSpace(p); strings.HasSuffix(p, ".md") {
			return p
		}
	}
	tm.t.Fatal("no message on the hub")
	return ""
}

// ref is how name names the document at seq of thread: "emma 7".
func (tm *team) ref(name, thread string, seq int) string {
	tm.t.Helper()
	f := tm.flowOf(name)
	n, err := f.Numbers()
	if err != nil {
		tm.t.Fatal(err)
	}
	_, msgs, _ := f.Thread(thread)
	for _, m := range msgs {
		if m.Err == nil && m.Msg.Seq == seq {
			return n.Ref(n.Of(m.Path))
		}
	}
	tm.t.Fatalf("no valid message at seq %d of %s", seq, thread)
	return ""
}
