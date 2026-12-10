// Package flow is the message flow between teammates (docs/design.md §1,
// §5, §6): Ask, Reply, Followup, Note and Close make local drafts; Approve
// is the gate, the only path from a draft to the hub; Thread, Inbox and
// Status read and check what the hub holds. Every hub message is hostile until checked: parsed strictly, signed
// by its sender's current member key, and written by someone who may.
package flow

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/drafts"
	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/registry"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// Flow is one person's view of the hub, synced by the caller.
type Flow struct {
	Hub    *hub.Git
	Reg    *registry.Registry
	Me     identity.Identity
	Drafts *drafts.Store
	Log    *audit.Log
	Data   string // the data directory, for the approve locks
}

// Msg is a hub message file as Thread checked it. Msg is zero unless Err is
// nil: an invalid message is never acted on. Sum is the file's SHA-256.
type Msg struct {
	Path string
	Msg  message.Message
	Err  error
	Sum  string
	id   string // the id the file claims if it parses, valid or not
}

// Outgoing is a draft at the gate: Bytes are what the user is shown and
// what Approve signs and pushes to Path. Acked, set by the caller, names
// each scanner flag the user acknowledged, as its rule id and line, never
// its value.
type Outgoing struct {
	Msg   message.Message
	Path  string
	Bytes []byte
	Acked []string
}

var (
	qLine = regexp.MustCompile(`(?m)^\*\*Q([0-9]+)\.\*\*`)
	aLine = regexp.MustCompile(`(?m)^\*\*A([0-9]+)\.\*\* \[(answered|not_found|by_human|needs_human)\]`)
)

// Ask drafts a request to slug from body, markdown with **Q<n>.** lines;
// ref is the asker's repo, if it is a project.
func (f *Flow) Ask(slug, body string, ref message.Ref, now time.Time) (message.Message, error) {
	return f.save(message.Message{ID: message.NewID(now), Thread: message.NewThreadID(), Kind: message.KindRequest,
		Seq: 1, Version: 1, From: f.Me.Handle, To: message.To{Project: slug}, Created: now, Ref: ref, Body: body})
}

// Reply drafts an answer from body, markdown with **A<n>.** [status] lines,
// to the latest request or follow-up of thread no valid answer replies to;
// refOf gives a project's ref on this machine.
func (f *Flow) Reply(thread, body string, now time.Time, refOf func(slug string) (message.Ref, error)) (message.Message, error) {
	m, valid, err := f.next(thread, message.KindAnswer, body, now)
	if m.InReplyTo = unanswered(valid).ID; err == nil && m.InReplyTo == "" {
		err = fmt.Errorf("thread %s has no request or follow-up on the hub that no answer replies to", thread)
	}
	if err == nil {
		m.Ref, err = refOf(m.To.Project)
	}
	if err != nil {
		return m, err
	}
	return f.save(m)
}

// unanswered is the latest request or follow-up of valid that no answer
// of valid replies to, the one an answer replies to; zero if none.
func unanswered(valid []message.Message) (q message.Message) {
	for _, x := range valid {
		answered := slices.ContainsFunc(valid, func(a message.Message) bool { return a.Kind == message.KindAnswer && a.InReplyTo == x.ID })
		if (x.Kind == message.KindRequest || x.Kind == message.KindFollowup) && !answered {
			q = x
		}
	}
	return q
}

// Asked returns the message of thread an answer of mine would reply to, as
// Reply picks it, if I own its project.
func (f *Flow) Asked(thread string) (message.Message, error) {
	_, msgs, err := f.Thread(thread)
	q := unanswered(checked(msgs))
	var owners []string
	if err == nil && q.ID == "" {
		err = fmt.Errorf("thread %s has no request or follow-up on the hub that no answer replies to", thread)
	}
	if err == nil {
		owners, err = f.owners(q.To.Project)
	}
	if err == nil && !slices.Contains(owners, f.Me.Handle) {
		err = fmt.Errorf("you (%s) are not an owner of %s", f.Me.Handle, q.To.Project)
	}
	return q, err
}

// Followup drafts a follow-up from body, markdown with **Q<n>.** lines
// numbered on from thread's last question, in reply to its latest valid
// answer; ref is the asker's repo, if it is a project.
func (f *Flow) Followup(thread, body string, ref message.Ref, now time.Time) (message.Message, error) {
	m, valid, err := f.next(thread, message.KindFollowup, body, now)
	for _, x := range valid {
		if x.Kind == message.KindAnswer {
			m.InReplyTo = x.ID
		}
	}
	if err == nil && m.InReplyTo == "" {
		err = fmt.Errorf("thread %s has no valid answer to follow up on", thread)
	}
	if err != nil {
		return m, err
	}
	m.Ref = ref
	return f.save(m)
}

// Note drafts a note, free text, in thread.
func (f *Flow) Note(thread, body string, now time.Time) (message.Message, error) {
	return f.plain(thread, message.KindNote, body, now)
}

// Close drafts the close of thread, with reason as its text.
func (f *Flow) Close(thread, reason string, now time.Time) (message.Message, error) {
	return f.plain(thread, message.KindClose, cmp.Or(strings.TrimSpace(reason), "Closed.")+"\n", now)
}

// FollowupTo is Followup for a caller that checked answer, the id of the
// thread's latest valid answer, on an earlier read: it refuses unless the
// answer the follow-up replies to, from the read that drafts it, is still
// answer, so one read decides both.
func (f *Flow) FollowupTo(thread, answer, body string, ref message.Ref, now time.Time) (message.Message, error) {
	m, valid, err := f.next(thread, message.KindFollowup, body, now)
	for _, x := range valid {
		if x.Kind == message.KindAnswer {
			m.InReplyTo = x.ID
		}
	}
	if err == nil && m.InReplyTo != answer {
		err = fmt.Errorf("the latest answer in thread %s is no longer the one checked, %s: a newer one arrived", thread, answer)
	}
	if err != nil {
		return m, err
	}
	m.Ref = ref
	return f.save(m)
}

func (f *Flow) plain(thread string, kind message.Kind, body string, now time.Time) (message.Message, error) {
	m, _, err := f.next(thread, kind, body, now)
	if err != nil {
		return m, err
	}
	return f.save(m)
}

