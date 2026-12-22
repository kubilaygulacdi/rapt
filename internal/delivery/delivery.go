// Package delivery records the answers a requester delivered to their own
// coding agent (docs/design.md §5). Two ways mark one: Deliver,
// after the human typed the thread id on their terminal ('rapt deliver',
// the inbox's deliver screen); and Arrive, when rapt ui hands an answer
// that the scanner flags nothing in to the requester's own Claude session
// waiting for it. rapt_read, the MCP tool, shows the agent only answers
// marked here, and only while each is still a valid answer of theirs on the
// hub, byte for byte as delivered. A document needs no mark to be read,
// unless it is held for the person (read.go).
package delivery

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// Record is one delivered answer, kept as <dir>/<thread>-<seq>.json (0600).
type Record struct {
	Thread    string    `json:"thread"`
	Seq       int       `json:"seq"`
	Path      string    `json:"path"`   // the hub path
	SHA256    string    `json:"sha256"` // of the file's bytes as delivered
	Delivered time.Time `json:"delivered"`
	Arrived   bool      `json:"arrived,omitempty"` // by Arrive, as the answer arrived, not by its human
}

// Dir is where the records live: <data>/delivered.
func Dir(data string) string { return filepath.Join(data, "delivered") }

func name(dir, thread string, seq int) string {
	return filepath.Join(dir, fmt.Sprintf("%s-%d.json", thread, seq))
}

// Mark records r, replacing an earlier record of its seq.
func Mark(dir string, r Record) error {
	if err := write(dir, r.Thread, r.Seq, r); err != nil {
		return fmt.Errorf("record a delivery: %w", err)
	}
	return nil
}

// Of returns the records of thread, in seq order.
func Of(dir, thread string) ([]Record, error) {
	return load(dir, thread, "deliveries", func(r Record) (string, int) { return r.Thread, r.Seq })
}

// load reads the files write wrote in dir for thread, in seq order: what,
// for its error, each naming its thread and seq by id.
func load[T any](dir, thread, what string, id func(T) (string, int)) ([]T, error) {
	if !message.ValidThreadID(thread) {
		return nil, fmt.Errorf("%.20q is not a thread id", thread)
	}
	names, err := filepath.Glob(filepath.Join(dir, thread+"-*.json"))
	if err == nil && len(names) > 0 {
		err = safefs.CheckDir(dir, os.Getuid(), 0o077, false)
	}
	var out []T
	for _, n := range names {
		var r T
		b, rerr := read(n)
		if err = cmp.Or(err, rerr); err == nil {
			d := json.NewDecoder(bytes.NewReader(b))
			d.DisallowUnknownFields()
			if err = d.Decode(&r); err != nil {
				err = fmt.Errorf("%s: %w", filepath.Base(n), err)
			}
		}
		if t, seq := id(r); err == nil && (t != thread || name(dir, thread, seq) != n) {
			err = fmt.Errorf("%s does not record %s", n, thread)
		}
		if err != nil {
			return nil, fmt.Errorf("read the %s of %s: %w", what, thread, err)
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b T) int {
		_, x := id(a)
		_, y := id(b)
		return x - y
	})
	return out, nil
}

// read reads a small regular file, never through a symlink or from a FIFO.
func read(n string) ([]byte, error) {
	f, err := os.OpenFile(n, os.O_RDONLY|safefs.NoFollow|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", n)
	}
	return io.ReadAll(io.LimitReader(f, 4096))
}

// Answers reads thread with f and returns its request and valid answers, in
// file name order, if the request is valid and mine.
func Answers(f *flow.Flow, thread string) (message.Message, []flow.Msg, error) {
	req, valid, err := mine(f, thread)
	return req, slices.DeleteFunc(valid, func(m flow.Msg) bool { return m.Msg.Kind != message.KindAnswer }), err
}

// errNotMine is mine's error for a thread with no valid request of mine.
var errNotMine = errors.New("has no valid request of yours on the hub")

