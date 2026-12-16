package flow

import (
	"errors"
	"fmt"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// Document drafts my document, body, markdown that starts with its "# "
// title: with thread "", one that opens a new thread to slug's owners;
// else one in thread, a thread of documents on the hub, replying to its
// latest valid document. A document draft of mine in thread, not sent yet,
// is replaced instead, at its seq, its reply brought up to that latest
// document: an agent revises its document before the person sends it.
// ref is my repo, if it is a project. In thread it holds the thread's
// approve lock (Lock), so it never changes a draft the person is sending
// or editing; a new thread's id is new, so nothing else works on it. It
// sends nothing.
func (f *Flow) Document(slug, thread, body string, ref message.Ref, now time.Time) (message.Message, error) {
	if thread == "" {
		return f.save(message.Message{ID: message.NewID(now), Thread: message.NewThreadID(), Kind: message.KindDocument,
			Seq: 1, Version: 1, From: f.Me.Handle, To: message.To{Project: slug}, Created: now, Ref: ref, Body: body})
	}
	if !message.ValidThreadID(thread) {
		return message.Message{}, fmt.Errorf("%.20q is not a thread id", thread)
	}
	unlock, err := f.lock(thread)
	if errors.Is(err, errBusy) {
		err = fmt.Errorf("the draft in thread %s is being sent or edited right now; try again in a moment", thread)
	}
	if err != nil {
		return message.Message{}, err
	}
	defer unlock()
	ds, err := f.Drafts.List()
	if err != nil {
		return message.Message{}, err
	}
	for _, d := range ds {
		if d.Thread == thread && d.Kind == message.KindDocument {
			return f.replace(d, body, ref, now)
		}
	}
	m, valid, err := f.next(thread, message.KindDocument, body, now)
	if err != nil {
		return m, err
	}
	if m.InReplyTo = latestDocument(valid); m.InReplyTo == "" {
		return m, fmt.Errorf("thread %s is a thread of questions and answers, not of documents", thread)
	}
	m.Ref = ref
	return f.save(m)
}

// replace makes d, my document draft, hold body, ref and now, as Document
// says, checked as save checks a draft.
func (f *Flow) replace(d message.Message, body string, ref message.Ref, now time.Time) (message.Message, error) {
	m, err := f.Renumber(d) // someone else may have written its seq meanwhile
	if err != nil {
		return d, err
	}
	m.Body, m.Ref, m.Created = body, ref, now
	if !m.Opens() {
		dir, msgs, err := f.Thread(m.Thread)
		if err == nil && dir == "" {
			err = fmt.Errorf("thread %s has no valid document that opens it on the hub", m.Thread)
		}
		if err != nil {
			return d, err
		}
		if latest := latestDocument(checked(msgs)); latest != "" {
			m.InReplyTo = latest
		}
	}
	owners, err := f.owners(m.To.Project)
	if err != nil {
		return d, err
	}
	m.To.Owners = owners
	if _, err := f.Prepare(m); err != nil && !errors.Is(err, ErrPending) {
		return d, err
	}
	return m, f.Drafts.Save(m)
}

// latestDocument is the id of the latest document of valid, a thread's
// valid messages in seq order, if the thread is one of documents; else "".
func latestDocument(valid []message.Message) (id string) {
	if len(valid) == 0 || valid[0].Kind != message.KindDocument {
		return ""
	}
	for _, x := range valid {
		if x.Kind == message.KindDocument {
			id = x.ID
		}
	}
	return id
}