// next starts my message of kind in thread, at its next seq on the hub,
// about its request's project. valid are the thread's valid messages.
func (f *Flow) next(thread string, kind message.Kind, body string, now time.Time) (message.Message, []message.Message, error) {
	if !message.ValidThreadID(thread) {
		return message.Message{}, nil, fmt.Errorf("%.20q is not a thread id", thread)
	}
	dir, msgs, err := f.Thread(thread)
	if err == nil && dir == "" {
		err = fmt.Errorf("thread %s has no valid request or document that opens it on the hub", thread)
	}
	seq := 0
	if err == nil {
		seq, err = f.nextSeq(dir)
	}
	if err != nil {
		return message.Message{}, nil, err
	}
	valid := checked(msgs)
	return message.Message{ID: message.NewID(now), Thread: thread, Kind: kind, Seq: seq, Version: 1, From: f.Me.Handle,
		To: message.To{Project: valid[0].To.Project}, Created: now, Body: body}, valid, nil
}

// checked are the messages of msgs that passed every check.
func checked(msgs []Msg) []message.Message {
	var out []message.Message
	for _, x := range msgs {
		if x.Err == nil {
			out = append(out, x.Msg)
		}
	}
	return out
}

// save numbers m, addresses it to its project's owners, checks it as
// Prepare does and saves it as a draft: at m's seq, or past it if another
// draft of mine in the thread holds it.
func (f *Flow) save(m message.Message) (message.Message, error) {
	err := numbered(&m)
	if err == nil {
		m.To.Owners, err = f.owners(m.To.Project)
	}
	if err == nil {
		if _, err = f.Prepare(m); errors.Is(err, ErrPending) {
			err = nil // the human finishes it before approve
		}
	}
	var ds []message.Message
	if err == nil && !m.Opens() {
		ds, err = f.Drafts.List()
	}
	if err != nil {
		return m, err
	}
	for slices.ContainsFunc(ds, func(d message.Message) bool { return d.Thread == m.Thread && d.Seq == m.Seq }) {
		m.Seq++
	}
	return m, f.Drafts.Save(m)
}

// Draft returns my one draft in thread.
func (f *Flow) Draft(thread string) (message.Message, error) { return f.DraftAt(thread, 0) }

// DraftAt returns my draft at seq in thread; seq 0 means my only one there.
func (f *Flow) DraftAt(thread string, seq int) (message.Message, error) {
	ds, err := f.Drafts.List()
	ds = slices.DeleteFunc(ds, func(m message.Message) bool { return m.Thread != thread || seq != 0 && m.Seq != seq })
	switch {
	case err != nil:
	case len(ds) == 0 && seq != 0:
		err = fmt.Errorf("you have no draft at seq %d in thread %s", seq, thread)
	case len(ds) == 0:
		err = fmt.Errorf("you have 0 drafts in thread %s (see 'rapt ask', 'reply', 'followup', 'note' and 'close')", thread)
	case len(ds) > 1:
		var s []string
		for _, d := range ds {
			s = append(s, fmt.Sprintf("seq %d (%s)", d.Seq, d.Kind))
		}
		err = fmt.Errorf("you have %d drafts in thread %s: %s; pick one with --seq", len(ds), thread, strings.Join(s, ", "))
	}
	if err != nil {
		return message.Message{}, err
	}
	return ds[0], nil
}

// Lock takes the approve lock of thread, an flock on
// <data>/locks/<thread>.lock, for as long as approve works on its draft: a
// second approve of the thread fails at once.
func (f *Flow) Lock(thread string) (unlock func(), err error) {
	unlock, err = f.lock(thread)
	if errors.Is(err, errBusy) {
		err = fmt.Errorf("another approve of %s is running; if you did not start it, something else is trying to send this draft. Nothing was sent", thread)
	}
	return unlock, err
}

// errBusy is lock's error when another holds the lock.
var errBusy = errors.New("the thread's approve lock is held")

// lock is Lock, failing with errBusy if another holds the lock.
func (f *Flow) lock(thread string) (unlock func(), err error) {
	dir := filepath.Join(f.Data, "locks")
	if !message.ValidThreadID(thread) {
		return nil, fmt.Errorf("%.20q is not a thread id", thread)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	l, err := os.OpenFile(filepath.Join(dir, thread+".lock"), os.O_RDWR|os.O_CREATE|safefs.NoFollow, 0o600)
	if err != nil {
		return nil, err
	}
	if err := safefs.Lock(l, safefs.LockEx|safefs.LockNB); err != nil {
		l.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = errBusy
		}
		return nil, err
	}
	return func() { l.Close() }, nil
}

// Edit makes edited, m's file as the user changed it, the draft. The front
// matter is rapt's and must be unchanged; the questions or answer statuses
// are read again from the new body.
func (f *Flow) Edit(m message.Message, edited []byte) (message.Message, error) {
	b, err := message.Render(m)
	if err != nil || bytes.Equal(b, edited) {
		return m, err
	}
	body, ok := bytes.CutPrefix(edited, b[:len(b)-len(m.Body)])
	if !ok {
		return m, errors.New("the front matter, between the --- lines, is rapt's: change only the text below it; the draft is unchanged")
	}
	m.Body = string(body)
	if err := numbered(&m); err != nil {
		return m, err
	}
	return m, f.Drafts.Save(m)
}

// Landed reports whether m, my draft, is on the hub already: its exact
// bytes at its path p, under my signature, as when the push of an earlier
// approve landed but its reply was lost. Then it audits message.pushed and
// deletes the draft: nothing is left to send.
func (f *Flow) Landed(ctx context.Context, m message.Message) (p string, ok bool, err error) {
	dir, _, err := f.Thread(m.Thread)
	if m.Opens() {
		dir = fmt.Sprintf("threads/%04d/%s", m.Created.Year(), m.Thread)
	}
	b, rerr := message.Render(m)
	if err = cmp.Or(err, rerr); err != nil || dir == "" {
		return "", false, err
	}
	p = dir + "/" + path.Base(message.LocationOf(0, m).Path())
	raw, err := f.Hub.Read(p)
	sig, serr := f.Hub.Read(p + ".sig")
	if err != nil || serr != nil || !bytes.Equal(raw, b) ||
		identity.Verify(f.Me.PublicKey(), f.Me.Handle, identity.Target{Hub: f.Hub.ID(), Path: p, Purpose: identity.Author}, raw, sig) != nil {
		return p, false, nil
	}
	commit, _ := f.Hub.Head(ctx)
	sum := sha256.Sum256(raw)
	e := audit.Entry{Event: audit.MessagePushed, Thread: m.Thread, MsgID: m.ID, Path: p, ContentSHA256: hex.EncodeToString(sum[:]),
		Detail: "found on the hub at commit " + commit + ": an earlier push landed, its reply was lost"}
	if _, err = f.Log.Append(e); err == nil {
		err = f.Drafts.Delete(m.Thread, m.Seq, m.Version)
	}
	return p, true, err
}