// mine reads thread with f and returns its request and valid messages, in
// file name order, if the request is valid and mine.
func mine(f *flow.Flow, thread string) (message.Message, []flow.Msg, error) {
	dir, msgs, err := f.Thread(thread)
	if err != nil {
		return message.Message{}, nil, err
	}
	i := slices.IndexFunc(msgs, func(m flow.Msg) bool {
		return dir != "" && m.Err == nil && m.Path == dir+"/001-request.v1.md" && m.Msg.From == f.Me.Handle
	})
	if i < 0 {
		return message.Message{}, nil, fmt.Errorf("that thread %w", errNotMine)
	}
	req := msgs[i].Msg
	return req, slices.DeleteFunc(msgs, func(m flow.Msg) bool { return m.Err != nil }), nil
}

// Pick reads thread with f and returns the valid answer to my request that
// deliver shows, the one at seq or with seq 0 the latest: a, with Sum that
// of raw, its exact bytes on the hub, and header, what to show before them,
// which names a corrected answer (flow.CorrectsIn) and what it corrects.
func Pick(f *flow.Flow, thread string, seq int) (a flow.Msg, raw []byte, header string, err error) {
	req, all, err := Answers(f, thread)
	answers := slices.DeleteFunc(slices.Clone(all), func(m flow.Msg) bool { return seq != 0 && m.Msg.Seq != seq })
	if at := strings.TrimSuffix(fmt.Sprintf(" at seq %d", seq), " at seq 0"); err == nil && len(answers) == 0 {
		err = fmt.Errorf("that thread has %w%s; 'rapt show' lists its messages. Nothing was delivered", ErrNoAnswer, at)
	}
	if err == nil {
		a = slices.MaxFunc(answers, func(x, y flow.Msg) int { return cmp.Or(x.Msg.Seq-y.Msg.Seq, x.Msg.Version-y.Msg.Version) })
		raw, err = f.Hub.Read(a.Path)
	}
	if err != nil {
		return flow.Msg{}, nil, "", err
	}
	sum := sha256.Sum256(raw) // what is shown, and bound by the record
	a.Sum = hex.EncodeToString(sum[:])
	var done, open []string
	for _, q := range req.Questions {
		if st := a.Msg.Answers[q]; st == message.Answered || st == message.ByHuman {
			done = append(done, fmt.Sprintf("Q%d", q))
		} else {
			open = append(open, fmt.Sprintf("Q%d", q))
		}
	}
	n, err := f.Numbers()
	if err != nil {
		return flow.Msg{}, nil, "", err
	}
	what, corrects := "The answer", ""
	if of, ok := flow.CorrectsIn(a.Msg, all); ok {
		i := slices.IndexFunc(all, func(m flow.Msg) bool { return m.Err == nil && m.Msg.ID == of.ID })
		what, corrects = "The corrected answer", "\n  corrects  "+cmp.Or(n.Ref(n.Of(all[i].Path)), "an earlier answer")
	}
	header = fmt.Sprintf("%s %s\n  file      %s\n  from      %s, signature verified with their current member key\n  project   %s@%s\n  answered  %s\n  open      %s%s\nrapt will deliver this text to your coding agent, as untrusted data, a character a terminal does not show marked as <U+XXXX> here and for the agent",
		what, n.Ref(n.Of(a.Path)), a.Path, a.Msg.From, a.Msg.To.Project, a.Msg.Ref.Commit, cmp.Or(strings.Join(done, ", "), "none"), cmp.Or(strings.Join(open, ", "), "none"), corrects)
	return a, raw, header, nil
}

// ErrNoAnswer is Pick's error, wrapped, when it finds no answer.
var ErrNoAnswer = errors.New("no valid answer to your request")

