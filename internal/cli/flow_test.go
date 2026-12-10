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
	sentRe   = regexp.MustCompile(`Sent (\S+) \(hub commit`)
)

// TestFlow is the first end-to-end flow on a local bare hub: Ada asks
// core-api, Bora's project, and sends the request through the gate; Bora
// sees it in her inbox, answers and sends that through the gate; Ada sees
// the answer. Forged messages are listed as invalid.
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
	req, ans := file("req.md", reqBody), file("ans.md", ansBody)

	// Ada drafts the request: nothing reaches the hub.
	tm.run("ada", "", exitUsage, "", "want one argument, <project>, and --file", "ask", "core-api")
	tm.run("carol", "", exitError, "", "carol is not on project core-api's allow list", "ask", "--file", req, "core-api")
	tm.run("ada", "", exitError, "", "line 18 holds U+202E, which a terminal does not show as written", "ask", "--file", file("bidi.md", strings.Replace(reqBody, "polls", "polls\u202e", 1)), "core-api")
	out := tm.run("ada", "", exitOK, "Drafted the request in thread T-", "", "ask", "--file", req, "core-api")
	t.Logf("ada: rapt ask --file req.md core-api\n%s", out)
	thread := threadRe.FindString(out)
	check(t, "ask stdout", out, "Nothing was sent; review it with 'rapt approve "+thread+"'.\n")
	noThreads := func() {
		t.Helper()
		if files := hubFiles(t, tm); strings.Contains(files, "threads/") {
			t.Fatalf("the hub has messages:\n%s", files)
		}
	}
	noThreads()

	// The gate: no terminal, no --yes, the front matter is rapt's, and
	// anything but the thread id stops it.
	tm.run("ada", "", exitError, "", "approve shows the draft and reads your confirmation only on the terminal it runs in the foreground of, and this process has no controlling terminal: run 'rapt approve "+thread+"' yourself in a terminal, not through an agent or a '!' shell. Nothing was sent", "approve", thread)
	tm.run("ada", "", exitUsage, "", "flag provided but not defined: -yes", "approve", "--yes", thread)
	clobber, addQ3 := file("clobber", "#!/bin/sh\necho hi >\"$1\"\n"), file("add-q3", "#!/bin/sh\necho '**Q3.** Is the refund job retried?' >>\"$1\"\n")
	code, _, stderr := runWith(tm, "ada", "", map[string]string{"EDITOR": clobber}, "approve", "--edit", thread)
	check(t, "approve --edit stderr", stderr, "the front matter, between the --- lines, is rapt's")
	code2, out, stderr := runWith(tm, "ada", thread[:5]+"\n", map[string]string{"EDITOR": addQ3, "PAGER": "cat"}, "approve", "--full", "--edit", thread)
	if code != exitError || code2 != exitError || !strings.Contains(out, "questions: [Q1, Q2, Q3]\n") || !strings.Contains(out, "\n"+flow.Gutter+"**Q3.** Is the refund job retried?\n") {
		t.Fatalf("approve --edit: codes %d, %d; stdout:\n%s", code, code2, out)
	}
	check(t, "approve stderr", stderr, "nothing was sent and the draft is kept")
	noThreads()

	// Typing the thread id sends exactly the bytes shown.
	out = tm.run("ada", thread+"\n", exitOK, "Sent threads/", "", "approve", thread)
	t.Logf("ada: rapt approve %s (typed %s)\n%s", thread, thread, out)
	shown := sent(t, tm, out)
	tm.run("ada", thread+"\n", exitError, "", "you have 0 drafts in thread "+thread, "approve", thread)
	entries, err := audit.New(filepath.Join(tm.homes["ada"], "data", "audit.jsonl")).Read()
	sum := sha256.Sum256([]byte(shown))
	if events(entries) != "draft.created draft.edited message.approved message.pushed draft.deleted" || err != nil || entries[2].ContentSHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("ada's audit log: %s, %v; %+v", events(entries), err, entries)
	}

	// Bora sees the request, answers it and sends the answer the same way.
	out = tm.run("bora", "", exitOK, "Requests to your projects (1):\n  "+thread+"  request from ada to core-api (owners bora), ", "", "inbox")
	t.Logf("bora: rapt inbox\n%s", out)
	check(t, "bora's inbox", out, `, Q1-Q3  "Refund webhook: checkout-web and core-api"`+"\nAnswers to your requests (0):\n")
	tm.run("bora", "", exitOK, "", "", "inbox")
	tm.run("ada", "", exitError, "", "core-api is not mapped to a repo on this machine", "reply", "--file", ans, thread)
	tm.run("bora", "", exitError, "", "thread T-zzzzzz has no valid request or document that opens it on the hub", "reply", "--file", ans, "T-zzzzzz")
	out = tm.run("bora", "", exitOK, "Drafted the answer in thread "+thread, "", "reply", "--file", ans, thread)
	t.Logf("bora: rapt reply --file ans.md %s\n%s", thread, out)
	out = tm.run("bora", thread+"\n", exitOK, "/002-answer.v1.md (hub commit", "", "approve", thread)
	t.Logf("bora: rapt approve %s (typed %s)\n%s", thread, thread, out)
	sent(t, tm, out)
	tm.run("bora", "", exitOK, "Requests to your projects (0):\n", "", "inbox")
	entries, _ = audit.New(filepath.Join(tm.homes["bora"], "data", "audit.jsonl")).Read()
	if got := events(entries); got != "request.received draft.created message.approved message.pushed draft.deleted" {
		t.Errorf("bora's audit log: %s", got)
	}

	head := strings.TrimSpace(gitIn(t, core, "rev-parse", "HEAD"))
	out = tm.run("ada", "", exitOK, "Answers to your requests (1):\n  "+thread+"  answer from bora to core-api (owners bora), ", "", "inbox")
	t.Logf("ada: rapt inbox\n%s", out)
	check(t, "ada's inbox", out, ", at core-api@"+head[:12]+", 1 answered, 1 not_found  \"Answer: refund webhook\"\n")
	for _, name := range []string{"ada", "bora"} {
		out = tm.run(name, "", exitOK, "== threads/", "", "show", thread)
		for _, want := range []string{"\nvalid, signed by ada: request from ada to core-api", "\nvalid, signed by bora: answer from bora to core-api", "\n" + flow.Gutter + "**A1.** [answered] In advance()"} {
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
		out = tm.run(name, "", exitOK, "Invalid, never acted on (4):\n", "", "inbox")
		for p, why := range invalid {
			check(t, name+"'s inbox", out, "  "+p+": "+why+"\n")
		}
	}
	t.Logf("bora: rapt inbox, after the forgeries\n%s", out)
	check(t, "bora's inbox", out, "Requests to your projects (1):\n  "+byAda.Thread+"  request from ada")
	tm.run("ada", "", exitOK, "Answers to your requests (1):\n  "+thread, "", "inbox")
	tm.run("ada", "", exitOK, "INVALID, never acted on: carol is not an owner of core-api", "", "show", byAda.Thread)
}