// Renumber moves m, my draft, to its thread's next free seq on the hub if
// it is not there, as when someone else wrote its seq first, and returns
// it as it now is. A draft of mine in the way moves past my last one. A
// move is audited draft.edited; moved bytes are new, to be shown again.
func (f *Flow) Renumber(m message.Message) (message.Message, error) {
	dir, _, err := f.Thread(m.Thread)
	if err != nil || dir == "" || m.Opens() {
		return m, err
	}
	next, err := f.nextSeq(dir)
	ds, lerr := f.Drafts.List()
	if err = cmp.Or(err, lerr); err != nil || next == m.Seq {
		return m, err
	}
	top := next
	for _, d := range ds {
		if d.Thread == m.Thread {
			top = max(top, d.Seq+1)
		}
	}
	for _, d := range ds {
		if d.Thread == m.Thread && d.Seq == next {
			if _, err := f.Drafts.Move(d, top); err != nil {
				return m, err
			}
		}
	}
	return f.Drafts.Move(m, next)
}

// Prepare checks that m, my draft, may go to the hub now, at the thread's
// next seq, and returns the exact bytes to show, sign and push. It refuses
// bytes that Printable would change, so what the user sees is what is
// signed.
func (f *Flow) Prepare(m message.Message) (Outgoing, error) {
	dir, msgs, err := f.Thread(m.Thread)
	next := 1
	if err == nil && dir != "" {
		next, err = f.nextSeq(dir)
	}
	switch {
	case err != nil:
	case m.From != f.Me.Handle:
		err = fmt.Errorf("the draft is from %s, not you", m.From)
	case m.Opens() && len(msgs) > 0:
		err = fmt.Errorf("thread %s is on the hub already", m.Thread)
	case m.Opens():
		dir = fmt.Sprintf("threads/%04d/%s", m.Created.Year(), m.Thread)
	case dir == "":
		err = fmt.Errorf("thread %s has no valid request or document that opens it on the hub", m.Thread)
	case m.Seq != next:
		err = fmt.Errorf("its seq %d is not the thread's next, %d", m.Seq, next)
	default:
		// The ids read checks: every file of the folder that parses.
		if i := slices.IndexFunc(msgs, func(x Msg) bool { return x.id == m.ID && path.Dir(x.Path) == dir }); i >= 0 {
			err = fmt.Errorf("its id %s is taken on the hub, by %s", m.ID, path.Base(msgs[i].Path))
		}
	}
	if err == nil {
		err = cmp.Or(f.member(), f.allowed(m, msgs), correction(m, checked(msgs)))
	}
	b, rerr := message.Render(m)
	if err = cmp.Or(err, rerr); err != nil {
		return Outgoing{}, fmt.Errorf("the draft may not be sent: %w", err)
	}
	if p := Printable(string(b)); p != string(b) {
		i := 0
		for p[i] == b[i] {
			i++
		}
		r, _ := utf8.DecodeRune(b[i:])
		return Outgoing{}, fmt.Errorf("line %d holds %U, which a terminal does not show as written (an invisible character, or a space or tab that ends a line): remove it", bytes.Count(b[:i], []byte("\n"))+1, r)
	}
	if err := f.Unfinished(m); err != nil {
		return Outgoing{}, fmt.Errorf("the draft may not be sent yet: %w", err)
	}
	return Outgoing{Msg: m, Path: dir + "/" + path.Base(message.LocationOf(0, m).Path()), Bytes: b}, nil
}

// Approve is the gate's last step: once the user, shown o.Bytes on their
// terminal, typed its thread id, and if the draft still renders to o.Bytes,
// it signs exactly those bytes, audits flag.acknowledged for each of
// o.Acked and message.approved, naming how many and the SHA-256 of their
// list, pushes the message and its .sig, audits message.pushed and deletes
// the draft. sent reports
// whether the message reached the hub; err after that is only a warning.
// Before it, the draft stays.
func (f *Flow) Approve(ctx context.Context, o Outgoing, typed string) (sent bool, commit string, err error) {
	if typed != o.Msg.Thread {
		return false, "", fmt.Errorf("you typed %.20q, not %s: nothing was sent and the draft is kept", typed, o.Msg.Thread)
	}
	cur, err := f.Drafts.Load(o.Msg.Thread, o.Msg.Seq, o.Msg.Version)
	b, rerr := message.Render(cur)
	if err = cmp.Or(err, rerr); err != nil || !bytes.Equal(b, o.Bytes) {
		return false, "", fmt.Errorf("the draft changed while you read it, so nothing was sent; run approve again to read it as it is now (%v)", err)
	}
	sig, err := f.Me.Sign(identity.Target{Hub: f.Hub.ID(), Path: o.Path, Purpose: identity.Author}, o.Bytes)
	if err != nil {
		return false, "", err
	}
	sum := sha256.Sum256(o.Bytes)
	e := audit.Entry{Event: audit.FlagAcknowledged, Thread: o.Msg.Thread, MsgID: o.Msg.ID, Path: o.Path, ContentSHA256: hex.EncodeToString(sum[:])}
	for _, a := range o.Acked {
		e.Detail = a
		if _, err := f.Log.Append(e); err != nil {
			return false, "", err
		}
	}
	e.Event, e.Detail = audit.MessageApproved, ""
	if len(o.Acked) > 0 {
		e.Detail = fmt.Sprintf("scanner flags acknowledged: %d, list sha256 %x", len(o.Acked), sha256.Sum256([]byte(strings.Join(o.Acked, "\n"))))
	}
	if _, err := f.Log.Append(e); err != nil {
		return false, "", err
	}
	err = f.Hub.AddMessage(ctx, map[string][]byte{o.Path: o.Bytes, o.Path + ".sig": sig},
		fmt.Sprintf("%s: %s %d from %s", o.Msg.Thread, o.Msg.Kind, o.Msg.Seq, o.Msg.From))
	if errors.Is(err, hub.ErrPathTaken) {
		return false, "", fmt.Errorf("%w: someone else wrote seq %d of the thread first; nothing was sent and the draft is kept", err, o.Msg.Seq)
	} else if err != nil {
		return false, "", err
	}
	commit, err = f.Hub.Head(ctx)
	if err == nil {
		e.Event, e.Detail = audit.MessagePushed, "hub commit "+commit
		_, err = f.Log.Append(e)
	}
	if err == nil {
		err = f.Drafts.Delete(o.Msg.Thread, o.Msg.Seq, o.Msg.Version)
	}
	return true, commit, err
}

