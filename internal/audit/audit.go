// Package audit is rapt's local audit log: an append-only, hash-chained JSON
// Lines file at <data>/audit.jsonl. Each entry carries the hash of the entry
// before it, and Verify reports every line where that chain breaks.
// docs/design.md §5.1 specifies the format.
//
// The chain catches accidents and naive edits only. Its hash has no key, so
// anyone who can write the file can rewrite its end with fresh hashes,
// append forged entries or cut whole lines off the end, and nothing detects
// it. Those limits stay until the chain's head is anchored somewhere else,
// which v1 does not do.
//
// The log never holds content: only ids, paths, hashes and a short detail.
// The TUI, the CLI and the MCP server append from separate processes at
// once; an exclusive flock on the file serialises them.
package audit

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// Event names what happened.
type Event string

// The events, as listed in docs/design.md §5.
const (
	RequestReceived          Event = "request.received"              // a request or follow-up for my project arrived
	ResponderStarted         Event = "responder.started"             // detail: snapshot, harness version, model, flags
	ResponderTool            Event = "responder.tool"                // one read or search by the responder
	ResponderFinished        Event = "responder.finished"            // content_sha256: the validated answer; detail: transcript hash, outcome
	DraftCreated             Event = "draft.created"                 // content_sha256: the draft's bytes
	DraftEdited              Event = "draft.edited"                  // content_sha256: the new bytes; detail: the hash they replace
	FlagAcknowledged         Event = "flag.acknowledged"             // a scanner flag accepted before approval
	MessageApproved          Event = "message.approved"              // content_sha256: the exact bytes approved
	MessagePushed            Event = "message.pushed"                // detail: the hub commit
	AnswerDeliveredToAgent   Event = "answer.delivered_to_agent"     // the requester handed an answer to their agent
	AnswerDeliveredToSession Event = "answer.delivered_to_session"   // rapt ui handed an answer, nothing flagged, to the requester's session waiting for it
	AnswerReceived           Event = "answer.received"               // an answer to my request arrived, signature checked
	DocumentReceived         Event = "document.received"             // a document to me arrived in a thread of documents, signature checked
	DocumentGivenToAgent     Event = "document.given_to_agent"       // the person gave a document someone else wrote to their own agent
	DocumentToSession        Event = "document.handed_to_session"    // rapt ui woke the person's own session to read a document they gave it
	DocumentArrived          Event = "document.delivered_to_session" // rapt ui handed a reply to my document, nothing flagged, to the session that drafted in the thread
	DocumentReadByAgent      Event = "document.read_by_agent"        // rapt_read showed my agent a document given or delivered to it, as given (delivery.Ack)
	DocumentReadAtCall       Event = "document.read_at_call"         // rapt_read showed my agent, at its call, a document of my side, or one its person had not given it (delivery.Trace)
	DraftDeleted             Event = "draft.deleted"                 // content_sha256: the bytes deleted
	ChainBroken              Event = "audit.chain_broken"            // written by Append only, see Append
)

// appendable are the events callers may append.
var appendable = []Event{
	RequestReceived, ResponderStarted, ResponderTool, ResponderFinished, DraftCreated, DraftEdited, FlagAcknowledged,
	MessageApproved, MessagePushed, AnswerDeliveredToAgent, AnswerDeliveredToSession, AnswerReceived, DraftDeleted,
	DocumentReceived, DocumentGivenToAgent, DocumentToSession, DocumentArrived, DocumentReadByAgent, DocumentReadAtCall,
}

// Genesis is the prev_hash of a chain's first entry.
const Genesis = "0000000000000000000000000000000000000000000000000000000000000000"

// MaxEntrySize is the longest entry line, in bytes without its newline. It
// keeps entries to ids, paths, hashes and short details: content won't fit.
const MaxEntrySize = 1024

