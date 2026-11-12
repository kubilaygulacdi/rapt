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
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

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
}

// Msg is a hub message file as Thread checked it. Msg is zero unless Err is
// nil: an invalid message is never acted on.
type Msg struct {
	Path string
	Msg  message.Message
	Err  error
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
// **A<n>.** [status] lines; refOf gives a project's ref on this machine.
func (f *Flow) Reply(thread, body string, now time.Time, refOf func(slug string) (message.Ref, error)) (message.Message, error) {
	dir, err := f.Find(thread)
	var msgs []Msg
	if err == nil && dir != "" {
		msgs, err = f.Thread(dir)
	}
	if err == nil && (len(msgs) != 1 || msgs[0].Err != nil) {
		err = fmt.Errorf("thread %s is not on the hub as a valid request alone; only a first answer is supported yet", thread)
	}
	if err != nil {
		return message.Message{}, err
	}
	req := msgs[0].Msg
	m := message.Message{ID: message.NewID(now), Thread: thread, Kind: message.KindAnswer, Seq: 2, Version: 1,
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
// exact bytes to show, sign and push. It refuses bytes with a character a
// terminal may not show as written (control, bidi, zero-width), so what the
// user sees is what is signed.
func (f *Flow) Prepare(m message.Message) (Outgoing, error) {
	dir, err := f.Find(m.Thread)
	var msgs []Msg
	switch {
	case err != nil:
	case m.From != f.Me.Handle:
		err = fmt.Errorf("the draft is from %s, not you", m.From)
	case m.Kind == message.KindRequest && dir != "":
		err = fmt.Errorf("thread %s is on the hub already", m.Thread)
	case m.Kind == message.KindRequest:
		dir = fmt.Sprintf("threads/%04d/%s", m.Created.Year(), m.Thread)
	case dir == "":
		err = fmt.Errorf("thread %s is not on the hub", m.Thread)
	default:
		msgs, err = f.Thread(dir)
	}
	if err == nil {
		err = cmp.Or(f.member(), f.allowed(m, msgs))
	}
	b, rerr := message.Render(m)
	if err = cmp.Or(err, rerr); err != nil {
		return Outgoing{}, fmt.Errorf("the draft may not be sent: %w", err)
	}
	if i := bytes.IndexFunc(b, hidden); i >= 0 {
		return Outgoing{}, fmt.Errorf("line %d holds %U, which a terminal may not show: remove it", bytes.Count(b[:i], []byte("\n"))+1, []rune(string(b[i:]))[0])
	}
	return Outgoing{Msg: m, Path: dir + "/" + path.Base(message.LocationOf(0, m).Path()), Bytes: b}, nil
}

// Approve is the gate's last step: once the user, shown o.Bytes on a
// terminal, typed its thread id, it signs exactly those bytes, audits
// message.approved, pushes the message and its .sig, audits message.pushed
// and deletes the draft. It returns the hub commit. On failure the draft
// stays.
func (f *Flow) Approve(ctx context.Context, o Outgoing, typed string) (string, error) {
	if typed != o.Msg.Thread {
		return "", fmt.Errorf("you typed %.20q, not %s: nothing was sent and the draft is kept", typed, o.Msg.Thread)
	}
	sig, err := f.Me.Sign(identity.Target{Hub: f.Hub.ID(), Path: o.Path, Purpose: identity.Author}, o.Bytes)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(o.Bytes)
	e := audit.Entry{Event: audit.MessageApproved, Thread: o.Msg.Thread, MsgID: o.Msg.ID, Path: o.Path, ContentSHA256: hex.EncodeToString(sum[:])}
	if _, err := f.Log.Append(e); err != nil {
		return "", err
	}
	err = f.Hub.AddMessage(ctx, map[string][]byte{o.Path: o.Bytes, o.Path + ".sig": sig},
		fmt.Sprintf("%s: %s %d from %s", o.Msg.Thread, o.Msg.Kind, o.Msg.Seq, o.Msg.From))
	if errors.Is(err, hub.ErrPathTaken) {
		return "", fmt.Errorf("%w: someone else wrote this place in the thread first; the draft is kept", err)
	} else if err != nil {
		return "", err
	}
	commit, err := f.Hub.Head(ctx)
	if err == nil {
		e.Event, e.Detail = audit.MessagePushed, "hub commit "+commit
		_, err = f.Log.Append(e)
	}
	if err != nil {
		return commit, err
	}
	return commit, f.Drafts.Delete(o.Msg.Thread, o.Msg.Seq, o.Msg.Version)
}

// Thread reads the message files in dir, threads/<year>/<thread>, in name
// (so seq) order, and checks each: a strict parse, the author signature of
// its sender with their current member key, and allowed.
func (f *Flow) Thread(dir string) ([]Msg, error) {
	names, err := f.Hub.List(dir)
	var out []Msg
	for _, n := range names {
		if !strings.HasSuffix(n, ".sig") && !strings.HasSuffix(n, ".sig.d") {
			m := Msg{Path: dir + "/" + n}
			if m.Msg, m.Err = f.check(m.Path, out); m.Err != nil {
				m.Msg = message.Message{}
			}
			out = append(out, m)
		}
	}
	return out, err
}

func (f *Flow) check(p string, before []Msg) (message.Message, error) {
	raw, err := f.Hub.Read(p)
	if err != nil {
		return message.Message{}, err
	}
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

// allowed checks that m's sender may write it: a request's sender may poke
// its project; an answer replies to a valid request in before, the thread's
// messages so far, about the same project and questions, from an owner.
func (f *Flow) allowed(m message.Message, before []Msg) error {
	if (m.Kind == message.KindRequest) != (m.Seq == 1) {
		return errors.New("a thread has one request, at seq 1")
	}
	if m.Kind == message.KindRequest {
		if ok, why, err := f.Reg.CanPoke(m.From, m.To.Project); !ok {
			return cmp.Or(err, errors.New(why))
		}
		return nil
	}
	if m.Kind != message.KindAnswer {
		return fmt.Errorf("a %s is not supported yet", m.Kind)
	}
	i := slices.IndexFunc(before, func(x Msg) bool { return x.Msg.Kind == message.KindRequest && x.Msg.ID == m.InReplyTo })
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
// answered, the valid answers to my requests and every invalid message. It
// audits request.received and answer.received once per message.
func (f *Flow) Inbox() (requests, answers, invalid []Msg, err error) {
	entries, err := f.Log.Read()
	if errors.As(err, new(audit.Breaks)) {
		err = nil // a broken chain still names the messages it logged
	}
	dirs, derr := f.dirs()
	seen := map[string]bool{}
	for _, e := range entries {
		seen[string(e.Event)+e.MsgID] = true
	}
	for _, dir := range dirs {
		msgs, terr := f.Thread(dir)
		if err = cmp.Or(err, derr, terr); err != nil {
			return nil, nil, nil, err
		}
		mine := func(kind message.Kind, id string) bool {
			return slices.ContainsFunc(msgs, func(x Msg) bool {
				return x.Msg.Kind == kind && x.Msg.From == f.Me.Handle && (id == "" || x.Msg.ID == id)
			})
		}
		for _, m := range msgs {
			var ev audit.Event
			switch owners, _ := f.owners(m.Msg.To.Project); {
			case m.Err != nil:
				invalid = append(invalid, m)
			case m.Msg.Kind == message.KindRequest && slices.Contains(owners, f.Me.Handle) && !mine(message.KindAnswer, ""):
				requests, ev = append(requests, m), audit.RequestReceived
			case m.Msg.Kind == message.KindAnswer && mine(message.KindRequest, m.Msg.InReplyTo):
				answers, ev = append(answers, m), audit.AnswerReceived
			}
			if ev != "" && !seen[string(ev)+m.Msg.ID] {
				e := audit.Entry{Event: ev, Thread: m.Msg.Thread, MsgID: m.Msg.ID, Path: m.Path, Detail: "from " + m.Msg.From + ", signature checked"}
				if _, err := f.Log.Append(e); err != nil {
					return nil, nil, nil, err
				}
			}
		}
	}
	return requests, answers, invalid, cmp.Or(err, derr)
}

// dirs lists the hub's thread directories, threads/<year>/<thread>.
func (f *Flow) dirs() ([]string, error) {
	years, err := f.Hub.List("threads")
	var out []string
	for _, y := range years {
		ts, lerr := f.Hub.List("threads/" + y)
		for _, t := range ts {
			out = append(out, "threads/"+y+"/"+t)
		}
		err = cmp.Or(err, lerr)
	}
	return out, err
}

// Find returns thread's directory on the hub, "" if it has none.
func (f *Flow) Find(thread string) (string, error) {
	dirs, err := f.dirs()
	dirs = slices.DeleteFunc(dirs, func(d string) bool { return path.Base(d) != thread })
	if err == nil && len(dirs) > 1 {
		err = fmt.Errorf("thread %s is in %d year folders of the hub", thread, len(dirs))
	}
	if err != nil || len(dirs) == 0 {
		return "", err
	}
	return dirs[0], nil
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

// hidden reports a rune a terminal may not show as written: a control,
// bidi or zero-width (format) character, or another non-printing rune.
func hidden(r rune) bool { return r != '\n' && r != '\t' && !unicode.IsPrint(r) }

// Printable is s with each hidden rune shown as <U+XXXX>, safe to print.
func Printable(s string) string {
	var b strings.Builder
	for _, r := range s {
		if hidden(r) {
			fmt.Fprintf(&b, "<%U>", r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