// Thread reads thread's year folders, threads/<year>/<thread>, and checks
// each message (see check). The thread lives in the folder whose
// 001-request.v1.md or 001-document.v1.md (opener) the hub's history added
// first, never one picked by the year in its name; dir is that folder if
// the message that opens it is valid, else "".
// msgs are that folder's messages in (seq, version) order, then the files
// of every other folder with the thread's id, listed invalid.
func (f *Flow) Thread(thread string) (dir string, msgs []Msg, err error) {
	dirs, err := f.holding(thread)
	if err != nil {
		return "", nil, err
	}
	p, err := f.load(dirs)
	if err != nil {
		return "", nil, err
	}
	return p.thread(thread, dirs)
}

// years returns the year folders a thread can be in, threads/<yyyy>: a
// message path's year has four digits. One git call, read as it comes
// (hub.Git.ListDirs), so no other names a pusher adds under threads/ can
// make it fail.
func (f *Flow) years() ([]string, error) {
	return f.Hub.ListDirs("threads", func(y string) bool { return len(y) == 4 && strings.Trim(y, "0123456789") == "" })
}

// holding returns thread's year folders: one cat-file --batch-check of its
// path in each year (hub.Git.Trees), never reading a year folder, so no
// year's size affects another thread.
func (f *Flow) holding(thread string) ([]string, error) {
	years, err := f.years()
	if err != nil {
		return nil, err
	}
	paths := make([]string, len(years))
	for i, y := range years {
		paths[i] = y + "/" + thread
	}
	sizes, err := f.Hub.Trees(paths)
	var dirs []string
	for i, p := range paths {
		if err == nil && sizes[i] >= 0 {
			dirs = append(dirs, p)
		}
	}
	return dirs, err
}

// folders maps each thread id to the year folders holding it, reading each
// year folder on its own budget (hub.Git.SubdirsCounted) and never below
// threads/<year>/<thread>. Only folders named as thread ids count toward a
// year's cap, so no number of files or other folders a pusher adds hides a
// year's threads; those other folders are read and listed invalid as any.
// A year folder too large to read is in invalid, and the rest goes on.
func (f *Flow) folders() (byID map[string][]string, invalid []Msg, err error) {
	years, err := f.years()
	if err != nil {
		return nil, nil, err
	}
	dirs, tooLarge, err := f.Hub.SubdirsCounted(years, func(string) bool { return true }, message.ValidThreadID)
	byID = map[string][]string{}
	for _, d := range dirs {
		if parts := strings.Split(d, "/"); len(parts) == 3 {
			byID[parts[2]] = append(byID[parts[2]], d)
		}
	}
	for _, y := range tooLarge {
		invalid = append(invalid, Msg{Path: y, Err: fmt.Errorf("year folder %s is too large to read", y)})
	}
	return byID, invalid, err
}

// thread reads the folders dirs of thread. Only its home folder must be
// readable: another that can't be read is listed invalid. Home is still
// the folder whose request the hub added first, readable or not, so no
// later folder takes the thread over by making the home unreadable.
func (p *pass) thread(thread string, dirs []string) (dir string, msgs []Msg, err error) {
	byDir, bad := map[string][]Msg{}, map[string]error{}
	var folders, requests []string
	for _, d := range dirs {
		ms, err := p.read(d)
		if err == nil && len(ms) == 0 {
			continue
		}
		folders, byDir[d], bad[d] = append(folders, d), ms, err
		for _, r := range opener(d) {
			if hub.CheckPath(r) == nil {
				requests = append(requests, r)
			}
		}
	}
	home := ""
	if len(folders) == 1 {
		home = folders[0]
	} else if len(folders) > 1 && len(requests) > 0 {
		first, err := p.order(requests)
		if err != nil {
			return "", nil, err
		}
		if len(first) > 0 {
			home = path.Dir(first[0])
		}
	}
	if bad[home] != nil {
		return "", nil, bad[home]
	}
	var others []Msg
	for _, d := range folders {
		if d == home {
			msgs = byDir[d]
			if slices.ContainsFunc(msgs, func(m Msg) bool { return m.Err == nil && slices.Contains(opener(d), m.Path) }) {
				dir = d
			}
			continue
		}
		if bad[d] != nil {
			others = append(others, Msg{Path: d, Err: fmt.Errorf("this folder of thread %s can't be read: %w", thread, bad[d])})
		}
		for _, m := range byDir[d] {
			if home != "" {
				m.Msg, m.Err = message.Message{}, fmt.Errorf("thread %s started in %s/ first", thread, path.Dir(home))
			}
			others = append(others, m)
		}
	}
	return dir, append(msgs, others...), nil
}

// opener is the paths of the messages that may open a thread in dir: its
// request or its document at seq 1.
func opener(dir string) []string {
	return []string{dir + "/001-request.v1.md", dir + "/001-document.v1.md"}
}

// pass reads thread folders for one lookup or listing: each folder's names
// and the bytes of its message files and their signatures come from a
// few batched git calls (hub.Git.Folders and Blobs), however many files
// and folders there are, and which of several paths the hub added first
// from one walk of the history, made only if a pass needs it.
type pass struct {
	f       *Flow
	folders map[string]folder
	ranks   map[string]int // path: its place in the hub's history; nil until needed
}

// folder is one thread folder as a pass read it: every name in it,
// whatever its mode (as hub.Git.Names lists them), and the files read, by
// name. err: it can't be read.
type folder struct {
	names []string
	files map[string]hub.File
	err   error
}

// load reads dirs, thread folders, for a pass.
func (f *Flow) load(dirs []string) (*pass, error) {
	p := &pass{f: f, folders: map[string]folder{}}
	found, tooLarge, err := f.Hub.Folders(dirs, func(hub.Entry) bool { return true })
	if err != nil {
		return nil, err
	}
	for _, d := range tooLarge {
		p.folders[d] = folder{err: fmt.Errorf("list hub directory %s: more than %d entries, or over %d bytes: %w", d, hub.MaxEntries(), hub.MaxOutput(), hub.ErrTooLarge)}
	}
	byOID := map[string][]string{} // oid: dir/name
	for _, d := range dirs {
		ents, ok := found[d]
		if !ok {
			continue
		}
		fo := folder{files: map[string]hub.File{}}
		for _, e := range ents {
			fo.names = append(fo.names, e.Name)
		}
		for _, e := range ents {
			if _, err := message.ParsePath(d + "/" + strings.TrimSuffix(e.Name, ".sig")); err != nil {
				continue // no message or its signature: never read
			} else if e.Regular() {
				byOID[e.OID] = append(byOID[e.OID], d+"/"+e.Name)
			} else {
				fo.files[e.Name] = hub.File{Err: hub.ErrNotRegular}
			}
		}
		p.folders[d] = fo
	}
	blobs, err := f.Hub.Blobs(slices.Collect(maps.Keys(byOID)), hub.MaxFileSize)
	if err != nil {
		return nil, err
	}
	for oid, paths := range byOID {
		for _, full := range paths {
			p.folders[path.Dir(full)].files[path.Base(full)] = blobs[oid]
		}
	}
	return p, nil
}

