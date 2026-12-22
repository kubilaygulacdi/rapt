package delivery

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

// ErrNoDocuments is Documents' error for a thread that is not a thread of
// documents on the hub, and ErrNotMine for one that is neither opened by me
// nor to a project I own.
var (
	ErrNoDocuments = errors.New("is not a thread of documents on the hub")
	ErrNotMine     = errors.New("is not a thread of documents you opened or whose project you own")
)

// Documents reads thread with f and returns its valid documents, in seq
// order, if it is a thread of documents I opened or whose project I own on
// its current card.
func Documents(f *flow.Flow, thread string) ([]flow.Msg, error) {
	docs, _, err := documents(f, thread)
	return docs, err
}

// documents is Documents, and whether a valid close ended the thread.
func documents(f *flow.Flow, thread string) (docs []flow.Msg, closed bool, err error) {
	msgs, closed, err := messages(f, thread)
	return slices.DeleteFunc(msgs, func(m flow.Msg) bool { return m.Err != nil || m.Msg.Kind != message.KindDocument }), closed, err
}

// messages is every message of thread, valid or not (flow.Flow.Thread), if
// it is a thread of documents of mine, as Documents says, and whether a
// valid close ended it.
func messages(f *flow.Flow, thread string) (msgs []flow.Msg, closed bool, err error) {
	dir, msgs, err := f.Thread(thread)
	if err != nil {
		return nil, false, err
	}
	valid := slices.DeleteFunc(slices.Clone(msgs), func(m flow.Msg) bool { return m.Err != nil })
	if dir == "" || len(valid) == 0 || valid[0].Msg.Kind != message.KindDocument {
		return nil, false, fmt.Errorf("that thread %w", ErrNoDocuments)
	}
	open := valid[0].Msg
	var owners []string
	if p, err := f.Reg.Project(open.To.Project); err == nil && p.Current != nil {
		owners = p.Current.Card.Owners
	}
	if open.From != f.Me.Handle && !slices.Contains(owners, f.Me.Handle) {
		return nil, false, fmt.Errorf("that thread %w", ErrNotMine)
	}
	return msgs, slices.ContainsFunc(valid, func(m flow.Msg) bool { return m.Msg.Kind == message.KindClose }), nil
}

// Given reports whether recs, a thread's records (Of), hold d, a document
// of it, as it is: given to my agent, or delivered to it, byte for byte.
func Given(recs []Record, d flow.Msg) bool {
	return slices.ContainsFunc(recs, func(r Record) bool { return r.Path == d.Path && r.SHA256 == d.Sum })
}

// Choice is a document the person gives to their agent: its seq, and the
// SHA-256 of its file as they saw it.
type Choice struct {
	Seq int
	Sum string
}

// Give records that the person gave picks, documents of thread someone
// else wrote, to their own agent: rapt's inbox calls it, on the person's
// one choice there, never a tool an agent can call. open syncs the hub;
// each must be a valid document of a thread of documents I opened or whose
// project I own (Documents), not closed, and its file on the hub the one
// the person saw: if one is not, none is given. For each, in the order of
// picks, it audits document.given_to_agent, then records it as a delivery,
// all at now: rapt_read then shows it as given, one it held (held) too,
// while it stays so. Giving one again records it again. The records are
// kept as the deliveries are (docs/design.md §5). It returns those given,
// with an error too when a later one could not be recorded.
func Give(open func() (*flow.Flow, error), thread string, picks []Choice, now time.Time) (given []flow.Msg, err error) {
	defer func() {
		if err != nil && len(given) == 0 {
			err = fmt.Errorf("nothing was given to your agent: %w", err)
		} else if err != nil {
			err = fmt.Errorf("only %d of %d documents were given to your agent: %w", len(given), len(picks), err)
		}
	}()
	f, err := open()
	var docs []flow.Msg
	closed := false
	if err == nil {
		docs, closed, err = documents(f, thread)
	}
	if err == nil && closed {
		err = errors.New("the thread is closed")
	}
	if err != nil {
		return nil, err
	}
	var ds []flow.Msg
	for _, p := range picks {
		i := slices.IndexFunc(docs, func(m flow.Msg) bool { return m.Msg.Seq == p.Seq && m.Msg.From != f.Me.Handle })
		if i < 0 {
			return nil, errors.New("a document you chose is not on the hub as a valid one that someone else wrote: open the thread again")
		}
		if docs[i].Sum != p.Sum {
			what := "it"
			if len(picks) > 1 {
				n, _ := f.Numbers()
				what = cmp.Or(n.Label(n.Of(docs[i].Path)), "one of the documents")
			}
			return nil, fmt.Errorf("%s changed on the hub since you saw it: open it again", what)
		}
		ds = append(ds, docs[i])
	}
	lock, err := os.OpenFile(filepath.Join(f.Data, "delivered.lock"), os.O_RDWR|os.O_CREATE|safefs.NoFollow, 0o600)
	if err == nil {
		defer lock.Close()
		err = safefs.Lock(lock, safefs.LockEx)
	}
	if err != nil {
		return nil, err
	}
	for _, d := range ds {
		e := audit.Entry{Event: audit.DocumentGivenToAgent, Thread: thread, MsgID: d.Msg.ID, Path: d.Path, ContentSHA256: d.Sum, Detail: fmt.Sprintf("seq %d, from %s", d.Msg.Seq, d.Msg.From)}
		if _, err := f.Log.Append(e); err != nil {
			return given, err
		}
		if err := Mark(Dir(f.Data), Record{Thread: thread, Seq: d.Msg.Seq, Path: d.Path, SHA256: d.Sum, Delivered: now}); err != nil {
			return given, err
		}
		given = append(given, d)
	}
	return given, nil
}

