package delivery

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// ErrNoDocuments is Documents' error for a thread that is not a thread of
// documents on the hub.
var ErrNoDocuments = errors.New("is not a thread of documents on the hub")

// Documents reads thread with f and returns its valid documents, in seq
// order, if it is a thread of documents I opened or whose project I own on
// its current card.
func Documents(f *flow.Flow, thread string) ([]flow.Msg, error) {
	docs, _, err := documents(f, thread)
	return docs, err
}

// documents is Documents, and whether a valid close ended the thread.
func documents(f *flow.Flow, thread string) (docs []flow.Msg, closed bool, err error) {
	dir, msgs, err := f.Thread(thread)
	if err != nil {
		return nil, false, err
	}
	valid := slices.DeleteFunc(msgs, func(m flow.Msg) bool { return m.Err != nil })
	if dir == "" || len(valid) == 0 || valid[0].Msg.Kind != message.KindDocument {
		return nil, false, fmt.Errorf("thread %s %w", thread, ErrNoDocuments)
	}
	open := valid[0].Msg
	var owners []string
	if p, err := f.Reg.Project(open.To.Project); err == nil && p.Current != nil {
		owners = p.Current.Card.Owners
	}
	if open.From != f.Me.Handle && !slices.Contains(owners, f.Me.Handle) {
		return nil, false, fmt.Errorf("thread %s is not a thread of documents you (%s) opened or whose project you own", thread, f.Me.Handle)
	}
	closed = slices.ContainsFunc(valid, func(m flow.Msg) bool { return m.Msg.Kind == message.KindClose })
	return slices.DeleteFunc(valid, func(m flow.Msg) bool { return m.Msg.Kind != message.KindDocument }), closed, nil
}

// Given reports whether recs, a thread's records (Of), hold d, a document
// of it, as it is: given to my agent, or delivered to it, byte for byte.
func Given(recs []Record, d flow.Msg) bool {
	return slices.ContainsFunc(recs, func(r Record) bool { return r.Path == d.Path && r.SHA256 == d.Sum })
}

// Give records that the person gave the document at seq of thread, one
// someone else wrote, to their own agent: rapt's inbox calls it, on the
// person's choice there, never a tool an agent can call. open syncs the
// hub; the document must be a valid one of a thread of documents I opened
// or whose project I own (Documents), not closed, and its file on the hub
// the one the person saw, whose SHA-256 is sum. It audits
// document.given_to_agent, then records it as a delivery: rapt_read then
// shows it to my agent, while it stays so. Giving it again records it
// again. The record is kept as the deliveries are (docs/design.md §5).
func Give(open func() (*flow.Flow, error), thread string, seq int, sum string, now time.Time) (flow.Msg, error) {
	f, err := open()
	var docs []flow.Msg
	closed := false
	if err == nil {
		docs, closed, err = documents(f, thread)
	}
	if err == nil && closed {
		err = fmt.Errorf("thread %s is closed", thread)
	}
	if err != nil {
		return flow.Msg{}, fmt.Errorf("nothing was given to your agent: %w", err)
	}
	i := slices.IndexFunc(docs, func(m flow.Msg) bool { return m.Msg.Seq == seq && m.Msg.From != f.Me.Handle })
	if i < 0 {
		return flow.Msg{}, fmt.Errorf("nothing was given to your agent: thread %s has no valid document at seq %d that someone else wrote", thread, seq)
	}
	d := docs[i]
	if d.Sum != sum {
		return flow.Msg{}, errors.New("nothing was given to your agent: it changed on the hub since you saw it: open it again")
	}
	lock, err := os.OpenFile(filepath.Join(f.Data, "delivered.lock"), os.O_RDWR|os.O_CREATE|safefs.NoFollow, 0o600)
	if err == nil {
		defer lock.Close()
		err = safefs.Lock(lock, safefs.LockEx)
	}
	if err != nil {
		return flow.Msg{}, fmt.Errorf("nothing was given to your agent: %w", err)
	}
	e := audit.Entry{Event: audit.DocumentGivenToAgent, Thread: thread, MsgID: d.Msg.ID, Path: d.Path, ContentSHA256: d.Sum, Detail: fmt.Sprintf("seq %d, from %s", seq, d.Msg.From)}
	if _, err := f.Log.Append(e); err != nil {
		return flow.Msg{}, err
	}
	return d, Mark(Dir(f.Data), Record{Thread: thread, Seq: seq, Path: d.Path, SHA256: d.Sum, Delivered: now})
}