// file is the hub file at full path in a folder of p, as Read returns it.
func (p *pass) file(full string) ([]byte, error) {
	fo := p.folders[path.Dir(full)]
	file, ok := fo.files[path.Base(full)]
	if !ok {
		file.Err = fs.ErrNotExist
	}
	if file.Err != nil {
		return nil, fmt.Errorf("read hub file %s: %w", full, file.Err)
	}
	return file.Data, nil
}

// order returns those of paths the hub has, in the order its history added
// them, oldest first (hub.Git.FirstAdded). The first time a pass needs it,
// one walk of the history ranks every message path of its folders.
func (p *pass) order(paths []string) ([]string, error) {
	if p.ranks == nil {
		want := map[string]bool{}
		for d, fo := range p.folders {
			for _, n := range fo.names {
				if _, err := message.ParsePath(d + "/" + n); err == nil {
					want[d+"/"+n] = true
				}
			}
		}
		for _, q := range paths {
			want[q] = true
		}
		order, err := p.f.Hub.AddedOrder("threads", func(q string) bool { return want[q] })
		if err != nil {
			return nil, err
		}
		p.ranks = make(map[string]int, len(order))
		for i, q := range order {
			p.ranks[q] = i
		}
	}
	var out []string
	for _, q := range paths {
		if _, ok := p.ranks[q]; ok && !slices.Contains(out, q) {
			out = append(out, q)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return cmp.Compare(p.ranks[a], p.ranks[b]) })
	return out, nil
}

// read checks the message files in dir, every name but a .sig, in (seq,
// version) order, never name order: %03d stops padding at 1000. Names
// that are no message path come last, listed invalid unread. A file is
// invalid unread if its seq comes after one no name of dir claims, or if a
// file with its seq and version, or with its id, is one the hub's history
// added first.
func (p *pass) read(dir string) ([]Msg, error) {
	fo, ok := p.folders[dir]
	if !ok {
		return nil, nil
	} else if fo.err != nil {
		return nil, fo.err
	}
	names := fo.names
	free, slots := claims(dir, names)
	unfit, err := p.unfit(dir, slots)
	if err != nil {
		return nil, err
	}
	var out []Msg
	raws, idOf, ids := map[string][]byte{}, map[string]string{}, map[string][]string{}
	for _, n := range names {
		if strings.HasSuffix(n, ".sig") || strings.HasSuffix(n, ".sig.d") {
			continue
		}
		m := Msg{Path: dir + "/" + n}
		l, perr := message.ParsePath(m.Path)
		won, ferr := first(p, slots, [2]int{l.Seq, l.Version})
		switch {
		case ferr != nil:
			return nil, ferr
		case perr != nil:
			m.Err = perr // not even a message's name: never read
		case l.Seq > free:
			m.Err = fmt.Errorf("its seq %d comes after seq %d, which no file of the thread holds", l.Seq, free)
		case unfit[m.Path] != nil:
			m.Err = unfit[m.Path]
		case won != m.Path:
			m.Err = fmt.Errorf("its seq %d is %s's, which the hub added first", l.Seq, path.Base(won))
		default:
			raw, rerr := p.file(m.Path)
			if m.Err = rerr; rerr == nil {
				sum := sha256.Sum256(raw)
				m.Sum, raws[m.Path] = hex.EncodeToString(sum[:]), raw
				if pm, err := message.ParseFile(m.Path, raw); err == nil {
					m.id, idOf[m.Path], ids[pm.ID] = pm.ID, pm.ID, append(ids[pm.ID], m.Path)
				}
			}
		}
		out = append(out, m)
	}
	slices.SortStableFunc(out, func(a, b Msg) int {
		key := func(p string) (int, int) {
			if l, err := message.ParsePath(p); err == nil {
				return l.Seq, l.Version
			}
			return math.MaxInt, 0
		}
		sa, va := key(a.Path)
		sb, vb := key(b.Path)
		return cmp.Or(cmp.Compare(sa, sb), cmp.Compare(va, vb))
	})
	for i, m := range out {
		won, ferr := first(p, ids, idOf[m.Path])
		switch {
		case ferr != nil:
			return nil, ferr
		case m.Err != nil:
		case won != "" && won != m.Path:
			m.Err = fmt.Errorf("its id %s is %s's, which the hub added first", idOf[m.Path], path.Base(won))
		default:
			sig, serr := p.file(m.Path + ".sig")
			m.Msg, m.Err = p.f.check(m.Path, raws[m.Path], sig, serr, out[:i])
		}
		if m.Err != nil {
			m.Msg = message.Message{}
		}
		out[i] = m
	}
	return out, nil
}

// unfit takes out of slots, dir's message files by seq and version (claims),
// each file whose kind can't be at its place in the thread, so it never
// takes that place from one that can, as when a member pushes a document
// into a thread of questions, at the seq an older rapt, which can't see
// it, then answers at. It returns why each can't. At seq 1: a request or
// a document; after it, never a request, no document in a thread a
// request opened, no answer or follow-up in one a document opened, and a
// document only if it parses and replies to a document that parses and
// holds a lower seq. The thread's opener is the seq 1 file the hub added first
// of those that can be there. A kind this rapt does not know is in no
// slot already (claims).
func (p *pass) unfit(dir string, slots map[[2]int][]string) (map[string]error, error) {
	why := map[string]error{}
	parsed := func(q string) (message.Message, bool) {
		raw, err := p.file(q)
		if err != nil {
			return message.Message{}, false
		}
		m, err := message.ParseFile(q, raw)
		return m, err == nil
	}
	keep := func(k [2]int, fits func(q string, l message.Location) error) {
		var in []string
		for _, q := range slots[k] {
			l, _ := message.ParsePath(q)
			if err := fits(q, l); err != nil {
				why[q] = err
			} else {
				in = append(in, q)
			}
		}
		slots[k] = in
	}
	for k := range slots {
		if k[0] == 1 {
			keep(k, func(_ string, l message.Location) error {
				if l.Kind != message.KindRequest && l.Kind != message.KindDocument {
					return fmt.Errorf("%s can't open a thread: seq 1 is a request or a document", l.Kind.A())
				}
				return nil
			})
		}
	}
	opener := message.Kind("")
	if won, err := first(p, slots, [2]int{1, 1}); err != nil {
		return nil, err
	} else if won != "" {
		l, _ := message.ParsePath(won)
		opener = l.Kind
	}
	docs := map[string]int{} // the documents that won their place and parse: their seq by id
	fits := fit(opener, docs, parsed)
	keys := slices.SortedFunc(maps.Keys(slots), func(a, b [2]int) int { return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1])) })
	for _, k := range keys {
		if k[0] > 1 {
			keep(k, fits)
		}
		won, err := first(p, slots, k)
		if err != nil {
			return nil, err
		}
		if l, _ := message.ParsePath(won); won != "" && l.Kind == message.KindDocument {
			if m, ok := parsed(won); ok {
				docs[m.ID] = k[0]
			}
		}
	}
	return why, nil
}

