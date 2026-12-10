package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/drafts"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

const docBody = `# Refund webhook: what checkout-web needs

## What changes

checkout-web stops polling refunds and takes a webhook instead.

## What we ask of core-api

- Call POST /hooks/refund on every state change.
- Sign the body with HMAC-SHA256 in X-Signature.

## Open questions

- Which states do you send?
`

// TestDocuments: Ada's agent drafts a document to core-api; it stays on
// her machine, a second call with its thread replaces it, and only her
// approve in rapt's menu sends it. It lands in Bora's INBOX, bold, with a
// bell; Bora's agent replies in the thread, and Ada's row says so. Who may
// write, and where, is checked on both sides, and a kind a newer rapt
// wrote is listed invalid with what to do.
func TestDocuments(t *testing.T) {
	r := newReview(t)
	tm := r.tm
	ada, bora, carol := mcpSession(t, tm, "ada"), mcpSession(t, tm, "bora"), mcpSession(t, tm, "carol")
	tools, err := ada.ListTools(context.Background(), nil)
	if err != nil || !slices.ContainsFunc(tools.Tools, func(x *sdk.Tool) bool { return x.Name == "rapt_draft_document" }) {
		t.Fatalf("no rapt_draft_document among the tools (%v)", err)
	}
	for _, x := range tools.Tools {
		if x.Name == "rapt_draft_document" {
			t.Logf("rapt_draft_document: %s", x.Description)
			for _, w := range []string{"self-contained, for the other team and their agent", "the exact fields, endpoints and contracts", "what you ask of them, and the open questions",
				"nothing is sent until your human approves it in rapt", "call this again with its thread: the new text replaces it"} {
				check(t, "rapt_draft_document's description", x.Description, w)
			}
		}
	}

	// Bad arguments: a clear error, and no draft.
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"body": docBody}, "no draft was made: give project, to open a new thread, or thread, to reply in one, not both"},
		{map[string]any{"project": "core-api", "thread": "T-aaaaaa", "body": docBody}, "not both"},
		{map[string]any{"project": "../core-api", "body": docBody}, `project "../core-api" is not a project slug`},
		{map[string]any{"project": "nope-api", "body": docBody}, "there is no project nope-api on the hub"},
		{map[string]any{"project": "core-api", "body": "Refunds, no title.\n"}, "body must start with its title, a '# ' line"},
		{map[string]any{"project": "core-api", "body": "# Refunds\n\nPolls‮ core-api.\n"}, "body line 3 holds U+202E"},
		{map[string]any{"thread": "T-zzzzzz", "body": docBody}, "thread T-zzzzzz has no valid request or document that opens it on the hub"},
	} {
		callTool(t, ada, "rapt_draft_document", c.args, true, c.want)
	}
	noDrafts := func(name string) {
		t.Helper()
		if ds, err := drafts.New(filepath.Join(tm.homes[name], "data", "drafts"), nil).List(); len(ds) > 0 || err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s has drafts %v (%v)", name, ds, err)
		}
	}
	noDrafts("ada")

	// A draft: on Ada's machine only. Blank lines before the title, CRLF
	// and spaces that end a line are left out. The same thread again
	// replaces it.
	out := callTool(t, ada, "rapt_draft_document", map[string]any{"project": "core-api", "body": "\n\n" + strings.ReplaceAll(strings.Replace(docBody, "instead.", "instead.  ", 1), "\n", "\r\n")}, false, "")
	thread := threadRe.FindString(out)
	t.Logf("ada: rapt_draft_document\n%s", out)
	if want := "draft " + thread + ` saved: your document "Refund webhook: what checkout-web needs", to core-api, at seq 1; nothing was sent. Ask your human to approve it in rapt, or to run 'rapt approve ` + thread + "' in their own terminal. To revise it before it is sent, call rapt_draft_document again with thread " + thread + "."; out != want {
		t.Fatalf("rapt_draft_document = %q\nwant %q", out, want)
	}
	revised := strings.Replace(docBody, "Which states do you send?", "Which states do you send, and how often?", 1)
	callTool(t, ada, "rapt_draft_document", map[string]any{"thread": thread, "body": revised}, false, "draft "+thread+" saved")
	ds, err := drafts.New(filepath.Join(tm.homes["ada"], "data", "drafts"), nil).List()
	if err != nil || len(ds) != 1 || ds[0].Kind != message.KindDocument || ds[0].Seq != 1 || ds[0].Thread != thread || ds[0].Body != revised {
		t.Fatalf("ada's drafts: %+v, %v; want her revised document alone", ds, err)
	}
	if files := hubFiles(t, tm); strings.Contains(files, "threads/") {
		t.Fatalf("the hub has messages before the approve:\n%s", files)
	}
	callTool(t, carol, "rapt_draft_document", map[string]any{"project": "core-api", "body": docBody}, false, "saved") // carol may ask core-api
	callTool(t, carol, "rapt_draft_document", map[string]any{"thread": thread, "body": docBody}, true, "has no valid request or document that opens it on the hub")

	// Bora's inbox is open before anything arrives.
	b := newTUI(t, tm, "bora")
	b.want("INBOX (0)")

	// Ada's inbox: the draft in OUTBOX; Enter reads it, the menu approves
	// it, its exact bytes shown whole, as the short view shows the title
	// only.
	u := newTUI(t, tm, "ada")
	u.want("OUTBOX (1)", " ! core-api · Refund webhook: what checko… · Bora  not sent yet")
	u.pick(thread, "not sent yet")
	u.keys("enter")
	u.want("Your document, not sent yet", "Which states do you send, and how often?")
	u.keys("esc")
	u.menu(1)
	ask := "Send this to Bora (core-api)? y / n  [ Yes ] [ No ]"
	u.want("rapt will sign and push exactly these bytes as threads/", "│ kind: document\n", "│ - Which states do you send, and how often?\n", "0 of 0 scanner flags acknowledged", ask)
	callTool(t, ada, "rapt_draft_document", map[string]any{"thread": thread, "body": docBody}, true,
		"no draft was made: the draft in thread "+thread+" is being sent or edited right now; try again in a moment")
	u.keys("y")
	if !regexp.MustCompile(`Sent threads/\d{4}/` + thread + `/001-document\.v1\.md \(hub commit`).MatchString(u.view()) {
		t.Fatalf("not sent:\n%s", u.view())
	}
	u.want("· Bora  waiting for Bora")
	u.pick(thread, "waiting for Bora")
	u.keys("enter")
	u.want("Sent · waiting for Bora's reply", "Ada · document · ")
	es, _ := audit.New(filepath.Join(tm.homes["ada"], "data", "audit.jsonl")).Read()
	if got := events(es); !strings.HasSuffix(got, "draft.created draft.edited message.approved message.pushed draft.deleted") {
		t.Errorf("ada's audit log: %s", got)
	}

	// Bora's inbox: a bold row that needs him, with a bell and a notice.
	b.now = b.now.Add(time.Minute)
	b.poll()
	b.want("INBOX (1)", " ! core-api · Refund webhook: what checkout-web nee… · Ada  new")
	for l := range strings.Lines(b.m.View().Content) {
		if strings.Contains(l, "Refund webhook") && !strings.Contains(l, "\x1b[1") {
			t.Errorf("the row is not bold: %q", l)
		}
	}
	if len(b.alerts) != 1 || b.alerts[0] != "core-api: New document from Ada" || !slices.Contains(b.notices, "New document from Ada: Refund webhook: what checkout-web needs") {
		t.Errorf("alerts %q, notices %q", b.alerts, b.notices)
	}
	es, _ = audit.New(filepath.Join(tm.homes["bora"], "data", "audit.jsonl")).Read()
	if got := events(es); got != "document.received" {
		t.Errorf("bora's audit log: %s", got)
	}
	out = tm.run("bora", "", exitOK, thread+"  open             ada wrote to core-api  documents: 1, the latest from ada\n", "", "status")
	t.Logf("bora: rapt status\n%s", out)
	callTool(t, bora, "rapt_status", nil, false, thread+"  open  documents with core-api, opened by ada\n  seq 1: a document from ada\n")

	// Bora's agent replies in the thread; Carol may not, and no one may
	// reply with a document in a thread of questions.
	reply := "# Re: refund webhook\n\nWe send pending, paid and failed, once per change.\n"
	out = callTool(t, bora, "rapt_draft_document", map[string]any{"thread": thread, "body": reply}, false, "")
	if want := "draft " + thread + ` saved: your document "Re: refund webhook", in reply, in thread ` + thread + ", at seq 2; nothing was sent."; !strings.HasPrefix(out, want) {
		t.Fatalf("bora's reply = %q, want %q…", out, want)
	}
	callTool(t, carol, "rapt_draft_document", map[string]any{"thread": thread, "body": reply}, true, "carol is neither the thread's requester nor an owner of core-api")
	qa, _, _ := r.send(reqBody)
	callTool(t, ada, "rapt_draft_document", map[string]any{"thread": qa, "body": reply}, true, "thread "+qa+" is a thread of questions and answers, not of documents")
	tm.run("bora", thread+"\n", exitOK, "/002-document.v1.md (hub commit", "", "approve", thread)
	d, err := message.Parse([]byte(gitIn(t, tm.remote, "cat-file", "blob", "main:"+regexp.MustCompile(`threads/\d{4}/`+thread).FindString(hubFiles(t, tm))+"/002-document.v1.md")))
	if err != nil || d.InReplyTo == "" || d.From != "bora" || d.To.Project != "core-api" || !slices.Equal(d.To.Owners, []string{"bora"}) {
		t.Errorf("bora's reply on the hub: %+v, %v", d, err)
	}
	u.now = u.now.Add(time.Minute)
	u.poll()
	u.want("Bora replied · "+thread, " ! core-api · Refund webhook: what ch… · Bora  replied")
	if !strings.Contains(strings.Join(u.notices, "\n"), "Bora replied: Refund webhook: what checkout-web needs") || u.notices[0] != "Your document to Bora was sent" {
		t.Errorf("ada's notices: %q", u.notices)
	}
	callTool(t, ada, "rapt_status", map[string]any{"thread": thread}, false, "  seq 1: your document\n  seq 2: a document from bora\n")
	callTool(t, carol, "rapt_status", map[string]any{"thread": thread}, true, "is not a thread you opened or whose project you own")

	// A kind a newer rapt wrote: invalid, never acted on, and it says why.
	now := time.Now().UTC().Truncate(time.Second)
	newer := message.Message{ID: message.NewID(now), Thread: thread, Kind: message.KindNote, Seq: 3, Version: 1, From: "bora", To: d.To, Created: now, Body: "A sketch.\n"}
	raw, err := message.Render(newer)
	if err != nil {
		t.Fatal(err)
	}
	p := regexp.MustCompile(`threads/\d{4}/`+thread).FindString(hubFiles(t, tm)) + "/003-sketch.v1.md"
	raw = []byte(strings.Replace(string(raw), "kind: note", "kind: sketch", 1))
	sig, err := tm.ids["bora"].Sign(identity.Target{Hub: hubOf(t, tm, "bora").ID(), Path: p, Purpose: identity.Author}, raw)
	if err != nil {
		t.Fatal(err)
	}
	tm.push(map[string][]byte{p: raw, p + ".sig": sig}, nil)
	tm.run("ada", "", exitOK, "  "+p+`: its kind "sketch" is unknown: sent by a newer rapt: run 'rapt update'`+"\n", "", "inbox")
	callTool(t, ada, "rapt_draft_document", map[string]any{"thread": thread, "body": "# Thanks\n\nNoted.\n"}, false, "at seq 4;")
}

