// Package delivery records the answers a requester delivered to their own
// coding agent (docs/design.md §1 step 10, §5). Only 'poke deliver' marks
// one, after its human typed the thread id on their terminal. poke_read, the
// MCP tool, shows the agent only answers marked here, and only while each is
// still a valid answer of theirs on the hub, byte for byte as delivered.
package delivery

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/kubilaygulacdi/poke/internal/config"
	"github.com/kubilaygulacdi/poke/internal/flow"
	"github.com/kubilaygulacdi/poke/internal/message"
	"github.com/kubilaygulacdi/poke/internal/safefs"
)

// Record is one delivered answer, kept as <dir>/<thread>-<seq>.json (0600).
type Record struct {
	Thread    string    `json:"thread"`
	Seq       int       `json:"seq"`
	Path      string    `json:"path"`   // the hub path
	SHA256    string    `json:"sha256"` // of the file's bytes as delivered
	Delivered time.Time `json:"delivered"`
}

// Dir is where the records live: <data>/delivered.
func Dir(p config.Paths) string { return filepath.Join(p.Data, "delivered") }

func name(dir, thread string, seq int) string {
	return filepath.Join(dir, fmt.Sprintf("%s-%d.json", thread, seq))
}

// Mark records r, replacing an earlier record of its seq.
func Mark(dir string, r Record) error {
	if !message.ValidThreadID(r.Thread) || r.Seq < 1 {
		return fmt.Errorf("record a delivery: bad thread %.20q or seq %d", r.Thread, r.Seq)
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
		return fmt.Errorf("record a delivery: %w", err)
	}
	b, err := json.Marshal(r)
	if err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = cmp.Or(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), name(dir, r.Thread, r.Seq))
	}
	if err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("record a delivery: %w", err)
	}
	safefs.SyncDir(dir)
	return nil
}

// Of returns the records of thread, in seq order.
func Of(dir, thread string) ([]Record, error) {
	if !message.ValidThreadID(thread) {
		return nil, fmt.Errorf("%.20q is not a thread id", thread)
	}
	names, err := filepath.Glob(filepath.Join(dir, thread+"-*.json"))
	if err == nil && len(names) > 0 {
		err = safefs.CheckDir(dir, os.Getuid(), 0o077, false)
	}
	var out []Record
	for _, n := range names {
		var r Record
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
			return nil, fmt.Errorf("read the deliveries of %s: %w", thread, err)
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b Record) int { return a.Seq - b.Seq })
	return out, nil
}

// read reads a small regular file, never through a symlink or from a FIFO.
func read(n string) ([]byte, error) {
	f, err := os.OpenFile(n, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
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
	dir, msgs, err := f.Thread(thread)
	if err != nil {
		return message.Message{}, nil, err
	}
	i := slices.IndexFunc(msgs, func(m flow.Msg) bool {
		return dir != "" && m.Err == nil && m.Path == dir+"/001-request.v1.md" && m.Msg.From == f.Me.Handle
	})
	if i < 0 {
		return message.Message{}, nil, fmt.Errorf("thread %s has no valid request of yours on the hub", thread)
	}
	req := msgs[i].Msg
	return req, slices.DeleteFunc(msgs, func(m flow.Msg) bool { return m.Err != nil || m.Msg.Kind != message.KindAnswer }), nil
}