// fit is the rule unfit applies after seq 1, in a thread opener opened,
// docs the documents before it: nil if q, at l, may be there.
func fit(opener message.Kind, docs map[string]int, parsed func(string) (message.Message, bool)) func(q string, l message.Location) error {
	return func(q string, l message.Location) error {
		switch {
		case l.Kind == message.KindRequest:
			return errors.New("a request can only open a thread, at seq 1")
		case opener == message.KindRequest && l.Kind == message.KindDocument,
			opener == message.KindDocument && (l.Kind == message.KindAnswer || l.Kind == message.KindFollowup):
			return fmt.Errorf("%s does not belong in a thread %s opened", l.Kind.A(), opener.A())
		case l.Kind == message.KindDocument:
			m, ok := parsed(q)
			if s, to := docs[m.InReplyTo]; !ok || !to || s >= l.Seq {
				return errors.New("a document after seq 1 must reply to an earlier document of the thread")
			}
		}
		return nil
	}
}

// first is the one of byKey[k] the hub's history added first, "" if none;
// the answer is kept in byKey.
func first[K comparable](p *pass, byKey map[K][]string, k K) (string, error) {
	ps := byKey[k]
	if len(ps) > 1 {
		order, err := p.order(ps)
		if err != nil {
			return "", err
		}
		if len(order) > 0 {
			ps = order[:1]
			byKey[k] = ps
		}
	}
	if len(ps) == 0 {
		return "", nil
	}
	return ps[0], nil
}

// check checks one message file: a strict parse, the author signature of its
// sender with their current member key (sig, or serr if it can't be read),
// and allowed.
func (f *Flow) check(p string, raw, sig []byte, serr error, before []Msg) (message.Message, error) {
	m, err := message.ParseFile(p, raw)
	if err != nil {
		return m, err
	}
	key, ok, err := f.Reg.Member(m.From)
	if err == nil && !ok {
		err = fmt.Errorf("its sender %s is not a member", m.From)
	}
	if err = cmp.Or(err, serr); err == nil {
		err = identity.Verify(key, m.From, identity.Target{Hub: f.Hub.ID(), Path: p, Purpose: identity.Author}, raw, sig)
	}
	if err != nil {
		return m, err
	}
	return m, f.allowed(m, before)
}

// allowed checks that m's sender may write it after before, the messages
// of the thread so far, of which only the valid ones count (read and
// Prepare keep ids unique). Until corrections, no message has a version
// above 1. A thread has one request, at seq 1, asking from Q1, or one
// document there, from someone who may ask the project. A thread a
// document opened holds documents, notes and a close, each document after
// the first the opener's or an owner's, replying to a valid document of
// the thread; one a request opened holds no document. Every later message is about the request's
// project and comes before any close. An answer is an owner's, about the
// project's code (its ref), replying to a request or follow-up and
// answering only its questions. A follow-up is the requester's, replying to an
// answer, its questions numbered on from the thread's last. A note or close
// is the requester's or an owner's. in_reply_to names a valid message.
func (f *Flow) allowed(m message.Message, before []Msg) error {
	valid := checked(before)
	find := func(fn func(message.Message) bool) int { return slices.IndexFunc(valid, fn) }
	if m.Version > 1 {
		return errors.New("corrections are not supported yet: no message has a version above 1")
	}
	if m.Opens() != (m.Seq == 1) {
		return errors.New("a thread has one request, or one document that opens it, at seq 1")
	}
	if m.Opens() {
		if m.Kind == message.KindRequest && m.Questions[0] != 1 {
			return fmt.Errorf("its questions start at Q%d, not Q1", m.Questions[0])
		}
		if ok, why, err := f.Reg.CanAsk(m.From, m.To.Project); !ok {
			return cmp.Or(err, errors.New(why))
		}
		return nil
	}
	if len(valid) == 0 || !valid[0].Opens() {
		return errors.New("the thread has no valid request or document that opens it before it")
	}
	documents := valid[0].Kind == message.KindDocument
	if (m.Kind == message.KindDocument) != documents && m.Kind != message.KindNote && m.Kind != message.KindClose {
		return fmt.Errorf("%s does not belong in a thread %s opened", m.Kind.A(), valid[0].Kind.A())
	}
	req, asked := valid[0], 0
	for _, x := range valid {
		if x.Kind == message.KindClose {
			return fmt.Errorf("the thread was closed at seq %d", x.Seq)
		}
		if n := len(x.Questions); n > 0 {
			asked = max(asked, x.Questions[n-1])
		}
	}
	owners, err := f.owners(req.To.Project)
	if err != nil {
		return err
	}
	var to message.Message // what m replies to
	if i := find(func(x message.Message) bool { return x.ID == m.InReplyTo }); i >= 0 {
		to = valid[i]
	} else if m.InReplyTo != "" {
		return errors.New("it replies to no valid earlier message of the thread")
	}
	owner, requester := slices.Contains(owners, m.From), m.From == req.From
	switch {
	case m.To.Project != req.To.Project:
		return fmt.Errorf("it is about %s, its thread about %s", m.To.Project, req.To.Project)
	case m.Kind == message.KindAnswer && !owner:
		return fmt.Errorf("%s is not an owner of %s", m.From, m.To.Project)
	case m.Kind == message.KindAnswer && m.Ref.Project != m.To.Project:
		return fmt.Errorf("its ref is %s's code, not %s's", m.Ref.Project, m.To.Project)
	case m.Kind == message.KindAnswer && to.Kind != message.KindRequest && to.Kind != message.KindFollowup:
		return errors.New("it does not reply to a valid request or follow-up of the thread")
	case m.Kind == message.KindFollowup && !requester:
		return fmt.Errorf("only the thread's requester, %s, may follow up", req.From)
	case m.Kind == message.KindFollowup && to.Kind != message.KindAnswer:
		return errors.New("it does not reply to a valid answer of the thread")
	case m.Kind == message.KindFollowup && m.Questions[0] != asked+1:
		return fmt.Errorf("its questions start at Q%d, not at the thread's next, Q%d", m.Questions[0], asked+1)
	case m.Kind == message.KindDocument && to.Kind != message.KindDocument:
		return errors.New("it does not reply to a valid document of the thread")
	case !owner && !requester:
		return fmt.Errorf("%s is neither the thread's requester nor an owner of %s", m.From, m.To.Project)
	}
	for q := range m.Answers {
		if !slices.Contains(to.Questions, q) {
			return fmt.Errorf("it answers Q%d, which the message it replies to does not ask", q)
		}
	}
	return nil
}

