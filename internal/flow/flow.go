// Package flow is the message flow between teammates (docs/design.md §1,
// §5): Ask and Reply make local drafts; Approve is the gate, the only path
// from a draft to the hub; Thread and Inbox read and check what the hub
// holds. Every hub message is hostile until checked: parsed strictly, signed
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
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/kubilaygulacdi/poke/internal/audit"
	"github.com/kubilaygulacdi/poke/internal/drafts"
	"github.com/kubilaygulacdi/poke/internal/hub"
	"github.com/kubilaygulacdi/poke/internal/identity"
	"github.com/kubilaygulacdi/poke/internal/message"
	"github.com/kubilaygulacdi/poke/internal/registry"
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
}

// Outgoing is a draft at the gate: Bytes are what the user is shown and
// what Approve signs and pushes to Path.
type Outgoing struct {
	Msg   message.Message
	Path  string
	Bytes []byte
}

var (
	qLine = regexp.MustCompile(`(?m)^\*\*Q([0-9]+)\.\*\*`)
	aLine = regexp.MustCompile(`(?m)^\*\*A([0-9]+)\.\*\* \[(answered|not_found|by_human)\]`)
)

// Ask drafts a request to slug from body, markdown with **Q<n>.** lines;
// ref is the asker's repo, if it is a project.
func (f *Flow) Ask(slug, body string, ref message.Ref, now time.Time) (message.Message, error) {
	return f.save(message.Message{ID: message.NewID(now), Thread: message.NewThreadID(), Kind: message.KindRequest,
		Seq: 1, Version: 1, From: f.Me.Handle, To: message.To{Project: slug}, Created: now, Ref: ref, Body: body})
}

// Reply drafts the answer to thread's request from body, markdown with
// **A<n>.** [status] lines, at the next seq no file of the thread claims;
// refOf gives a project's ref on this machine.
func (f *Flow) Reply(thread, body string, now time.Time, refOf func(slug string) (message.Ref, error)) (message.Message, error) {
	dir, msgs, err := f.Thread(thread)
	valid := slices.DeleteFunc(msgs, func(m Msg) bool { return m.Err != nil })
	if err == nil && (dir == "" || len(valid) != 1) {
		err = fmt.Errorf("thread %s has no valid request alone on the hub; only a first answer is supported yet", thread)
	}
	seq := 0
	if err == nil {
		seq, err = f.nextSeq(dir)
	}
	if err != nil {
		return message.Message{}, err
	}
	req := valid[0].Msg
	m := message.Message{ID: message.NewID(now), Thread: thread, Kind: message.KindAnswer, Seq: seq, Version: 1,
		From: f.Me.Handle, To: message.To{Project: req.To.Project}, Created: now, InReplyTo: req.ID, Body: body}
	if m.Ref, err = refOf(req.To.Project); err != nil {
		return m, err
	}
	return f.save(m)
}

// save numbers m, addresses it to its project's owners, checks it as
// Prepare does and saves it as a draft.
func (f *Flow) save(m message.Message) (message.Message, error) {
	err := numbered(&m)
	if err == nil {
		m.To.Owners, err = f.owners(m.To.Project)
	}
	if err == nil {
		_, err = f.Prepare(m)
	}
	if err != nil {
		return m, err
	}
	return m, f.Drafts.Save(m)
}

