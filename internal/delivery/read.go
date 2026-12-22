package delivery

import (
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
)

// My agent reads any thread of documents of mine at its person's call
// (docs/design.md §6, decided 2026-12-22), with no Give before it: all but
// what is held for the person (held). A read with no record (Record) makes
// none, which would say the person gave it: it leaves a trace of its own,
// so the inbox can say my agent read a document before the person did.

// Reading is one message of a thread of documents, for rapt_read.
type Reading struct {
	M      flow.Msg // M.Err: an invalid file, never shown nor quoted
	Record *Record  // the give or arrival that holds it as it is; nil if none
	Why    string   // why my agent is not shown it, after "is"; "" if it is
}

// ErrRecords is Read's error, wrapped, when the records on this machine of
// what the person gave or was delivered (Of) can't be read: no fault of the
// hub's.
var ErrRecords = errors.New("rapt's own records of the thread on this machine can't be read")

// Read reads thread, a thread of documents of mine (Documents), with f for
// my agent: each of its messages, in seq order, and whether it is closed.
// Shown are its valid documents: mine, and those someone else wrote, but
// one held stays with the person until they give it as it is.
func Read(f *flow.Flow, thread string) (rs []Reading, closed bool, err error) {
	msgs, closed, err := messages(f, thread)
	if err != nil {
		return nil, false, err
	}
	recs, err := Of(Dir(f.Data), thread)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %w", ErrRecords, err)
	}
	for _, m := range msgs {
		r := Reading{M: m}
		switch i := slices.IndexFunc(recs, func(r Record) bool { return Given([]Record{r}, m) }); {
		case m.Err != nil:
			r.Why = "an invalid file"
		case m.Msg.Kind == message.KindClose:
			r.Why = "the thread's close: your human reads its reason in rapt"
		case m.Msg.Kind != message.KindDocument:
			r.Why = "a note, not a document: your human reads it in rapt"
		case m.Msg.From == f.Me.Handle:
		case i >= 0:
			r.Record = &recs[i]
		default:
			raw, err := message.Render(m.Msg) // a valid file's exact bytes (message.Parse), with no second read of the hub
			if s := sha256.Sum256(raw); err != nil || hex.EncodeToString(s[:]) != m.Sum {
				return nil, false, fmt.Errorf("seq %d does not render as the file on the hub", m.Msg.Seq)
			}
			if why := held(raw); why != "" {
				r.Why = "held: " + why + "; " + map[bool]string{false: "your human gives it in rapt (Give to agent)", true: "the thread is closed, so your human can only read it in rapt"}[closed]
			}
		}
		rs = append(rs, r)
	}
	return rs, closed, nil
}

// AtCall is the trace of a read at my agent's call: rapt_read showed it a
// document someone else wrote that no record held, kept as
// <data>/reads/<thread>-<seq>.json (0600).
type AtCall struct {
	Thread string    `json:"thread"`
	Seq    int       `json:"seq"`
	Path   string    `json:"path"`   // the hub path
	SHA256 string    `json:"sha256"` // of the file's bytes as shown
	By     string    `json:"by"`     // my handle, whose agent read it
	Read   time.Time `json:"read"`
}

// ReadsDir is where the traces live: <data>/reads.
func ReadsDir(data string) string { return filepath.Join(data, "reads") }

// Trace records that rapt_read shows my agent docs, documents of one thread
// of documents that no record holds, at now: for each I did not write its
// trace, then an audit entry, document.read_at_call. rapt_read calls it
// before it returns the text, and returns none if it fails. Then no trace
// it wrote stays, so the inbox does not say my agent read what it was not
// shown. A document traced as it is keeps its trace: when it was first read.
func Trace(f *flow.Flow, docs []flow.Msg, now time.Time) (err error) {
	if len(docs) == 0 {
		return nil
	}
	thread := docs[0].Msg.Thread
	var wrote []string
	defer func() {
		if err != nil {
			for _, n := range wrote {
				os.Remove(n)
			}
			err = fmt.Errorf("record that your agent read %w", err)
		}
	}()
	lock, err := os.OpenFile(filepath.Join(f.Data, "delivered.lock"), os.O_RDWR|os.O_CREATE|safefs.NoFollow, 0o600)
	if err == nil {
		defer lock.Close()
		err = safefs.Lock(lock, safefs.LockEx)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", thread, err)
	}
	had, _ := Traces(f.Data, thread) // unreadable: written anew
	for _, d := range docs {
		if d.Msg.From == f.Me.Handle || Traced(had, d, f.Me.Handle) {
			continue
		}
		if err := write(ReadsDir(f.Data), thread, d.Msg.Seq, AtCall{Thread: thread, Seq: d.Msg.Seq, Path: d.Path, SHA256: d.Sum, By: f.Me.Handle, Read: now}); err != nil {
			return fmt.Errorf("seq %d of %s: %w", d.Msg.Seq, thread, err)
		}
		wrote = append(wrote, name(ReadsDir(f.Data), thread, d.Msg.Seq))
	}
	for _, d := range docs {
		detail := map[bool]string{true: "seq %d, from %s, my own side's", false: "seq %d, from %s, not given by the person"}[d.Msg.From == f.Me.Handle]
		if _, err := f.Log.Append(audit.Entry{Event: audit.DocumentReadAtCall, Thread: thread, MsgID: d.Msg.ID, Path: d.Path, ContentSHA256: d.Sum, Detail: fmt.Sprintf(detail, d.Msg.Seq, d.Msg.From)}); err != nil {
			return fmt.Errorf("seq %d of %s: %w", d.Msg.Seq, thread, err)
		}
	}
	return nil
}

// Traces returns the traces of thread kept in data, in seq order.
func Traces(data, thread string) ([]AtCall, error) {
	return load(ReadsDir(data), thread, "reads", func(s AtCall) (string, int) { return s.Thread, s.Seq })
}

// Traced reports whether ts, a thread's traces (Traces), say that my agent
// (me, my handle) read d, as it is, with no record of it.
func Traced(ts []AtCall, d flow.Msg, me string) bool {
	return slices.ContainsFunc(ts, func(s AtCall) bool { return s.Path == d.Path && s.SHA256 == d.Sum && s.By == me })
}
