package audit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	thread = "T-7f3k9q"
	msgID  = "01JC9Z6V3K8R2ZQ4W7P5N1M0XA"
)

// newLog returns a log in a data directory that does not exist yet.
func newLog(t *testing.T) (*Log, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data", "audit.jsonl")
	return New(path), path
}

// fill appends n entries with details "step 1" … "step n".
func fill(t *testing.T, l *Log, n int) []Entry {
	t.Helper()
	var out []Entry
	for i := 1; i <= n; i++ {
		e, err := l.Append(Entry{Event: ResponderTool, Thread: thread, Detail: fmt.Sprintf("step %d", i)})
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func lines(t *testing.T, path string) [][]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
}

func join(ls [][]byte) []byte { return append(bytes.Join(ls, []byte("\n")), '\n') }

func wantBreak(t *testing.T, err error, line int, reason string) {
	t.Helper()
	var b *Break
	if !errors.As(err, &b) {
		t.Fatalf("got error %v, want a break at line %d", err, line)
	}
	if b.Line != line || !strings.Contains(b.Reason, reason) {
		t.Errorf("got %v, want line %d: …%s…", b, line, reason)
	}
}

func TestEncoding(t *testing.T) {
	e := Entry{
		Seq: 7, Time: time.Date(2026, 11, 11, 13, 16, 2, 500_000_000, time.UTC), Event: DraftEdited,
		Thread: thread, MsgID: msgID, Path: "drafts/T-7f3k9q/002-answer.v1.md",
		ContentSHA256: strings.Repeat("ab", 32), Detail: `Grüße, "quoted" \ back`, PrevHash: Genesis,
	}
	want := `{"seq":7,"time":"2026-11-11T13:16:02.5Z","event":"draft.edited","thread":"T-7f3k9q",` +
		`"msg_id":"01JC9Z6V3K8R2ZQ4W7P5N1M0XA","path":"drafts/T-7f3k9q/002-answer.v1.md",` +
		`"content_sha256":"` + strings.Repeat("ab", 32) + `","detail":"Grüße, \"quoted\" \\ back",` +
		`"prev_hash":"` + Genesis + `"}`
	if got := string(e.encode(false)); got != want {
		t.Fatalf("encode(false) =\n%s\nwant\n%s", got, want)
	}
	// The encoding is plain JSON.
	var back map[string]any
	if err := json.Unmarshal([]byte(want), &back); err != nil || back["detail"] != e.Detail {
		t.Fatalf("not JSON, or detail changed: %v %q", err, back["detail"])
	}
	e.Hash = e.sum()
	line := e.encode(true)
	if !bytes.HasSuffix(line, []byte(`,"hash":"`+e.Hash+`"}`)) {
		t.Errorf("hash is not the last member: %s", line)
	}
	if got, err := ParseLine(line); err != nil || !bytes.Equal(got.encode(true), line) {
		t.Errorf("ParseLine: %v", err)
	}
}

func TestChainRoundTrip(t *testing.T) {
	l, path := newLog(t)
	if n, err := l.Verify(); n != 0 || err != nil {
		t.Fatalf("missing log: %d entries, %v", n, err)
	}
	wrote := []Entry{
		{Event: DraftCreated, Thread: thread, MsgID: msgID, Path: "drafts/T-7f3k9q/001-request.v1.md", ContentSHA256: strings.Repeat("0f", 32)},
		{Event: MessageApproved, Thread: thread, ContentSHA256: strings.Repeat("0f", 32)},
		{Event: MessagePushed, Thread: thread, Detail: "commit 4d5e6f7"},
	}
	for i, e := range wrote {
		got, err := l.Append(e)
		if err != nil {
			t.Fatal(err)
		}
		wrote[i] = got
	}
	got, err := l.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(wrote) {
		t.Fatalf("read %d entries, want %d", len(got), len(wrote))
	}
	prev := Genesis
	for i, e := range got {
		if !bytes.Equal(e.encode(true), wrote[i].encode(true)) {
			t.Errorf("entry %d: read %s, appended %s", i, e.encode(true), wrote[i].encode(true))
		}
		if e.Seq != int64(i+1) || e.PrevHash != prev || e.Hash != e.sum() || e.Time.Location() != time.UTC {
			t.Errorf("entry %d is not chained: %+v", i, e)
		}
		prev = e.Hash
	}
	if n, err := l.Verify(); n != 3 || err != nil {
		t.Errorf("Verify: %d entries, %v", n, err)
	}
	if ls := lines(t, path); len(ls) != 3 {
		t.Errorf("file has %d lines, want 3", len(ls))
	}
}

func TestTamper(t *testing.T) {
	// reseal edits an entry and recomputes its own hash, as a forger would.
	reseal := func(t *testing.T, line []byte, edit func(*Entry)) []byte {
		e, err := ParseLine(line)
		if err != nil {
			t.Fatal(err)
		}
		edit(&e)
		e.Hash = e.sum()
		return e.encode(true)
	}
	tests := []struct {
		name   string
		tamper func(t *testing.T, ls [][]byte) []byte
		line   int
		reason string
	}{
		{"edit", func(t *testing.T, ls [][]byte) []byte {
			ls[2] = bytes.Replace(ls[2], []byte("step 3"), []byte("step 9"), 1)
			return join(ls)
		}, 3, "the hash does not match"},
		{"edit and rehash", func(t *testing.T, ls [][]byte) []byte {
			ls[2] = reseal(t, ls[2], func(e *Entry) { e.Detail = "step 9" })
			return join(ls)
		}, 4, "prev_hash is not the hash of the line before"},
		{"delete", func(t *testing.T, ls [][]byte) []byte {
			return join(append(ls[:2], ls[3:]...))
		}, 3, "seq 4 follows seq 2"},
		{"delete first", func(t *testing.T, ls [][]byte) []byte {
			return join(ls[1:])
		}, 1, "the first entry is not seq 1"},
		{"reorder", func(t *testing.T, ls [][]byte) []byte {
			ls[1], ls[2] = ls[2], ls[1]
			return join(ls)
		}, 2, "seq 3 follows seq 1"},
		{"insert a copy", func(t *testing.T, ls [][]byte) []byte {
			return join(append(ls[:2], append([][]byte{ls[1]}, ls[2:]...)...))
		}, 3, "seq 2 follows seq 2"},
		{"insert a forged entry", func(t *testing.T, ls [][]byte) []byte {
			prev, _ := ParseLine(ls[1])
			_, forged, err := seal(Entry{Event: ResponderTool, Detail: "forged"}, &prev, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			return join(append(ls[:2], append([][]byte{forged}, ls[2:]...)...))
		}, 4, "seq 3 follows seq 3"},
		{"truncate", func(t *testing.T, ls [][]byte) []byte {
			data := join(ls)
			return data[:len(data)-40]
		}, 5, "no newline at the end"},
		{"seq gap", func(t *testing.T, ls [][]byte) []byte {
			ls[2] = reseal(t, ls[2], func(e *Entry) { e.Seq = 4 })
			return join(ls)
		}, 3, "seq 4 follows seq 2"},
		{"forged prev_hash", func(t *testing.T, ls [][]byte) []byte {
			ls[2] = reseal(t, ls[2], func(e *Entry) { e.PrevHash = Genesis })
			return join(ls)
		}, 3, "prev_hash is not the hash of the line before"},
		{"not canonical", func(t *testing.T, ls [][]byte) []byte {
			ls[2] = bytes.Replace(ls[2], []byte(`,"event"`), []byte(`, "event"`), 1)
			return join(ls)
		}, 3, "canonical"},
		{"unknown field", func(t *testing.T, ls [][]byte) []byte {
			ls[2] = bytes.Replace(ls[2], []byte(`{`), []byte(`{"x":1,`), 1)
			return join(ls)
		}, 3, "known fields"},
		{"blank line", func(t *testing.T, ls [][]byte) []byte {
			return join(append(ls[:2], append([][]byte{nil}, ls[2:]...)...))
		}, 3, "known fields"},
		{"too long", func(t *testing.T, ls [][]byte) []byte {
			ls[2] = bytes.Repeat([]byte("x"), MaxEntrySize+5000)
			return join(ls)
		}, 3, "longer than"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, path := newLog(t)
			fill(t, l, 5)
			if err := os.WriteFile(path, tt.tamper(t, lines(t, path)), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := l.Verify()
			wantBreak(t, err, tt.line, tt.reason)
		})
	}
}

// TestAppendAfterBreak pins the broken-chain policy: Append keeps the bad
// bytes, writes a marker that starts a new chain, and carries on, while
// Verify keeps reporting the break.
func TestAppendAfterBreak(t *testing.T) {
	tests := []struct {
		name      string
		tail      func(last []byte) []byte // replaces the last of three lines, newline included
		newline   bool                     // Append must end the bad line first
		breakLine int
		reason    string
	}{
		{"cut off", func(last []byte) []byte { return last[:len(last)/2] }, true, 3, "not a JSON entry"},
		{"garbage line", func([]byte) []byte { return []byte("garbage\n") }, false, 3, "not a JSON entry"},
		{"complete but no newline", func(last []byte) []byte { return last }, true, 4, "restarts here"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, path := newLog(t)
			fill(t, l, 3)
			ls := lines(t, path)
			old := append(join(ls[:2]), tt.tail(ls[2])...)
			if err := os.WriteFile(path, old, 0o600); err != nil {
				t.Fatal(err)
			}
			e, err := l.Append(Entry{Event: DraftCreated, Thread: thread})
			if err != nil {
				t.Fatalf("Append refused after a break: %v", err)
			}
			data, _ := os.ReadFile(path)
			if !bytes.HasPrefix(data, old) {
				t.Fatal("Append changed the bytes already in the log")
			}
			rest := data[len(old):]
			if got := bytes.HasPrefix(rest, []byte("\n")); got != tt.newline {
				t.Errorf("Append ended the bad line with a newline: %v, want %v", got, tt.newline)
			}
			added := bytes.Split(bytes.TrimSpace(rest), []byte("\n"))
			if len(added) != 2 {
				t.Fatalf("Append added %d lines, want a marker and the entry", len(added))
			}
			marker, err := ParseLine(added[0])
			if err != nil || marker.Event != ChainBroken || marker.Seq != 1 || marker.PrevHash != Genesis {
				t.Errorf("first added line is not a marker starting a chain: %+v, %v", marker, err)
			}
			if e.Seq != 2 || e.PrevHash != marker.Hash {
				t.Errorf("the entry is not chained to the marker: %+v", e)
			}
			// The next append chains normally; Verify still reports the break.
			if e, err = l.Append(Entry{Event: DraftEdited, Thread: thread}); err != nil || e.Seq != 3 {
				t.Errorf("second Append: seq %d, %v", e.Seq, err)
			}
			_, err = l.Verify()
			wantBreak(t, err, tt.breakLine, tt.reason)
		})
	}
}

// TestAppendChild is the child process of TestConcurrentAppends.
func TestAppendChild(t *testing.T) {
	path := os.Getenv("POKE_AUDIT_CHILD_LOG")
	if path == "" {
		t.Skip("child process of TestConcurrentAppends")
	}
	appendMany(t, New(path), os.Getenv("POKE_AUDIT_CHILD_ID"))
}

const perWriter = 25

func appendMany(t *testing.T, l *Log, id string) {
	for i := range perWriter {
		if _, err := l.Append(Entry{Event: ResponderTool, Detail: id + " " + strconv.Itoa(i)}); err != nil {
			t.Error(err)
		}
	}
}

// TestConcurrentAppends runs writers in separate processes (this test binary,
// re-executed) and in goroutines, each with its own file handle. Without the
// flock two writers would chain to the same last line and Verify would find
// a repeated seq.
func TestConcurrentAppends(t *testing.T) {
	l, path := newLog(t)
	const procs, goroutines = 4, 2
	var cmds []*exec.Cmd
	for p := range procs {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAppendChild$", "-test.count=1")
		cmd.Env = append(os.Environ(), "POKE_AUDIT_CHILD_LOG="+path, fmt.Sprintf("POKE_AUDIT_CHILD_ID=proc%d", p))
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("child %d output:\n%s", p, out.String())
			}
		})
		cmds = append(cmds, cmd)
	}
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Go(func() { appendMany(t, New(path), fmt.Sprintf("goroutine%d", g)) })
	}
	wg.Wait()
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Errorf("child %d: %v", i, err)
		}
	}

	entries, err := l.Read()
	if err != nil {
		t.Fatalf("chain broken after concurrent appends: %v", err)
	}
	want := (procs + goroutines) * perWriter
	seen := map[string]bool{}
	for _, e := range entries {
		seen[e.Detail] = true
	}
	if len(entries) != want || len(seen) != want {
		t.Errorf("%d entries, %d distinct, want %d of each", len(entries), len(seen), want)
	}
}