var (
	eventRe = regexp.MustCompile(`^[a-z][a-z_]*(\.[a-z][a-z_]*)+$`)
	hashRe  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Entry is one line of the log. String fields hold printable ASCII only
// (0x20 to 0x7e), so an entry is one line, safe to print to a terminal, and
// its canonical form does not depend on Unicode tables.
type Entry struct {
	Seq           int64     // 1, 2, 3… within a chain; set by Append
	Time          time.Time // UTC; set by Append
	Event         Event     //
	Thread        string    // optional thread id
	MsgID         string    // optional message id
	Path          string    // optional hub path, or a path relative to the data directory; never absolute
	ContentSHA256 string    // optional hex SHA-256 of the content concerned, never the content
	Detail        string    // optional short note; never message text, secrets or file contents
	PrevHash      string    // the previous entry's Hash, or Genesis; set by Append
	Hash          string    // hex SHA-256 of encode(false); set by Append
}

// Path returns the audit log's path, <data>/audit.jsonl.
func Path(p config.Paths) string { return filepath.Join(p.Data, "audit.jsonl") }

// Log is the audit log file at a path.
type Log struct{ path string }

// New returns the log at path. It creates nothing; the first Append does.
func New(path string) *Log { return &Log{path: path} }

// Break is one line where the chain is broken; Line counts from 1. Marked
// means a restart marker follows the line: Append found it invalid when it
// came to append after it. A crash leaves that, but so can tampering, and
// the marker can't tell which. An unmarked break was found only by reading
// the whole file.
type Break struct {
	Line   int
	Reason string
	Marked bool
}

// Breaks lists every break in a log, by line. Read and Verify return it as
// their error.
type Breaks []Break

// maxShown caps how many breaks Error lists.
const maxShown = 20

func (bs Breaks) Error() string {
	var b strings.Builder
	places := "places"
	if len(bs) == 1 {
		places = "place"
	}
	fmt.Fprintf(&b, "audit chain broken in %d %s:", len(bs), places)
	for i, x := range bs {
		if i == maxShown {
			fmt.Fprintf(&b, "\n  … and %d more", len(bs)-i)
			break
		}
		tag := "unexplained"
		if x.Marked {
			tag = "marked"
		}
		fmt.Fprintf(&b, "\n  line %d [%s]: %s", x.Line, tag, x.Reason)
	}
	b.WriteString("\n[marked]: rapt found the line invalid when appending and restarted the chain after it; a crash or tampering, it can't tell which" +
		"\n[unexplained]: no restart marker follows; found only by reading the whole file")
	return b.String()
}

// Why Append distrusts the last line; see tail.
const (
	reasonCut     = "cut off, probably by an interrupted write"
	reasonInvalid = "not a valid entry"
)

// testHookLocked, if set, runs in Append right after it takes the lock.
var testHookLocked func()

// Append adds e to the log and returns it as written, with Seq, Time,
// PrevHash and Hash filled in; whatever e held in them is ignored.
//
// Under an exclusive flock on the file it reads the last line, chains e to
// it, writes the new line with O_APPEND and fsyncs. The file is created 0600
// in a 0700 directory. Append refuses a file that isn't the user's own or
// that group or others can access, and a directory others can write.
//
// If the last line is cut off (an interrupted write), not a valid entry, or
// has a seq nothing can follow, Append does not refuse. It keeps those
// bytes, ends them with a newline if needed, and writes a ChainBroken marker
// that starts a new chain (seq 1, Genesis) before e. Refusing would block
// every audited action until someone edited or deleted the log, and a
// deleted log loses the trail without a trace. Verify reports the marked
// break for as long as the file exists. Append checks only the last line, so
// its cost does not grow with the log; Verify checks the whole chain.
func (l *Log) Append(e Entry) (Entry, error) {
	now := time.Now().UTC()
	if !slices.Contains(appendable, e.Event) {
		return Entry{}, fmt.Errorf("append audit entry: event %q is not one callers may append", e.Event)
	}
	if _, _, err := seal(e, nil, now); err != nil { // fail before touching the disk
		return Entry{}, fmt.Errorf("append audit entry: %w", err)
	}
	f, st, err := l.openLocked()
	if err != nil {
		return Entry{}, err
	}
	defer f.Close() // also releases the lock
	last, reason, err := tail(f, st.Size())
	if err != nil {
		return Entry{}, fmt.Errorf("read audit log: %w", err)
	}

	var out []byte
	if reason != "" {
		if reason == reasonCut {
			out = append(out, '\n')
		}
		marker, line, err := seal(Entry{Event: ChainBroken, Detail: "the line before is " + reason}, nil, now)
		if err != nil {
			return Entry{}, fmt.Errorf("append audit entry: %w", err)
		}
		out = append(append(out, line...), '\n')
		last = &marker
	}
	e, line, err := seal(e, last, now)
	if err != nil {
		return Entry{}, fmt.Errorf("append audit entry: %w", err)
	}
	out = append(append(out, line...), '\n')
	if _, err := f.Write(out); err != nil {
		return Entry{}, fmt.Errorf("write audit log: %w", err)
	}
	if err := f.Sync(); err != nil {
		return Entry{}, fmt.Errorf("sync audit log: %w", err)
	}
	return e, nil
}

// openLocked opens the log for appending and locks it. If the file at the
// path changed while it waited for the lock (an editor's save, a rotation),
// it opens the new one, so an entry never lands in a file that is no longer
// the log.
func (l *Log) openLocked() (*os.File, fs.FileInfo, error) {
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return nil, nil, fmt.Errorf("create audit log directory: %w", err)
	}
	if err := l.checkDir(); err != nil {
		return nil, nil, err
	}
	for range 10 {
		f, err := os.OpenFile(l.path, os.O_RDWR|os.O_APPEND|os.O_CREATE|safefs.NoFollow|syscall.O_NONBLOCK, 0o600)
		if err != nil {
			return nil, nil, fmt.Errorf("open audit log: %w", err)
		}
		st, err := lockRegular(f, safefs.LockEx)
		if err == nil && testHookLocked != nil {
			testHookLocked()
		}
		var now fs.FileInfo
		if err == nil {
			now, err = os.Lstat(l.path)
		}
		if err == nil && os.SameFile(st, now) {
			if err := safefs.CheckOwner(l.path, st, os.Getuid(), 0o077); err != nil {
				f.Close()
				return nil, nil, err
			}
			return f, st, nil
		}
		f.Close()
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, nil, err
		}
	}
	return nil, nil, fmt.Errorf("open audit log: %s keeps being replaced", l.path)
}