// Draft returns my one draft in thread.
func (f *Flow) Draft(thread string) (message.Message, error) {
	ds, err := f.Drafts.List()
	ds = slices.DeleteFunc(ds, func(m message.Message) bool { return m.Thread != thread })
	if err == nil && len(ds) != 1 {
		err = fmt.Errorf("you have %d drafts in thread %s, not one (see 'poke ask' and 'poke reply')", len(ds), thread)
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
	dir := filepath.Join(f.Data, "locks")
	if !message.ValidThreadID(thread) {
		return nil, fmt.Errorf("%.20q is not a thread id", thread)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	l, err := os.OpenFile(filepath.Join(dir, thread+".lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(l.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		l.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = fmt.Errorf("another approve of %s is running; if you did not start it, something else is trying to send this draft. Nothing was sent", thread)
		}
		return nil, err
	}
	return func() { l.Close() }, nil
}

// Edit makes edited, m's file as the user changed it, the draft. The front
// matter is poke's and must be unchanged; the questions or answer statuses
// are read again from the new body.
func (f *Flow) Edit(m message.Message, edited []byte) (message.Message, error) {
	b, err := message.Render(m)
	if err != nil || bytes.Equal(b, edited) {
		return m, err
	}
	body, ok := bytes.CutPrefix(edited, b[:len(b)-len(m.Body)])
	if !ok {
		return m, errors.New("the front matter, between the --- lines, is poke's: change only the text below it; the draft is unchanged")
	}
	m.Body = string(body)
	if err := numbered(&m); err != nil {
		return m, err
	}
	return m, f.Drafts.Save(m)
}

// Prepare checks that m, my draft, may go to the hub now, and returns the
// exact bytes to show, sign and push. It refuses bytes that Printable would
// change, so what the user sees is what is signed.
func (f *Flow) Prepare(m message.Message) (Outgoing, error) {
	dir, msgs, err := f.Thread(m.Thread)
	switch {
	case err != nil:
	case m.From != f.Me.Handle:
		err = fmt.Errorf("the draft is from %s, not you", m.From)
	case m.Kind == message.KindRequest && len(msgs) > 0:
		err = fmt.Errorf("thread %s is on the hub already", m.Thread)
	case m.Kind == message.KindRequest:
		dir = fmt.Sprintf("threads/%04d/%s", m.Created.Year(), m.Thread)
	case dir == "":
		err = fmt.Errorf("thread %s has no valid request on the hub", m.Thread)
	}
	if err == nil {
		err = cmp.Or(f.member(), f.allowed(m, msgs))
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
	return Outgoing{Msg: m, Path: dir + "/" + path.Base(message.LocationOf(0, m).Path()), Bytes: b}, nil
}

// Approve is the gate's last step: once the user, shown o.Bytes on their
// terminal, typed its thread id, and if the draft still renders to o.Bytes,
// it signs exactly those bytes, audits message.approved, pushes the message
// and its .sig, audits message.pushed and deletes the draft. sent reports
// whether the message reached the hub; err after that is only a warning.
// Before it, the draft stays.
func (f *Flow) Approve(ctx context.Context, o Outgoing, typed string) (sent bool, commit string, err error) {
	if typed != o.Msg.Thread {
		return false, "", fmt.Errorf("you typed %.20q, not %s: nothing was sent and the draft is kept", typed, o.Msg.Thread)
	}
	cur, err := f.Draft(o.Msg.Thread)
	b, rerr := message.Render(cur)
	if err = cmp.Or(err, rerr); err != nil || !bytes.Equal(b, o.Bytes) {
		return false, "", fmt.Errorf("the draft changed while you read it, so nothing was sent; run approve again to read it as it is now (%v)", err)
	}
	sig, err := f.Me.Sign(identity.Target{Hub: f.Hub.ID(), Path: o.Path, Purpose: identity.Author}, o.Bytes)
	if err != nil {
		return false, "", err
	}
	sum := sha256.Sum256(o.Bytes)
	e := audit.Entry{Event: audit.MessageApproved, Thread: o.Msg.Thread, MsgID: o.Msg.ID, Path: o.Path, ContentSHA256: hex.EncodeToString(sum[:])}
	if _, err := f.Log.Append(e); err != nil {
		return false, "", err
	}
	err = f.Hub.AddMessage(ctx, map[string][]byte{o.Path: o.Bytes, o.Path + ".sig": sig},
		fmt.Sprintf("%s: %s %d from %s", o.Msg.Thread, o.Msg.Kind, o.Msg.Seq, o.Msg.From))
	if errors.Is(err, hub.ErrPathTaken) {
		return false, "", fmt.Errorf("%w: someone else wrote this place in the thread first; the draft is kept", err)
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
// 001-request.v1.md the hub's history added first, never one picked by the
// year in its name; dir is that folder if its request is valid, else "".
// msgs are that folder's messages in name (so seq) order, then the files of
// every other folder with the thread's id, listed invalid.
func (f *Flow) Thread(thread string) (dir string, msgs []Msg, err error) {
	years, err := f.Hub.List("threads")
	if err != nil {
		return "", nil, err
	}
	return f.thread(thread, years)
}

func (f *Flow) thread(thread string, years []string) (dir string, msgs []Msg, err error) {
	byDir := map[string][]Msg{}
	var folders, requests []string
	for _, y := range years {
		d := "threads/" + y + "/" + thread
		ms, err := f.read(d)
		if err != nil {
			return "", nil, err
		}
		if len(ms) > 0 {
			folders, byDir[d] = append(folders, d), ms
		}
		if r := d + "/001-request.v1.md"; len(ms) > 0 && hub.CheckPath(r) == nil {
			requests = append(requests, r)
		}
	}
	home := ""
	if len(folders) == 1 {
		home = folders[0]
	} else if len(folders) > 1 && len(requests) > 0 {
		first, err := f.Hub.FirstAdded(requests...)
		if err != nil {
			return "", nil, err
		}
		if len(first) > 0 {
			home = path.Dir(first[0])
		}
	}
	var others []Msg
	for _, d := range folders {
		if d == home {
			msgs = byDir[d]
			if slices.ContainsFunc(msgs, func(m Msg) bool { return m.Err == nil && m.Path == d+"/001-request.v1.md" }) {
				dir = d
			}
			continue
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

// read checks the message files in dir, in name order.
func (f *Flow) read(dir string) ([]Msg, error) {
	names, err := f.Hub.List(dir)
	var out []Msg
	for _, n := range names {
		if strings.HasSuffix(n, ".sig") || strings.HasSuffix(n, ".sig.d") {
			continue
		}
		m := Msg{Path: dir + "/" + n}
		raw, rerr := f.Hub.Read(m.Path)
		if m.Err = rerr; rerr == nil {
			sum := sha256.Sum256(raw)
			m.Sum = hex.EncodeToString(sum[:])
			m.Msg, m.Err = f.check(m.Path, raw, out)
		}
		if m.Err != nil {
			m.Msg = message.Message{}
		}
		out = append(out, m)
	}
	return out, err
}

// check checks one message file: a strict parse, the author signature of its
// sender with their current member key, and allowed.
func (f *Flow) check(p string, raw []byte, before []Msg) (message.Message, error) {
	m, err := message.ParseFile(p, raw)
	if err != nil {
		return m, err
	}
	key, ok, err := f.Reg.Member(m.From)
	if err == nil && !ok {
		err = fmt.Errorf("its sender %s is not a member", m.From)
	}
	sig, serr := f.Hub.Read(p + ".sig")
	if err = cmp.Or(err, serr); err == nil {
		err = identity.Verify(key, m.From, identity.Target{Hub: f.Hub.ID(), Path: p, Purpose: identity.Author}, raw, sig)
	}
	if err != nil {
		return m, err
	}
	return m, f.allowed(m, before)
}

// allowed checks that m's sender may write it after before, the valid
// messages of the thread so far. A thread has one request, at seq 1, and
// only its sender writes later versions of it; its sender may poke the
// project. An answer replies to that request, about the same project and its
// questions, from an owner. No two messages share an id.
func (f *Flow) allowed(m message.Message, before []Msg) error {
	valid := func(fn func(message.Message) bool) int {
		return slices.IndexFunc(before, func(x Msg) bool { return x.Err == nil && fn(x.Msg) })
	}
	if valid(func(x message.Message) bool { return x.ID == m.ID }) >= 0 {
		return fmt.Errorf("its id %s is an earlier message's", m.ID)
	}
	if (m.Kind == message.KindRequest) != (m.Seq == 1) {
		return errors.New("a thread has one request, at seq 1")
	}
	if m.Kind == message.KindRequest {
		prev := valid(func(x message.Message) bool {
			return x.Kind == message.KindRequest && x.Version == m.Version-1 && x.ID == m.Supersedes && x.From == m.From
		})
		if m.Version > 1 && prev < 0 {
			return errors.New("a thread has one request: only its sender may write a later version of it")
		}
		if ok, why, err := f.Reg.CanPoke(m.From, m.To.Project); !ok {
			return cmp.Or(err, errors.New(why))
		}
		return nil
	}
	if m.Kind != message.KindAnswer {
		return fmt.Errorf("a %s is not supported yet", m.Kind)
	}
	i := valid(func(x message.Message) bool { return x.Kind == message.KindRequest && x.ID == m.InReplyTo })
	if i < 0 || before[i].Msg.To.Project != m.To.Project {
		return errors.New("it does not answer a valid request of the thread about the same project")
	}
	for q := range m.Answers {
		if !slices.Contains(before[i].Msg.Questions, q) {
			return fmt.Errorf("it answers Q%d, which the request does not ask", q)
		}
	}
	if owners, err := f.owners(m.To.Project); err != nil || !slices.Contains(owners, m.From) {
		return cmp.Or(err, fmt.Errorf("%s is not an owner of %s", m.From, m.To.Project))
	}
	return nil
}

// Inbox lists the valid requests to projects I own that I have not
// answered, the valid answers to threads whose request is mine, and every
// invalid message; a thread that can't be read at all is listed invalid
// too, so it never stops the rest. It audits request.received and
// answer.received once per hub path and content.
func (f *Flow) Inbox() (requests, answers, invalid []Msg, err error) {
	entries, err := f.Log.Read()
	if errors.As(err, new(audit.Breaks)) {
		err = nil // a broken chain still names the messages it logged
	}
	years, lerr := f.Hub.List("threads")
	ids := map[string]bool{}
	for _, y := range years {
		ts, terr := f.Hub.List("threads/" + y)
		for _, t := range ts {
			ids[t] = true
		}
		lerr = cmp.Or(lerr, terr)
	}
	if err = cmp.Or(err, lerr); err != nil {
		return nil, nil, nil, err
	}
	seen := map[string]bool{}
	for _, e := range entries {
		seen[string(e.Event)+" "+e.Path+" "+e.ContentSHA256] = true
	}
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		dir, msgs, err := f.thread(id, years)
		if err != nil {
			invalid = append(invalid, Msg{Path: fmt.Sprintf("threads/*/%.64s", id), Err: err})
			continue
		}
		mine := func(kind message.Kind, p string) bool {
			return slices.ContainsFunc(msgs, func(x Msg) bool {
				return x.Err == nil && x.Msg.Kind == kind && x.Msg.From == f.Me.Handle && (p == "" || x.Path == p)
			})
		}
		for _, m := range msgs {
			var ev audit.Event
			switch owners, _ := f.owners(m.Msg.To.Project); {
			case m.Err != nil:
				invalid = append(invalid, m)
			case m.Msg.Kind == message.KindRequest && slices.Contains(owners, f.Me.Handle) && !mine(message.KindAnswer, ""):
				requests, ev = append(requests, m), audit.RequestReceived
			case m.Msg.Kind == message.KindAnswer && mine(message.KindRequest, dir+"/001-request.v1.md"):
				answers, ev = append(answers, m), audit.AnswerReceived
			}
			if key := string(ev) + " " + m.Path + " " + m.Sum; ev != "" && !seen[key] {
				e := audit.Entry{Event: ev, Thread: m.Msg.Thread, MsgID: m.Msg.ID, Path: m.Path, ContentSHA256: m.Sum, Detail: "from " + m.Msg.From + ", signature checked"}
				if _, err := f.Log.Append(e); err != nil {
					return nil, nil, nil, err
				}
				seen[key] = true
			}
		}
	}
	return requests, answers, invalid, nil
}

// nextSeq is 1 + the highest seq any name in dir claims, valid or not, so a
// junk file can't hold the seq a reply takes.
func (f *Flow) nextSeq(dir string) (int, error) {
	names, err := f.Hub.List(dir)
	n := 1
	for _, name := range names {
		name = strings.TrimSuffix(strings.TrimSuffix(name, ".d"), ".sig")
		if l, err := message.ParsePath(dir + "/" + name); err == nil {
			n = max(n, l.Seq+1)
		}
	}
	return n, err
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

// numbered sets a request's questions from its body's **Q<n>.** lines, or
// an answer's statuses from its **A<n>.** [status] lines.
func numbered(m *message.Message) error {
	re, want := qLine, "**Q1.** line"
	if m.Kind == message.KindAnswer {
		re, want = aLine, "**A<n>.** [answered|not_found|by_human] line"
	}
	found := re.FindAllStringSubmatch(m.Body, -1)
	if len(found) == 0 {
		return fmt.Errorf("the text has no %s", want)
	}
	m.Questions, m.Answers = nil, nil
	for i, sm := range found {
		n, _ := strconv.Atoi(sm[1])
		switch _, dup := m.Answers[n]; {
		case m.Kind == message.KindRequest && sm[1] != strconv.Itoa(i+1):
			return fmt.Errorf("question %d is **Q%s.**: number them **Q1.**, **Q2.**, … in order", i+1, sm[1])
		case m.Kind == message.KindRequest:
			m.Questions = append(m.Questions, n)
		case dup || sm[1] != strconv.Itoa(n):
			return fmt.Errorf("**A%s.** is there twice, or is not a plain number", sm[1])
		case m.Answers == nil:
			m.Answers = map[int]message.AnswerStatus{n: message.AnswerStatus(sm[2])}
		default:
			m.Answers[n] = message.AnswerStatus(sm[2])
		}
	}
	return nil
}

// hidden reports a rune a terminal does not show as written: a control or
// other non-printing rune, a default-ignorable one (format characters such
// as bidi controls and zero-width ones, variation selectors, the combining
// grapheme joiner, the Hangul fillers), the blank braille pattern U+2800 or
// the Khitan filler U+16FE4.
func hidden(r rune) bool {
	return r != '\n' && r != '\t' && (!unicode.IsPrint(r) || r == 0x2800 || r == 0x16FE4 ||
		unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point))
}

// Printable is s with each rune a terminal does not show as written
// replaced by <U+XXXX>: the hidden runes, and the spaces and tabs that end a
// line. Prepare refuses any text Printable changes.
func Printable(s string) string {
	var b strings.Builder
	for line := range strings.Lines(s) {
		end := len(strings.TrimRight(strings.TrimSuffix(line, "\n"), " \t"))
		for i, r := range line {
			if hidden(r) || i >= end && r != '\n' {
				fmt.Fprintf(&b, "<%U>", r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}