// Status computes the hub-visible state of thread, or with thread "" of
// each thread I asked in or own the project of, from its valid messages.
// Without a thread, one with no valid request is left out, and one that
// can't be read or whose state can't be computed is listed invalid, so it
// never stops the rest.
func (f *Flow) Status(thread string) (threads []message.Thread, invalid []Msg, err error) {
	var byID map[string][]string
	if thread != "" {
		byID = map[string][]string{thread: nil}
		byID[thread], err = f.holding(thread)
	} else {
		byID, invalid, err = f.folders()
	}
	ids := slices.Sorted(maps.Keys(byID))
	var p *pass
	for i, id := range ids {
		if err == nil && i%passThreads == 0 {
			p, err = f.load(passDirs(byID, ids[i:min(len(ids), i+passThreads)]))
		}
		if err != nil {
			return nil, nil, err
		}
		dir, msgs, terr := p.thread(id, byID[id])
		var t message.Thread
		if terr == nil && dir != "" {
			valid := checked(msgs)
			owners, _ := f.owners(valid[0].To.Project)
			if thread == "" && valid[0].From != f.Me.Handle && !slices.Contains(owners, f.Me.Handle) {
				continue
			}
			t, terr = state(valid)
		}
		switch {
		case thread != "" && (terr != nil || dir == ""):
			return nil, nil, cmp.Or(terr, fmt.Errorf("thread %s has no valid request or document that opens it on the hub", thread))
		case terr != nil:
			invalid = append(invalid, Msg{Path: cmp.Or(dir, fmt.Sprintf("threads/*/%.64s", id)), Err: terr})
		case dir != "":
			threads = append(threads, t)
		}
	}
	return threads, invalid, err
}

// passThreads is how many threads a listing reads in one pass, so it holds
// only so many threads' files at once.
const passThreads = 256

// passDirs is the folders of the threads ids.
func passDirs(byID map[string][]string, ids []string) []string {
	var dirs []string
	for _, id := range ids {
		dirs = append(dirs, byID[id]...)
	}
	return dirs
}

// state is message.NewThread over valid, a thread's valid messages, whose
// seqs skip those of invalid files: NewThread sees them numbered 1, 2, …,
// and the thread's messages get their seqs back.
func state(valid []message.Message) (message.Thread, error) {
	slices.SortStableFunc(valid, func(a, b message.Message) int {
		return cmp.Or(cmp.Compare(a.Seq, b.Seq), cmp.Compare(a.Version, b.Version))
	})
	var ms []message.Message
	var seqs []int
	for _, m := range valid {
		if len(seqs) == 0 || seqs[len(seqs)-1] != m.Seq {
			seqs = append(seqs, m.Seq)
		}
		m.Seq = len(seqs)
		ms = append(ms, m)
	}
	t, err := message.NewThread(ms)
	for i := range t.Messages {
		t.Messages[i].Seq = seqs[i]
	}
	return t, err
}

// Inbox lists the valid requests and follow-ups to projects I own that I
// have not answered, in threads not closed, the valid answers to threads
// whose request is mine, and every invalid message; a thread that can't be
// read at all is listed invalid too, so it never stops the rest. It audits
// request.received and answer.received once per hub path and content, and
// document.received for each valid document someone else wrote in a thread
// of documents I opened or whose project I own. documents are those of
// them that are their thread's latest document, in threads not closed:
// waiting for me.
func (f *Flow) Inbox() (requests, answers, documents, invalid []Msg, err error) {
	entries, err := f.Log.Read()
	if errors.As(err, new(audit.Breaks)) {
		err = nil // a broken chain still names the messages it logged
	}
	byID, invalid, lerr := f.folders()
	if err = cmp.Or(err, lerr); err != nil {
		return nil, nil, nil, nil, err
	}
	seen := map[string]bool{}
	for _, e := range entries {
		seen[string(e.Event)+" "+e.Path+" "+e.ContentSHA256] = true
	}
	ids := slices.Sorted(maps.Keys(byID))
	var p *pass
	for i, id := range ids {
		if i%passThreads == 0 {
			if p, err = f.load(passDirs(byID, ids[i:min(len(ids), i+passThreads)])); err != nil {
				return nil, nil, nil, nil, err
			}
		}
		dir, msgs, err := p.thread(id, byID[id])
		if err != nil {
			invalid = append(invalid, Msg{Path: fmt.Sprintf("threads/*/%.64s", id), Err: err})
			continue
		}
		valid := checked(msgs)
		closed := slices.ContainsFunc(valid, func(x message.Message) bool { return x.Kind == message.KindClose })
		latest := latestDocument(valid) // a thread of documents' latest document
		mine := func(kind message.Kind, p string) bool {
			return slices.ContainsFunc(msgs, func(x Msg) bool {
				return x.Err == nil && x.Msg.Kind == kind && x.Msg.From == f.Me.Handle && (p == "" || x.Path == p)
			})
		}
		for _, m := range msgs {
			var ev audit.Event
			answered := slices.ContainsFunc(valid, func(x message.Message) bool {
				return x.Kind == message.KindAnswer && x.From == f.Me.Handle && x.InReplyTo == m.Msg.ID
			})
			switch owners, _ := f.owners(m.Msg.To.Project); {
			case m.Err != nil:
				invalid = append(invalid, m)
			case (m.Msg.Kind == message.KindRequest || m.Msg.Kind == message.KindFollowup) && slices.Contains(owners, f.Me.Handle) && !answered && !closed:
				requests, ev = append(requests, m), audit.RequestReceived
			case m.Msg.Kind == message.KindAnswer && mine(message.KindRequest, dir+"/001-request.v1.md"):
				answers, ev = append(answers, m), audit.AnswerReceived
			case m.Msg.Kind == message.KindDocument && m.Msg.From != f.Me.Handle && len(valid) > 0 && valid[0].Kind == message.KindDocument &&
				(valid[0].From == f.Me.Handle || slices.Contains(owners, f.Me.Handle)):
				if ev = audit.DocumentReceived; m.Msg.ID == latest && !closed {
					documents = append(documents, m)
				}
			}
			if key := string(ev) + " " + m.Path + " " + m.Sum; ev != "" && !seen[key] {
				e := audit.Entry{Event: ev, Thread: m.Msg.Thread, MsgID: m.Msg.ID, Path: m.Path, ContentSHA256: m.Sum, Detail: "from " + m.Msg.From + ", signature checked"}
				if _, err := f.Log.Append(e); err != nil {
					return nil, nil, nil, nil, err
				}
				seen[key] = true
			}
		}
	}
	return requests, answers, documents, invalid, nil
}