func TestModes(t *testing.T) {
	l, path := newLog(t)
	fill(t, l, 1)
	for p, want := range map[string]fs.FileMode{filepath.Dir(path): fs.ModeDir | 0o700, path: 0o600} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.Mode() & (fs.ModeDir | fs.ModePerm); got != want {
			t.Errorf("%s mode %v, want %v", p, got, want)
		}
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(Entry{Event: DraftCreated}); err == nil || !strings.Contains(err.Error(), "too open") {
		t.Errorf("Append to a 0644 log: %v, want a refusal", err)
	}
}

func TestEntryCap(t *testing.T) {
	l, path := newLog(t)
	if _, err := l.Append(Entry{Event: ResponderTool, Detail: strings.Repeat("x", 600)}); err != nil {
		t.Fatalf("a 600-byte detail: %v", err)
	}
	before, _ := os.ReadFile(path)
	_, err := l.Append(Entry{Event: ResponderTool, Detail: strings.Repeat("x", 900)})
	if err == nil || !strings.Contains(err.Error(), "1024-byte cap") {
		t.Errorf("a 900-byte detail: %v, want the cap error", err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Error("a refused entry changed the log")
	}
	if _, err := ParseLine(bytes.Repeat([]byte("x"), MaxEntrySize+1)); err == nil {
		t.Error("ParseLine accepted a line over the cap")
	}
}

func TestAppendRejects(t *testing.T) {
	tests := []struct {
		name string
		e    Entry
		want string
	}{
		{"unknown event", Entry{Event: "draft.burned"}, "not one callers may append"},
		{"marker event", Entry{Event: ChainBroken}, "not one callers may append"},
		{"bad thread", Entry{Event: DraftCreated, Thread: "../../etc"}, "thread is malformed"},
		{"bad msg id", Entry{Event: DraftCreated, MsgID: "not-a-ulid"}, "msg_id is malformed"},
		{"bad hash", Entry{Event: DraftCreated, ContentSHA256: "ABC"}, "content_sha256 is malformed"},
		{"absolute path", Entry{Event: DraftCreated, Path: "/home/ada/x"}, "path is malformed"},
		{"escape sequence", Entry{Event: DraftCreated, Detail: "\x1b[31mred"}, "detail is malformed"},
		{"newline", Entry{Event: DraftCreated, Detail: "two\nlines"}, "detail is malformed"},
		{"bidi override", Entry{Event: DraftCreated, Detail: "a‮b"}, "detail is malformed"},
		{"invalid UTF-8", Entry{Event: DraftCreated, Path: "a\xffb"}, "path is malformed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, path := newLog(t)
			if _, err := l.Append(tt.e); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want an error containing %q", err, tt.want)
			}
			if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a refused entry created the data directory: %v", err)
			}
		})
	}
}

func FuzzParseLine(f *testing.F) {
	e, line, _ := seal(Entry{Event: DraftCreated, Thread: thread, MsgID: msgID, Detail: `a "b" \ c`}, nil, time.Now().UTC())
	f.Add(line)
	_, line, _ = seal(Entry{Event: MessagePushed, Path: "threads/2026/T-7f3k9q/002-answer.v1.md"}, &e, time.Now().UTC())
	f.Add(line)
	f.Add([]byte(`{"seq":1}`))
	f.Add([]byte(`{"seq":1,"seq":2}`))
	f.Fuzz(func(t *testing.T, line []byte) {
		e, err := ParseLine(line)
		if err != nil {
			return
		}
		if !bytes.Equal(e.encode(true), line) || e.Hash != e.sum() {
			t.Errorf("ParseLine accepted %q, which does not re-encode to itself with its hash", line)
		}
	})
}