// checkDir refuses a log directory that isn't the user's own or that group
// or others can write, the rule identity uses: they could swap the log.
func (l *Log) checkDir() error {
	if err := safefs.CheckDir(filepath.Dir(l.path), os.Getuid(), 0o022, true); err != nil {
		return fmt.Errorf("audit log directory: %w", err)
	}
	return nil
}

// lockRegular refuses f unless it is a regular file, then flocks it and
// returns its stat as of after the lock.
func lockRegular(f *os.File, how int) (fs.FileInfo, error) {
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", f.Name())
	}
	if err := safefs.Lock(f, how); err != nil {
		return nil, fmt.Errorf("lock audit log: %w", err)
	}
	return f.Stat()
}

// seal chains e to prev (nil: start a chain), stamps it and hashes it.
func seal(e Entry, prev *Entry, now time.Time) (Entry, []byte, error) {
	e.Seq, e.PrevHash, e.Time = 1, Genesis, now
	if prev != nil {
		e.Seq, e.PrevHash = prev.Seq+1, prev.Hash
	}
	if err := e.check(); err != nil {
		return Entry{}, nil, err
	}
	e.Hash = e.sum()
	line := e.encode(true)
	if len(line) > MaxEntrySize {
		return Entry{}, nil, fmt.Errorf("the entry is %d bytes, over the %d-byte cap", len(line), MaxEntrySize)
	}
	return e, line, nil
}

// tail returns the log's last entry (nil if the log is empty), or why the
// last line can't be chained to. A valid line is at most MaxEntrySize bytes,
// so the last MaxEntrySize+2 bytes hold it, its newline and the one before.
func tail(f *os.File, size int64) (*Entry, string, error) {
	if size == 0 {
		return nil, "", nil
	}
	buf := make([]byte, min(size, MaxEntrySize+2))
	if _, err := f.ReadAt(buf, size-int64(len(buf))); err != nil {
		return nil, "", err
	}
	buf, ok := bytes.CutSuffix(buf, []byte{'\n'})
	if !ok {
		return nil, reasonCut, nil
	}
	e, err := ParseLine(buf[bytes.LastIndexByte(buf, '\n')+1:]) // too long if no newline was found
	if err != nil || e.Seq == math.MaxInt64 {                   // no seq can follow MaxInt64
		return nil, reasonInvalid, nil
	}
	return &e, "", nil
}

