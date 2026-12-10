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
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// Question threads are no longer drafted here: an older rapt drafted them
// with 'rapt ask', 'rapt reply' and 'rapt followup'. These helpers make the
// drafts it left on disk, as it made them, so the tests of what still
// works on them (approve, delete, deliver, the inbox, reading old threads)
// keep their threads.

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

// legacy saves m, name's message in an older rapt's question thread, as
// that rapt's drafting commands did: numbered from its **Q<n>.** or
// **A<n>.** lines, to its project's owners, at its thread's next seq. A
// draft that Prepare refuses fails the test, unless it is an answer a
// person must still finish.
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
		var err error
		if m, err = f.Renumber(m); err != nil {
			tm.t.Fatal(err)
		}
	}
	if _, err = f.Prepare(m); errors.Is(err, flow.ErrPending) {
		err = nil
	}
	if err != nil && !strings.Contains(err.Error(), "its seq") {
		tm.t.Fatalf("%s's %s draft in %s: %v", name, m.Kind, m.Thread, err)
	}
	return m
}

// draftAsk saves name's request to slug, with body, as 'rapt ask' did, and
// returns its thread: run in a project's repo, with its HEAD commit.
func (tm *team) draftAsk(name, slug, body string) string {
	tm.t.Helper()
	ref, err := repoRef(context.Background(), tm.envOf(name), "")
	if err != nil {
		tm.t.Fatal(err)
	}
	return tm.legacy(name, message.Message{Thread: message.NewThreadID(), Kind: message.KindRequest, Seq: 1, To: message.To{Project: slug}, Ref: ref, Body: body}).Thread
}

// draftReply saves name's answer, with body, to the latest request or
// follow-up of thread that no answer replies to, as 'rapt reply' did: at
// the HEAD commit of the project's repo as mapped here.
func (tm *team) draftReply(name, thread, body string) message.Message {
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
	ref, err := repoRef(context.Background(), tm.envOf(name), q.To.Project)
	if err != nil {
		tm.t.Fatal(err)
	}
	return tm.legacy(name, message.Message{Thread: thread, Kind: message.KindAnswer, To: q.To, InReplyTo: q.ID, Ref: ref, Body: body})
}

// draftFollowup saves name's follow-up, with body, to the latest answer of
// thread, as 'rapt followup' did.
func (tm *team) draftFollowup(name, thread, body string) message.Message {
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
	ref, err := repoRef(context.Background(), tm.envOf(name), "")
	if err != nil {
		tm.t.Fatal(err)
	}
	return tm.legacy(name, message.Message{Thread: thread, Kind: message.KindFollowup, To: a.To, InReplyTo: a.ID, Ref: ref, Body: body})
}

// atSeq fails the test unless m is at seq.
func (tm *team) atSeq(m message.Message, seq int) {
	tm.t.Helper()
	if m.Seq != seq {
		tm.t.Fatalf("%s's %s draft in %s is at seq %d, want %d", m.From, m.Kind, m.Thread, m.Seq, seq)
	}
}

// ask has name send a request to slug with body, as an older rapt did,
// and returns its thread.
func (tm *team) ask(name, slug, body string) string {
	tm.t.Helper()
	thread := tm.draftAsk(name, slug, body)
	tm.run(name, thread+"\n", exitOK, "Sent threads/", "", "approve", thread)
	return thread
}

// reply has name send an answer in thread with body, as an older rapt did.
func (tm *team) reply(name, thread, body string) {
	tm.t.Helper()
	tm.draftReply(name, thread, body)
	tm.run(name, thread+"\n", exitOK, "Sent threads/", "", "approve", thread)
}

// followup has name send a follow-up in thread with body, as an older
// rapt did.
func (tm *team) followup(name, thread, body string) {
	tm.t.Helper()
	tm.draftFollowup(name, thread, body)
	tm.run(name, thread+"\n", exitOK, "Sent threads/", "", "approve", thread)
}