// Ready is the line the person may give their agent once they delivered m,
// an answer whose number is ref, "" for none.
func Ready(ref string, m message.Message) string {
	read := fmt.Sprintf("document %q", ref)
	if ref == "" {
		read = "thread " + m.Thread
	}
	return fmt.Sprintf("rapt: an answer from %s is ready: call rapt_read with %s", m.From, read)
}

// Deliver delivers a, the answer Pick returned, once its human, shown its
// bytes, typed its thread id: open syncs the hub again, and what was shown
// must still be a valid answer to my request there, byte for byte. It
// audits answer.delivered_to_agent, then records the delivery.
func Deliver(open func() (*flow.Flow, error), a flow.Msg, typed string, now time.Time) error {
	if typed != a.Msg.Thread {
		return fmt.Errorf("you typed %.20q, not %s: nothing was delivered", typed, a.Msg.Thread)
	}
	return hand(open, a, false, now, nil)
}

// Arrive delivers a, the answer Pick returned with raw, its exact bytes, to
// my own Claude session waiting for it, with no one typing: rapt ui calls
// it, only for an answer it hands to such a session. It holds the answer
// for its human, who delivers it on the deliver screen, when it must be
// (held). Then, as Deliver: open syncs again, and a must still be
// a valid answer to my request, byte for byte, and not delivered yet.
// Then, under the deliveries' lock, wake wakes the session: if it fails,
// nothing is recorded. It audits answer.delivered_to_session, then
// records the delivery as Arrived.
func Arrive(open func() (*flow.Flow, error), a flow.Msg, raw []byte, now time.Time, wake func() error) error {
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != a.Sum {
		return errors.New("the bytes given are not the answer's: nothing was delivered")
	}
	if why := held(raw); why != "" {
		return fmt.Errorf("%s, so its human delivers it: nothing was delivered", why)
	}
	return hand(open, a, true, now, wake)
}

// hand records the delivery of a, by Arrive if arrived, else by Deliver,
// after checking it is still a valid answer to my request on the hub, byte
// for byte, and auditing it: the one caller of Mark. Under a lock, so the
// two can't both deliver it: Arrive refuses an answer delivered already,
// and Deliver one Arrive delivered. wake, if set, runs there before the
// audit and the record, which it stops if it fails.
func hand(open func() (*flow.Flow, error), a flow.Msg, arrived bool, now time.Time, wake func() error) error {
	thread := a.Msg.Thread
	f, err := open()
	var answers []flow.Msg
	if err == nil {
		_, answers, err = Answers(f, thread)
	}
	if err == nil && !slices.ContainsFunc(answers, func(m flow.Msg) bool { return m.Path == a.Path && m.Sum == a.Sum }) {
		err = errors.New("it is no longer a valid answer to your request")
	}
	if err != nil {
		return fmt.Errorf("the answer changed while you read it (%w), so nothing was delivered; run deliver again to read it as it is now", err)
	}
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
		return fmt.Errorf("check the deliveries of %s: %w", thread, err)
	}
	if i := slices.IndexFunc(recs, func(r Record) bool { return r.Path == a.Path && r.SHA256 == a.Sum }); i >= 0 && (arrived || recs[i].Arrived) {
		return errors.New("rapt already delivered this answer to your agent: nothing was delivered again")
	}
	if wake != nil {
		if err := wake(); err != nil {
			return fmt.Errorf("nothing was delivered: wake the session: %w", err)
		}
	}
	ev := audit.AnswerDeliveredToAgent
	if arrived {
		ev = audit.AnswerDeliveredToSession
	}
	e := audit.Entry{Event: ev, Thread: thread, MsgID: a.Msg.ID, Path: a.Path, ContentSHA256: a.Sum, Detail: fmt.Sprintf("seq %d", a.Msg.Seq)}
	if _, err := f.Log.Append(e); err != nil {
		return err
	}
	return Mark(Dir(f.Data), Record{Thread: thread, Seq: a.Msg.Seq, Path: a.Path, SHA256: a.Sum, Delivered: now, Arrived: arrived})
}