// TestMixedVersions: a file whose kind can't be at its place in the thread
// never takes that place from one that can: a document pushed into a
// thread of questions, at the seq an older rapt, which can't see it, then
// answers at; an answer, a kind this rapt does not know, or a document
// that replies to no earlier document, in a thread of documents.
func TestMixedVersions(t *testing.T) {
	r := newReview(t)
	tm := r.tm
	hubID := hubOf(t, tm, "ada").ID()
	put := func(by string, m message.Message, kind string) message.Message {
		t.Helper()
		b, err := message.Render(m)
		if err != nil {
			t.Fatal(err)
		}
		if kind != "" {
			b = []byte(strings.Replace(string(b), "kind: "+string(m.Kind), "kind: "+kind, 1))
			m.Kind = message.Kind(kind)
		}
		p := message.LocationOf(m.Created.Year(), m).Path()
		sig, err := tm.ids[by].Sign(identity.Target{Hub: hubID, Path: p, Purpose: identity.Author}, b)
		if err != nil {
			t.Fatal(err)
		}
		tm.push(map[string][]byte{p: b, p + ".sig": sig}, nil) // one commit each: the hub's history orders them
		return m
	}
	now := time.Now().UTC().Truncate(time.Second)
	msg := func(thread string, kind message.Kind, seq int, from, replyTo, body string) message.Message {
		return message.Message{ID: message.NewID(now), Thread: thread, Kind: kind, Seq: seq, Version: 1, From: from,
			To: message.To{Project: "core-api", Owners: []string{"bora"}}, Created: now, InReplyTo: replyTo, Body: body}
	}

	// A thread of questions: Carol's document at seq 2 first, then Bora's
	// answer there, as an older rapt writes it.
	qa, reqPath, req := r.send(reqBody)
	put("carol", msg(qa, message.KindDocument, 2, "carol", req.ID, "# Junk\n"), "")
	answerBy(t, tm, "bora", gitIn(t, tm.remote, "cat-file", "blob", "main:"+reqPath), 2, message.Ref{Project: "core-api", Commit: "4d5e6f7"}, ansBody)
	out := tm.run("ada", "", exitOK, "", "", "show", "--full", qa)
	check(t, "the thread of questions", out, "/002-answer.v1.md\nvalid, signed by bora: answer from bora to core-api")
	check(t, "the thread of questions", out, "/002-document.v1.md\nINVALID, never acted on: a document does not belong in a thread a request opened\n")
	tm.run("ada", "", exitOK, qa+"  partly_answered", "", "status", qa)

	// A thread of documents: at seq 2 an answer, then Bora's note; at seq
	// 3 a kind a newer rapt writes and a document that replies to nothing,
	// then Ada's close.
	open := msg("T-d0c5aa", message.KindDocument, 1, "ada", "", "# Refund webhook\n")
	put("ada", open, "")
	ans := msg(open.Thread, message.KindAnswer, 2, "bora", open.ID, ansBody)
	ans.Ref, ans.Answers = message.Ref{Project: "core-api", Commit: "4d5e6f7"}, map[int]message.AnswerStatus{1: message.Answered}
	put("bora", ans, "")
	put("bora", msg(open.Thread, message.KindNote, 2, "bora", "", "Out until Monday.\n"), "")
	put("bora", msg(open.Thread, message.KindNote, 3, "bora", "", "A sketch.\n"), "sketch")
	put("bora", msg(open.Thread, message.KindDocument, 3, "bora", message.NewID(now), "# Re\n"), "")
	put("ada", msg(open.Thread, message.KindClose, 3, "ada", "", "Done.\n"), "")
	out = tm.run("ada", "", exitOK, "", "", "show", "--full", open.Thread)
	for _, want := range []string{
		"/002-note.v1.md\nvalid, signed by bora: note",
		"/002-answer.v1.md\nINVALID, never acted on: an answer does not belong in a thread a document opened\n",
		"/003-close.v1.md\nvalid, signed by ada: close",
		"/003-document.v1.md\nINVALID, never acted on: a document after seq 1 must reply to an earlier document of the thread\n",
		"/003-sketch.v1.md\nINVALID, never acted on: its kind \"sketch\" is unknown: sent by a newer rapt: run 'rapt update'\n",
	} {
		check(t, "the thread of documents", out, want)
	}
	tm.run("ada", "", exitOK, open.Thread+"  closed", "", "status", open.Thread)
}
