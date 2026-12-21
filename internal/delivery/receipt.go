package delivery

import (
	"bytes"
	"cmp"
	"encoding/json"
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

// A receipt says that rapt_read showed my agent a document that was given
// or delivered to it (docs/design.md §6, Give to agent): the inbox says a
// document is with my agent only once one holds its record as it is. A
// record alone (Give, ArriveDocument) says only that my agent may read it.

// Receipt is rapt_read's record that it showed my agent the document a
// record (Record) let it read, kept as <data>/receipts/<thread>-<seq>.json
// (0600): the record's path, bytes and time, so a new record of the seq
// (the document given again, or changed on the hub) needs a new read.
type Receipt struct {
	Thread string    `json:"thread"`
	Seq    int       `json:"seq"`
	Path   string    `json:"path"`   // the hub path
	SHA256 string    `json:"sha256"` // of the file's bytes as given and shown
	Given  time.Time `json:"given"`  // the record's Delivered: the grant it read under
	By     string    `json:"by"`     // my handle, whose agent read it
	Read   time.Time `json:"read"`
}

// ReceiptDir is where the receipts live: <data>/receipts.
func ReceiptDir(data string) string { return filepath.Join(data, "receipts") }

// ErrStale is Ack's error for a record that is no longer the one of its
// seq: given again, or gone, since rapt_read read it.
var ErrStale = errors.New("it is no longer the record of its seq")

// Ack records that rapt_read showed my agent the document r, its record
// as read (Of), let it read, at now. Under the deliveries' lock, r must
// still be the record of its seq, as it was read (ErrStale); then it
// audits document.read_by_agent and writes the receipt, replacing an
// earlier one of the seq. rapt_read calls it only once it has the text it
// returns, every document of it still valid on the hub byte for byte.
func Ack(f *flow.Flow, r Record, now time.Time) error {
	lock, err := os.OpenFile(filepath.Join(f.Data, "delivered.lock"), os.O_RDWR|os.O_CREATE|safefs.NoFollow, 0o600)
	if err == nil {
		defer lock.Close()
		err = safefs.Lock(lock, safefs.LockEx)
	}
	var recs []Record
	if err == nil {
		recs, err = Of(Dir(f.Data), r.Thread)
	}
	if err == nil && !slices.ContainsFunc(recs, func(x Record) bool { return same(x, r) }) {
		err = ErrStale
	}
	if err != nil {
		return fmt.Errorf("record that your agent read seq %d of %s: %w", r.Seq, r.Thread, err)
	}
	e := audit.Entry{Event: audit.DocumentReadByAgent, Thread: r.Thread, Path: r.Path, ContentSHA256: r.SHA256, Detail: fmt.Sprintf("seq %d", r.Seq)}
	if _, err := f.Log.Append(e); err != nil {
		return err
	}
	if err := write(ReceiptDir(f.Data), r.Thread, r.Seq, Receipt{Thread: r.Thread, Seq: r.Seq, Path: r.Path, SHA256: r.SHA256, Given: r.Delivered, By: f.Me.Handle, Read: now}); err != nil {
		return fmt.Errorf("record that your agent read seq %d of %s: %w", r.Seq, r.Thread, err)
	}
	return nil
}

// same reports whether a and b are one record: one seq's, of the same
// bytes, made at the same time.
func same(a, b Record) bool {
	return a.Thread == b.Thread && a.Seq == b.Seq && a.Path == b.Path && a.SHA256 == b.SHA256 && a.Delivered.Equal(b.Delivered) && a.Arrived == b.Arrived
}

// Receipts returns the receipts of thread kept in data, in seq order.
func Receipts(data, thread string) ([]Receipt, error) {
	if !message.ValidThreadID(thread) {
		return nil, fmt.Errorf("%.20q is not a thread id", thread)
	}
	dir := ReceiptDir(data)
	names, err := filepath.Glob(filepath.Join(dir, thread+"-*.json"))
	if err == nil && len(names) > 0 {
		err = safefs.CheckDir(dir, os.Getuid(), 0o077, false)
	}
	var out []Receipt
	for _, n := range names {
		var r Receipt
		b, rerr := read(n)
		if err = cmp.Or(err, rerr); err == nil {
			d := json.NewDecoder(bytes.NewReader(b))
			d.DisallowUnknownFields()
			err = d.Decode(&r)
		}
		if err == nil && (r.Thread != thread || name(dir, thread, r.Seq) != n) {
			err = fmt.Errorf("%s does not record %s", n, thread)
		}
		if err != nil {
			return nil, fmt.Errorf("read the receipts of %s: %w", thread, err)
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b Receipt) int { return a.Seq - b.Seq })
	return out, nil
}

// Acked reports whether rs, a thread's receipts (Receipts), say that my
// agent (me, my handle) read the document r, its record, let it read,
// under r itself: a receipt of an earlier record of the seq, of other
// bytes or of another person does not count.
func Acked(rs []Receipt, r Record, me string) bool {
	return slices.ContainsFunc(rs, func(x Receipt) bool {
		return x.Thread == r.Thread && x.Seq == r.Seq && x.Path == r.Path && x.SHA256 == r.SHA256 && x.Given.Equal(r.Delivered) && x.By == me
	})
}

// write writes v as dir/<thread>-<seq>.json, 0600, atomically, making dir
// 0700 if missing: Mark's and Ack's.
func write(dir, thread string, seq int, v any) error {
	if !message.ValidThreadID(thread) || seq < 1 {
		return fmt.Errorf("bad thread %.20q or seq %d", thread, seq)
	}
	err := os.MkdirAll(dir, 0o700)
	if err == nil {
		err = safefs.CheckDir(dir, os.Getuid(), 0o077, false)
	}
	var f *os.File
	if err == nil {
		f, err = os.CreateTemp(dir, ".mark-*") // O_EXCL, 0600
	}
	if err != nil {
		return err
	}
	b, _ := json.Marshal(v) // plain fields: it can't fail
	_, err = f.Write(b)
	if err = cmp.Or(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), name(dir, thread, seq))
	}
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	safefs.SyncDir(dir)
	return nil
}
