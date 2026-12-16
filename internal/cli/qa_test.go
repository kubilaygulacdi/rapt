package cli

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// Question threads are no longer drafted here: an older rapt drafted them
// with 'rapt ask', 'rapt reply' and 'rapt followup'. These helpers make
// what it left, as it made it, so the tests of what still works on them
// (reading them, delivering their answers, approving or deleting a draft
// answer left on disk, refusing a draft request) keep their threads: a
// request or follow-up signed and pushed to the hub by hand, a draft
// answer or request saved on disk.

var (
	qMark = regexp.MustCompile(`(?m)^\*\*Q([0-9]+)\.\*\*`)
	aMark = regexp.MustCompile(`(?m)^\*\*A([0-9]+)\.\*\* \[(answered|not_found|by_human|needs_human)\]`)
)

// envOf is name's environment, as runIn's, with no terminal.
func (tm *team) envOf(name string) Env {
	home, wd := tm.homes[name], tm.wd[name]
	return Env{
		Getwd: func() (string, error) {
			if wd == "" {
				return "", errors.New("no working directory in this test")
			}
			return wd, nil
		},
		Stdout: io.Discard, Stderr: io.Discard,
		Getenv: func(k string) string { return map[string]string{"RAPT_HOME": home}[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		},
	}
}

// flowOf is name's flow, synced, as the commands open it.
func (tm *team) flowOf(name string) *flow.Flow {
	tm.t.Helper()
	f, err := openFlow(context.Background(), tm.envOf(name))
	if err != nil {
		tm.t.Fatal(err)
	}
	return f
}

// legacy is m, name's message in an older rapt's question thread, as that
// rapt's drafting commands made it: numbered from its **Q<n>.** or
// **A<n>.** lines, to its project's owners, with its ref the HEAD commit
// of the repo name works in, if it is a mapped project, at its thread's
// next free seq. It is saved as name's draft; a draft other than an answer
// a person must still finish that Prepare refuses fails the test, but for
// a request or a follow-up, which Prepare now always refuses.
func (tm *team) legacy(name string, m message.Message) message.Message {
	tm.t.Helper()
	f := tm.flowOf(name)
	m.ID, m.Version, m.From, m.Created = message.NewID(time.Now()), 1, f.Me.Handle, time.Now().UTC().Truncate(time.Second)
	re := qMark
	if m.Kind == message.KindAnswer {
		re = aMark
	}
	for _, sm := range re.FindAllStringSubmatch(m.Body, -1) {
		n, _ := strconv.Atoi(sm[1])
		if m.Kind != message.KindAnswer {
			m.Questions = append(m.Questions, n)
			continue
		}
		if m.Answers == nil {
			m.Answers = map[int]message.AnswerStatus{}
		}
		m.Answers[n] = cmp.Or(message.AnswerStatus(strings.TrimPrefix(sm[2], "needs_human")), message.NotFound)
	}
	p, err := f.Reg.Project(m.To.Project)
	if err == nil && p.Current == nil {
		err = errors.New("no card in use")
	}
	if err != nil {
		tm.t.Fatalf("project %s: %v", m.To.Project, err)
	}
	m.To.Owners = p.Current.Card.Owners
	if m.Ref, err = repoRef(context.Background(), tm.envOf(name)); err != nil {
		tm.t.Fatal(err)
	}
	mine := false
	if !m.Opens() {
		_, msgs, err := f.Thread(m.Thread)
		if err != nil {
			tm.t.Fatal(err)
		}
		m.Seq = len(msgs) + 1
		ds, err := f.Drafts.List()
		if err != nil {
			tm.t.Fatal(err)
		}
		for slices.ContainsFunc(ds, func(d message.Message) bool { return d.Thread == m.Thread && d.Seq == m.Seq }) {
			m.Seq, mine = m.Seq+1, true
		}
	}
	if err := f.Drafts.Save(m); err != nil {
		tm.t.Fatal(err)
	}
	if !mine { // at the thread's next seq on the hub; else past my draft
		if m, err = f.Renumber(m); err != nil {
			tm.t.Fatal(err)
		}
	}
	if _, err = f.Prepare(m); errors.Is(err, flow.ErrPending) || flow.OlderDraft(m) != nil {
		err = nil
	}
	if err != nil && !strings.Contains(err.Error(), "its seq") {
		tm.t.Fatalf("%s's %s draft in %s: %v", name, m.Kind, m.Thread, err)
	}
	return m
}

// pushed is legacy's m, signed by name and pushed to the hub by hand, as
// an older rapt's approve sent it, its draft gone; it returns its path.
func (tm *team) pushed(name string, m message.Message) (string, message.Message) {
	tm.t.Helper()
	m = tm.legacy(name, m)
	if err := tm.flowOf(name).Drafts.Delete(m.Thread, m.Seq, m.Version); err != nil {
		tm.t.Fatal(err)
	}
	year := m.Created.Year()
	if !m.Opens() {
		dir, _, err := tm.flowOf(name).Thread(m.Thread)
		if err != nil {
			tm.t.Fatal(err)
		}
		if year, err = strconv.Atoi(strings.Split(dir, "/")[1]); err != nil {
			tm.t.Fatalf("thread folder %q: %v", dir, err)
		}
	}
	b, err := message.Render(m)
	p := message.LocationOf(year, m).Path()
	sig, serr := tm.ids[name].Sign(identity.Target{Hub: hubOf(tm.t, tm, name).ID(), Path: p, Purpose: identity.Author}, b)
	if err != nil || serr != nil {
		tm.t.Fatal(err, serr)
	}
	tm.push(map[string][]byte{p: b, p + ".sig": sig}, nil)
	return p, m
}

// draftAsk saves name's request to slug, with body, as 'rapt ask' did, and
// returns its thread: a draft that never goes out now.
func (tm *team) draftAsk(name, slug, body string) string {
	tm.t.Helper()
	return tm.legacy(name, message.Message{Thread: message.NewThreadID(), Kind: message.KindRequest, Seq: 1, To: message.To{Project: slug}, Body: body}).Thread
}

// askedBy has name's request to slug, with body, on the hub, as an older
// rapt sent it; it returns its thread, path and message.
func (tm *team) askedBy(name, slug, body string) (thread, path string, m message.Message) {
	tm.t.Helper()
	path, m = tm.pushed(name, message.Message{Thread: message.NewThreadID(), Kind: message.KindRequest, Seq: 1, To: message.To{Project: slug}, Body: body})
	return m.Thread, path, m
}

// ask is askedBy's thread.
func (tm *team) ask(name, slug, body string) string {
	tm.t.Helper()
	thread, _, _ := tm.askedBy(name, slug, body)
	return thread
}

// replyTo is the latest request or follow-up of thread, as name reads it,
// that no answer replies to.
func (tm *team) replyTo(name, thread string) message.Message {
	tm.t.Helper()
	_, msgs, err := tm.flowOf(name).Thread(thread)
	if err != nil {
		tm.t.Fatal(err)
	}
	var q message.Message
	for _, x := range msgs {
		answered := slices.ContainsFunc(msgs, func(a flow.Msg) bool {
			return a.Err == nil && a.Msg.Kind == message.KindAnswer && a.Msg.InReplyTo == x.Msg.ID
		})
		if x.Err == nil && (x.Msg.Kind == message.KindRequest || x.Msg.Kind == message.KindFollowup) && !answered {
			q = x.Msg
		}
	}
	if q.ID == "" {
		tm.t.Fatalf("thread %s has nothing to answer", thread)
	}
	return q
}

// draftReply saves name's answer, with body, to the latest request or
// follow-up of thread that no answer replies to, as 'rapt reply' did: a
// draft answer left on disk, which approve still sends.
func (tm *team) draftReply(name, thread, body string) message.Message {
	tm.t.Helper()
	q := tm.replyTo(name, thread)
	return tm.legacy(name, message.Message{Thread: thread, Kind: message.KindAnswer, To: q.To, InReplyTo: q.ID, Body: body})
}

// followedUp has name's follow-up, with body, to the latest answer of
// thread on the hub, as an older rapt sent it; it returns its path and
// message.
func (tm *team) followedUp(name, thread, body string) (string, message.Message) {
	tm.t.Helper()
	_, msgs, err := tm.flowOf(name).Thread(thread)
	if err != nil {
		tm.t.Fatal(err)
	}
	var a message.Message
	for _, x := range msgs {
		if x.Err == nil && x.Msg.Kind == message.KindAnswer {
			a = x.Msg
		}
	}
	if a.ID == "" {
		tm.t.Fatalf("thread %s has no answer to follow up on", thread)
	}
	return tm.pushed(name, message.Message{Thread: thread, Kind: message.KindFollowup, To: a.To, InReplyTo: a.ID, Body: body})
}

// draftDocument saves name's document to slug, with body, as
// rapt_draft_document does, and returns its thread.
func (tm *team) draftDocument(name, slug, body string) string {
	tm.t.Helper()
	m, err := tm.flowOf(name).Document(slug, "", body, message.Ref{}, now())
	if err != nil {
		tm.t.Fatal(err)
	}
	return m.Thread
}

// atSeq fails the test unless m is at seq.
func (tm *team) atSeq(m message.Message, seq int) {
	tm.t.Helper()
	if m.Seq != seq {
		tm.t.Fatalf("%s's %s in %s is at seq %d, want %d", m.From, m.Kind, m.Thread, m.Seq, seq)
	}
}

// reply has name send an answer in thread with body: a draft answer an
// older rapt left, approved now.
func (tm *team) reply(name, thread, body string) {
	tm.t.Helper()
	tm.draftReply(name, thread, body)
	tm.run(name, thread+"\n", exitOK, "Sent threads/", "", "approve", thread)
}