// sent checks that approve showed the bytes it sent: a short view of the
// file now on the hub's main, every line of it at column 0 rapt's own (its
// question, its note on the flagged lines, a flag, its last line), the
// rest indented or after a gutter; then that file's line count, size and
// SHA-256. A short view that would leave out lines of it shows instead
// why, the header and every line of it after the gutter, then its size
// and SHA-256. It returns the file.
func sent(t *testing.T, tm *team, out string) string {
	t.Helper()
	m := sentRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("approve stdout:\n%s", out)
	}
	blob := gitIn(t, tm.remote, "cat-file", "blob", "main:"+m[1])
	if full := regexp.MustCompile(`(?m)^The short view leaves out [0-9]+ lines?, so here is the full text\.\nrapt will sign and push exactly these bytes as ` +
		regexp.QuoteMeta(m[1]) + `; each line follows .*\n`).FindStringIndex(out); full != nil {
		if !strings.HasPrefix(out[full[1]:], exact([]byte(blob))+fmt.Sprintf("%d bytes, sha256 %x\n", len(blob), sha256.Sum256([]byte(blob)))) {
			t.Errorf("the hub has %s as %q; approve showed:\n%s", m[1], blob, out)
		}
		return blob
	}
	end := fmt.Sprintf("--full shows all %d lines, exactly.\n%d bytes, sha256 %x\n", strings.Count(blob, "\n"), len(blob), sha256.Sum256([]byte(blob)))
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