// Read returns the log's entries in file order, checking the chain as it
// goes. It holds a shared flock, so it never sees half an append. A missing
// log is empty. If the chain is broken the error is Breaks, and the entries
// are all lines that parse, before and after the breaks.
func (l *Log) Read() ([]Entry, error) {
	f, err := os.OpenFile(l.path, os.O_RDONLY|safefs.NoFollow|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open audit log: %w", err)
	}
	defer f.Close()
	if err := l.checkDir(); err != nil {
		return nil, err
	}
	if _, err := lockRegular(f, safefs.LockSh); err != nil {
		return nil, err
	}
	return read(f)
}

// Verify checks the whole log and returns the number of entries. Each
// segment, the file's start or a restart marker up to the next marker, must
// be a chain: every line a valid entry with a matching hash, the first with
// seq 1 and Genesis, each next one with seq+1 and the hash of the line
// before. The error is Breaks, listing every line that breaks this.
func (l *Log) Verify() (int, error) {
	entries, err := l.Read()
	return len(entries), err
}

func read(r io.Reader) ([]Entry, error) {
	br := bufio.NewReaderSize(r, MaxEntrySize+1)
	var (
		entries []Entry
		breaks  Breaks
		prev    *Entry // the entry on the line before; nil on line 1 or after a bad line
	)
	for n := 1; ; n++ {
		line, err := br.ReadSlice('\n')
		if err == io.EOF && len(line) == 0 {
			break
		}
		long := false
		for err == bufio.ErrBufferFull {
			long = true
			_, err = br.ReadSlice('\n')
		}
		if err != nil && err != io.EOF {
			return entries, fmt.Errorf("read audit log: %w", err)
		}
		var e Entry
		switch {
		case long:
			err = fmt.Errorf("longer than %d bytes", MaxEntrySize)
		case err == io.EOF:
			err = errors.New("no newline at the end: the line was " + reasonCut)
		default:
			e, err = ParseLine(line[:len(line)-1])
		}
		if err != nil {
			breaks = append(breaks, Break{Line: n, Reason: err.Error()})
			prev = nil
			continue
		}
		afterBad := n > 1 && prev == nil
		switch {
		case e.Event == ChainBroken && (e.Seq != 1 || e.PrevHash != Genesis):
			breaks = append(breaks, Break{Line: n, Reason: "a restart marker that does not start a chain"})
		case e.Event == ChainBroken && len(breaks) > 0 && breaks[len(breaks)-1].Line == n-1:
			breaks[len(breaks)-1].Marked = true // the marker explains the bad line before it
		case e.Event == ChainBroken:
			breaks = append(breaks, Break{Line: n, Reason: "the chain restarts here: " + e.Detail, Marked: true})
		case afterBad: // nothing to link to: the chain resumes from this line
		default:
			if reason := link(prev, e); reason != "" {
				breaks = append(breaks, Break{Line: n, Reason: reason})
			}
		}
		entries = append(entries, e)
		prev = &entries[len(entries)-1]
	}
	if len(breaks) > 0 {
		return entries, breaks
	}
	return entries, nil
}

// link checks that e follows prev, the entry on the line before (nil: e is
// on the first line).
func link(prev *Entry, e Entry) string {
	switch {
	case prev == nil && (e.Seq != 1 || e.PrevHash != Genesis):
		return "the first entry is not seq 1 chained to the genesis hash (lines deleted from the start?)"
	case prev != nil && e.Seq != prev.Seq+1:
		return fmt.Sprintf("seq %d follows seq %d (a line was deleted, reordered or inserted)", e.Seq, prev.Seq)
	case prev != nil && e.PrevHash != prev.Hash:
		return "prev_hash is not the hash of the line before (a line was replaced, reordered or inserted)"
	}
	return ""
}