// nextSeq is the first seq no name in dir claims, valid or not, so a junk
// file can't hold the seq a reply takes, nor a far one make a gap.
func (f *Flow) nextSeq(dir string) (int, error) {
	names, err := f.Hub.Names(dir)
	free, _ := claims(dir, names)
	return free, err
}

// claims reads names, every entry of dir whatever its mode (hub.Names, the
// names hub.commit counts): free is the first seq none claims, a message
// file or its .sig, valid or not, of a kind a newer rapt wrote too, and
// slots its message files by seq and version.
func claims(dir string, names []string) (free int, slots map[[2]int][]string) {
	seqs, slots := map[int]bool{}, map[[2]int][]string{}
	for _, n := range names {
		if l, err := message.ParsePath(dir + "/" + n); err == nil {
			slots[[2]int{l.Seq, l.Version}] = append(slots[[2]int{l.Seq, l.Version}], dir+"/"+n)
		}
		if l, err := message.ParsePath(dir + "/" + strings.TrimSuffix(strings.TrimSuffix(n, ".d"), ".sig")); err == nil || errors.Is(err, message.ErrNewer) {
			seqs[l.Seq] = true
		}
	}
	for free = 1; seqs[free]; free++ {
	}
	return free, slots
}

// member checks that I am a member and sign with my current member key.
func (f *Flow) member() error {
	k, ok, err := f.Reg.Member(f.Me.Handle)
	if err == nil && (!ok || k != f.Me.PublicKey()) {
		err = fmt.Errorf("you (%s) are not an approved member of this hub with the key you sign with", f.Me.Handle)
	}
	return err
}

// owners are slug's owners on its current card.
func (f *Flow) owners(slug string) ([]string, error) {
	p, err := f.Reg.Project(slug)
	if err == nil && p.Current == nil {
		err = fmt.Errorf("project %.50q has no current card", slug)
	}
	if err != nil {
		return nil, err
	}
	return p.Current.Card.Owners, nil
}

// numbered sets the questions of a request or follow-up from its body's
// **Q<n>.** lines, from Q1 for a request and on from the first for a
// follow-up, or an answer's statuses from its **A<n>.** [status] lines.
func numbered(m *message.Message) error {
	re, want := qLine, "**Q<n>.** line"
	switch m.Kind {
	case message.KindAnswer:
		re, want = aLine, "**A<n>.** [answered|not_found|by_human] line"
	case message.KindNote, message.KindClose, message.KindDocument:
		return nil
	}
	found := re.FindAllStringSubmatch(m.Body, -1)
	if len(found) == 0 {
		return fmt.Errorf("the text has no %s", want)
	}
	m.Questions, m.Answers = nil, nil
	first := 1
	if m.Kind == message.KindFollowup {
		first, _ = strconv.Atoi(found[0][1])
	}
	for i, sm := range found {
		n, _ := strconv.Atoi(sm[1])
		switch _, dup := m.Answers[n]; {
		case m.Kind != message.KindAnswer && sm[1] != strconv.Itoa(first+i):
			return fmt.Errorf("question %d is **Q%s.**: number them **Q%d.**, **Q%d.**, … in order", i+1, sm[1], first, first+1)
		case m.Kind != message.KindAnswer:
			m.Questions = append(m.Questions, n)
		case dup || sm[1] != strconv.Itoa(n):
			return fmt.Errorf("**A%s.** is there twice, or is not a plain number", sm[1])
		case m.Answers == nil:
			m.Answers = map[int]message.AnswerStatus{}
			fallthrough
		default: // needs_human is not_found on the hub, and Prepare refuses it
			m.Answers[n] = cmp.Or(message.AnswerStatus(strings.TrimPrefix(sm[2], "needs_human")), message.NotFound)
		}
	}
	return nil
}

// Printable is s with each rune a terminal does not show as written
// replaced by <U+XXXX>: the message.Hidden runes, and the spaces and tabs
// that end a line. Prepare refuses any text Printable changes.
func Printable(s string) string {
	var b strings.Builder
	prev := rune(0)
	for line := range strings.Lines(s) {
		end := len(strings.TrimRight(strings.TrimSuffix(line, "\n"), " \t"))
		for i, r := range line {
			if message.Hidden(prev, r) || i >= end && r != '\n' {
				fmt.Fprintf(&b, "<%U>", r)
			} else {
				b.WriteRune(r)
			}
			prev = r
		}
	}
	return b.String()
}

// Gutter starts every line of the bytes a gate shows, and More every screen
// line a long line wraps onto, so no line of the text can pass for rapt's
// own output.
const Gutter, More = "│ ", "│↪ "

// Screen lays text out for a terminal width columns wide: each line after
// the gutter, each tab as tabs draws it, and a line too long for the
// terminal hard-wrapped onto screen lines after the continuation gutter,
// so the terminal never wraps one itself. A non-ASCII rune counts as two
// columns: wrapping early, never late.
func Screen(text string, width int) string {
	cols := func(r rune) int { return 1 + min(int(r)/0x80, 1) }
	var b strings.Builder
	for line := range strings.Lines(text) {
		b.WriteString(Gutter)
		used := 3 // the gutter, its │ counted as two
		for _, r := range Tabs(strings.TrimSuffix(line, "\n")) {
			if used+cols(r) > max(width, 20) {
				b.WriteString("\n" + More)
				used = 5
			}
			b.WriteRune(r)
			used += cols(r)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// Tabs shows each tab in s as → and the spaces to the next 8-column stop.
func Tabs(s string) string {
	var b strings.Builder
	col := 0
	for _, r := range s {
		if r == '\t' {
			n := 8 - col%8
			b.WriteString("→" + strings.Repeat(" ", n-1))
			col += n
		} else {
			b.WriteRune(r)
			col++
		}
	}
	return b.String()
}