// ErrHeld is ArriveDocument's error for a reply its human reads first: the
// scanner flagged something in it, or it holds a character a terminal does
// not show.
var ErrHeld = errors.New("its human reads it first")

// held is why my agent gets raw, the exact bytes of a message someone else
// wrote, only once its human gave or delivered it: the scanner flags
// something in it, or it holds a character a terminal does not show
// (flow.Printable); "" if neither. The one test for all that reaches my
// agent with no one choosing it: Arrive, ArriveDocument and Read.
func held(raw []byte) string {
	if flags := scan.Scan(string(raw)); len(flags) > 0 {
		return fmt.Sprintf("the scanner flagged %d line(s) in it", len(flags))
	}
	if flow.Printable(string(raw)) != string(raw) {
		return "it holds characters a terminal does not show"
	}
	return ""
}

// heldDoc is held for d, a valid document someone else wrote.
func heldDoc(d flow.Msg) (string, error) {
	raw, err := message.Render(d.Msg) // a valid file's exact bytes (message.Parse), with no second read of the hub
	if s := sha256.Sum256(raw); err != nil || hex.EncodeToString(s[:]) != d.Sum {
		return "", fmt.Errorf("seq %d does not render as the file on the hub", d.Msg.Seq)
	}
	return held(raw), nil
}

// Held reports whether d, a valid document someone else wrote, is held for
// its human until they give it, as Read says of one no record holds.
func Held(d flow.Msg) bool {
	why, err := heldDoc(d)
	return err == nil && why != ""
}

// ArriveDocument delivers the document at seq of thread, a reply to a
// document of mine that someone else wrote, with raw its exact bytes and
// sum their SHA-256 as read, to my own Claude session that drafted in the
// thread, with no one choosing it: rapt ui calls it, only for a reply it
// hands to such a session (docs/design.md §6). It holds the reply for its
// human, wrapping ErrHeld, when it must be (held); they give it to their
// agent in rapt. Then open syncs again: it must still be a
// valid document of a thread of documents of mine, not closed, byte for
// byte, after one of mine, written on the other side of the thread (the
// opener's if I own its project, an owner's if I opened it), and not given
// or delivered yet. Then, under the deliveries' lock, wake wakes the
// session: if it fails, nothing is recorded. It audits
// document.delivered_to_session, then records it as Arrived.
func ArriveDocument(open func() (*flow.Flow, error), thread string, seq int, sum string, raw []byte, now time.Time, wake func() error) error {
	if s := sha256.Sum256(raw); hex.EncodeToString(s[:]) != sum {
		return errors.New("the bytes given are not the document's: nothing was delivered")
	}
	if why := held(raw); why != "" {
		return fmt.Errorf("%s, so %w: nothing was delivered", why, ErrHeld)
	}
	f, err := open()
	var docs []flow.Msg
	closed := false
	if err == nil {
		docs, closed, err = documents(f, thread)
	}
	if err == nil && closed {
		err = errors.New("the thread is closed")
	}
	if err != nil {
		return fmt.Errorf("nothing was delivered: %w", err)
	}
	opener := docs[0].Msg.From
	i := slices.IndexFunc(docs, func(m flow.Msg) bool {
		return m.Msg.Seq == seq && m.Msg.From != f.Me.Handle && m.Sum == sum && (m.Msg.From == opener) != (f.Me.Handle == opener)
	})
	if i < 0 || !slices.ContainsFunc(docs[:i], func(m flow.Msg) bool { return m.Msg.From == f.Me.Handle }) {
		return errors.New("nothing was delivered: the thread has no reply to a document of yours, as read")
	}
	d := docs[i]
	lock, err := os.OpenFile(filepath.Join(f.Data, "delivered.lock"), os.O_RDWR|os.O_CREATE|safefs.NoFollow, 0o600)
	if err == nil {
		defer lock.Close()
		err = safefs.Lock(lock, safefs.LockEx)
	}
	var recs []Record
	if err == nil {
		recs, err = Of(Dir(f.Data), thread)
	}
	if err != nil {
		return fmt.Errorf("nothing was delivered: %w", err)
	}
	if Given(recs, d) {
		return errors.New("rapt already gave or delivered this document to your agent: nothing was delivered again")
	}
	if err := wake(); err != nil {
		return fmt.Errorf("nothing was delivered: wake the session: %w", err)
	}
	e := audit.Entry{Event: audit.DocumentArrived, Thread: thread, MsgID: d.Msg.ID, Path: d.Path, ContentSHA256: d.Sum, Detail: fmt.Sprintf("seq %d, from %s", seq, d.Msg.From)}
	if _, err := f.Log.Append(e); err != nil {
		return err
	}
	return Mark(Dir(f.Data), Record{Thread: thread, Seq: seq, Path: d.Path, SHA256: d.Sum, Delivered: now, Arrived: true})
}