// ParseLine parses one log line without its newline. It is strict: at most
// MaxEntrySize bytes, exactly the canonical encoding (see encode) of a
// well-formed entry, and a matching hash. Linking to the previous entry is
// Verify's job. Errors never quote the line.
func ParseLine(line []byte) (Entry, error) {
	if len(line) > MaxEntrySize {
		return Entry{}, fmt.Errorf("longer than %d bytes", MaxEntrySize)
	}
	var w struct {
		Seq           int64  `json:"seq"`
		Time          string `json:"time"`
		Event         Event  `json:"event"`
		Thread        string `json:"thread"`
		MsgID         string `json:"msg_id"`
		Path          string `json:"path"`
		ContentSHA256 string `json:"content_sha256"`
		Detail        string `json:"detail"`
		PrevHash      string `json:"prev_hash"`
		Hash          string `json:"hash"`
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return Entry{}, errors.New("not a JSON entry with the known fields")
	}
	t, err := time.Parse(time.RFC3339Nano, w.Time)
	if err != nil {
		return Entry{}, errors.New("time is malformed")
	}
	e := Entry{
		Seq: w.Seq, Time: t.UTC(), Event: w.Event, Thread: w.Thread, MsgID: w.MsgID, Path: w.Path,
		ContentSHA256: w.ContentSHA256, Detail: w.Detail, PrevHash: w.PrevHash, Hash: w.Hash,
	}
	switch err := e.check(); {
	case err != nil:
		return Entry{}, err
	case !hashRe.MatchString(e.Hash):
		return Entry{}, errors.New("hash is malformed")
	case !bytes.Equal(e.encode(true), line):
		return Entry{}, errors.New("not in canonical form (field order, spacing, escaping or time format)")
	case e.Hash != e.sum():
		return Entry{}, errors.New("the hash does not match the entry (the line was edited)")
	}
	return e, nil
}

// check validates every field but Hash.
func (e Entry) check() error {
	var bad string
	switch {
	case e.Seq < 1:
		bad = "seq"
	case !eventRe.MatchString(string(e.Event)):
		bad = "event"
	case e.Thread != "" && !message.ValidThreadID(e.Thread):
		bad = "thread"
	case e.MsgID != "" && !message.ValidID(e.MsgID):
		bad = "msg_id"
	case !printable(e.Path) || strings.HasPrefix(e.Path, "/"):
		bad = "path"
	case e.ContentSHA256 != "" && !hashRe.MatchString(e.ContentSHA256):
		bad = "content_sha256"
	case !printable(e.Detail):
		bad = "detail"
	case !hashRe.MatchString(e.PrevHash):
		bad = "prev_hash"
	default:
		return nil
	}
	return fmt.Errorf("%s is malformed", bad)
}

// printable reports whether s is printable ASCII, bytes 0x20 to 0x7e.
func printable(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// encode returns e's canonical encoding: a JSON object without whitespace,
// members in the order below, the optional ones left out when empty; time
// as RFC 3339 UTC with nanoseconds, trailing zeros trimmed; strings quoted
// with only '"' and '\' escaped (fields are printable ASCII, see Entry, and
// strconv.Quote leaves those as they are). Without the hash member it is
// what Hash is the SHA-256 of.
func (e Entry) encode(withHash bool) []byte {
	b := strconv.AppendInt([]byte(`{"seq":`), e.Seq, 10)
	str := func(key, v string) {
		b = append(b, `,"`+key+`":`...)
		b = strconv.AppendQuote(b, v)
	}
	str("time", e.Time.UTC().Format(time.RFC3339Nano))
	str("event", string(e.Event))
	for _, f := range [...]struct{ key, v string }{
		{"thread", e.Thread}, {"msg_id", e.MsgID}, {"path", e.Path},
		{"content_sha256", e.ContentSHA256}, {"detail", e.Detail},
	} {
		if f.v != "" {
			str(f.key, f.v)
		}
	}
	str("prev_hash", e.PrevHash)
	if withHash {
		str("hash", e.Hash)
	}
	return append(b, '}')
}

// sum returns the hex SHA-256 of e's encoding without its hash.
func (e Entry) sum() string {
	s := sha256.Sum256(e.encode(false))
	return hex.EncodeToString(s[:])
}
