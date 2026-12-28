package inbox

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// Give to agent (docs/design.md §6): on a thread of documents with one
// someone else wrote, the person gives their own agent, in one choice, what
// waits for them there: the latest such document, and each earlier one
// held for them (delivery.Held) that they did not give yet or their agent
// has not read (earlier). A held one that they did not open as it is, is
// shown first, not given. rapt records each here (delivery.Give), never a
// tool the agent can call; rapt_read then shows it as given. In rapt ui Deps.Hand then wakes the
// person's own Claude in the project with rapt's fixed words; if none
// waits there, the workspace opens one in the project's folder (OpenClaude)
// and the inbox tries again, for giveFor. Elsewhere the person is told what
// to type in their Claude.
//
// My agent can also read a document at its call, not given (readAhead).
// Of one given, only rapt_read's receipt (delivery.Acked) says it is with
// my agent: the row says Connecting to agent… while rapt tries to hand it
// over, Waiting for agent… once a Claude has it, or in the standalone
// inbox once it is given, and, when none took it or none read it within
// readFor, Delivery failed · Retry. Retry hands the same record over
// again: the person read and gave it already, so it asks nothing more. A
// reply that came back by itself to my Claude (Deps.Reply) waits for its
// read the same way.

// Handover is a document given to my agent, for Deps.Hand: its thread and
// seq, its sender, me (By), the thread's project, and the project on my
// side ("" for none).
type Handover struct {
	Thread        string
	Seq           int
	From, By      string
	Project, Mine string
	ID, Path, Sum string // the document's id, hub path and SHA-256, for the audit log
	Ref           string // its number as its human says it, "emma 7"; "" for none (flow.Numbers.Ref)
	Also          []Doc  // the earlier documents given with it, in seq order
}

// Doc is one document of a Handover.
type Doc struct {
	Seq           int
	ID, Path, Sum string
	Ref           string // as Handover's
}

// Docs are all the documents of h, in seq order.
func (h Handover) Docs() []Doc {
	return append(slices.Clone(h.Also), Doc{h.Seq, h.ID, h.Path, h.Sum, h.Ref})
}

// Before are the seqs of h's documents before its last, nil for none.
func (h Handover) Before() (seqs []int) {
	for _, d := range h.Also {
		seqs = append(seqs, d.Seq)
	}
	return seqs
}

// has reports whether h holds the document at seq.
func (h Handover) has(seq int) bool { return h.Seq == seq || slices.Contains(h.Before(), seq) }

// what is what h hands over, in words: "it", or "2 documents".
func (h Handover) what() string {
	if len(h.Also) > 0 {
		return fmt.Sprintf("%d documents", len(h.Also)+1)
	}
	return "it"
}

// Refs are the numbers of h's documents before its last (Ref), nil unless
// each has one.
func (h Handover) Refs() (refs []string) {
	for _, d := range h.Also {
		if d.Ref == "" {
			return nil
		}
		refs = append(refs, d.Ref)
	}
	return refs
}

// documentsOf is xs as a Handover's.
func (s snapshot) documentsOf(xs []flow.Msg) (ds []Doc) {
	for _, x := range xs {
		ds = append(ds, Doc{x.Msg.Seq, x.Msg.ID, x.Path, x.Sum, s.numbers.Ref(s.numbers.Of(x.Path))})
	}
	return ds
}

// earlier are the documents of r's thread that Give to agent gives with the
// latest one, in seq order.
func (m *Model) earlier(r row) []flow.Msg {
	xs := slices.Concat(m.snap.held[r.thread], m.snap.late[r.thread])
	xs = slices.DeleteFunc(xs, func(x flow.Msg) bool { return x.Msg.Seq >= r.give })
	slices.SortFunc(xs, func(a, b flow.Msg) int { return a.Msg.Seq - b.Msg.Seq })
	return xs
}

// giveWords are the words of Give to agent in r's menu: how many documents
// it gives when more than one, "Give 2 to agent".
func (m *Model) giveWords(r row) string {
	if n := len(m.earlier(r)) + 1; n > 1 {
		return fmt.Sprintf("Give %d to agent", n)
	}
	return "Give to agent"
}

// unopened are the documents held for me in r's thread that the reading
// screen has not shown me as they are now.
func (m *Model) unopened(r row) []flow.Msg {
	return slices.DeleteFunc(slices.Clone(m.snap.held[r.thread]), func(x flow.Msg) bool { return m.opened[ShownHeld+x.Path] == x.Sum })
}

// givable reports whether Give to agent applies to r: a thread of
// documents, not closed, with one someone else wrote, not on its way to my
// agent already; on my draft in one, only while a document is held for me.
func (m *Model) givable(r row) bool {
	return r.give > 0 && m.live(r) == nil && m.replying[r.thread] != r.give &&
		(r.kind == 't' || r.kind == 'D' && len(m.snap.held[r.thread]) > 0)
}

// retriable reports whether Retry applies to r: my agent did not read what
// I gave it. On my draft, only when its hand-over failed here.
func (m *Model) retriable(r row) bool {
	switch {
	case r.give == 0:
		return false
	case r.kind == 'D':
		return m.live(r) == nil && r.given && !r.read && m.failed[r.thread] == r.give
	}
	return r.kind == 't' && m.state(r).status == "delivery failed"
}

// toHold are the documents held for me in r's thread but those I just gave
// (their records not read yet), and one Deps.Reply works on.
func (m *Model) toHold(r row) []flow.Msg {
	g := m.live(r)
	return slices.DeleteFunc(slices.Clone(m.snap.held[r.thread]), func(x flow.Msg) bool {
		return g != nil && g.h.has(x.Msg.Seq) || m.replying[r.thread] == x.Msg.Seq
	})
}

// holding is r while docs of its thread are held for me: a row with nothing
// else for me to do needs me for them, any other says so in full. A latest
// document that is new to me says enough by itself.
func (s snapshot) holding(r row, docs []flow.Msg) row {
	n := len(docs)
	if n > 0 && docs[n-1].Msg.Seq == r.give && (r.status == "new" || r.status == "replied") {
		n--
	}
	if n == 0 || r.give == 0 {
		return r
	}
	status, words := "held document", "your agent the held document"
	if n > 1 {
		status, words = "held documents", fmt.Sprintf("your agent the %d held documents", n)
	}
	switch r.glyph {
	case done:
		r.glyph, r.status, r.full, r.about = needs, status, "Give "+words, s.numbers.Of(docs[n-1].Path)
	case needs:
		r.full += " · give " + words
	default:
		r.full = "Give " + words + " · " + r.full
	}
	return r
}

// OpenClaude asks the workspace to open Claude, with rapt's rules, in a new
// tab in the folder it names (app.Opener).
type OpenClaude string

func (o OpenClaude) ClaudeIn() string { return string(o) }

// Cancelled is what Deps.Hand returns as open, with no pane, when no Claude
// will take the document: the person cancelled it, or it failed. The inbox
// stops trying and offers Retry.
const Cancelled = "-"

// giveFor is how long the inbox keeps trying to hand a given document to
// my Claude.
const giveFor = 2 * time.Minute

// readFor is how long a document handed to my Claude, or given in the
// standalone inbox, waits for my agent to read it before its row says the
// delivery failed. A later read still counts.
const readFor = 2 * time.Minute

// handEvery is how often the inbox tries again to hand a given document
// to my Claude.
const handEvery = 2 * time.Second

// focusFor is how soon after the Give a hand-over takes the focus to that
// Claude: a later one, after a retry, would take it from whatever the
// person is typing in by then.
const focusFor = 2 * time.Second

// giving is a document on its way to my agent here: Deps.Hand has not
// handed it yet, or a Claude has it (queued) and my agent has not read it.
type giving struct {
	h      Handover
	grant  time.Time // when its record was made: a receipt of it, or of a later one, ends this
	at     time.Time // when it was given, or Retry chosen
	until  time.Time // trying ends then, or, queued, waiting for the read
	opened bool      // OpenClaude was asked for
	busy   bool      // a Hand runs
	queued bool      // a Claude has it, or, with no Deps.Hand, the person was told what to type
	next   time.Time // the next try, after one that found no session
}

// gave ends a Give: what was given, at the time its record holds, or why
// not.
type gave struct {
	h   Handover
	at  time.Time
	err error
}

// handMsg ends a Hand: the pane whose session took it, else the folder
// to open Claude in, or Cancelled.
type handMsg struct {
	thread string
	pane   string
	open   string
}

// FocusPane asks the workspace to give the focus to the pane whose
// RAPT_PANE it names (app.Focuser): the Claude a document was handed to,
// so the person's next words go to it.
type FocusPane string

func (f FocusPane) FocusPane() string { return string(f) }

// give records r's latest document, and those given with it (earlier), as
// given to my agent, off the UI goroutine.
func (m *Model) give(r row) tea.Cmd {
	ctx, open, now, snap := m.ctx, m.deps.Open, m.now(), m.snap
	h := Handover{Thread: r.thread, Seq: r.give, From: r.from, Project: m.snap.states[r.thread].Messages[0].To.Project, Mine: r.mine}
	m.noteHand(r.thread, r.give, now, "giving "+r.title+" to your agent…", false)
	picks := make([]delivery.Choice, 0, 1) // each as the row and its reading screen showed it
	for _, x := range m.earlier(r) {
		picks = append(picks, delivery.Choice{Seq: x.Msg.Seq, Sum: x.Sum})
	}
	picks = append(picks, delivery.Choice{Seq: r.give, Sum: r.sum})
	return func() tea.Msg {
		var f *flow.Flow
		ds, err := delivery.Give(func() (*flow.Flow, error) {
			var err error
			f, err = open(ctx)
			return f, err
		}, h.Thread, picks, now)
		if err != nil {
			return gave{h, now, err}
		}
		last := ds[len(ds)-1]
		h.By, h.ID, h.Path, h.Sum = f.Me.Handle, last.Msg.ID, last.Path, last.Sum
		h.Ref, h.Also = snap.numbers.Ref(snap.numbers.Of(last.Path)), snap.documentsOf(ds[:len(ds)-1])
		return gave{h, now, nil}
	}
}

// typeRead is the line that tells the person what to type in their Claude in
// project to have it read a thread: ref, a document of it by its number,
// or its id (snapshot.ref).
func typeRead(ref, project string) string {
	where := "your Claude"
	if project != "" {
		where += " in " + project
	}
	return "in " + where + ", type /rapt read " + ref
}

// toType is the note of h given with no Claude to hand it to: what to type.
func toType(h Handover) string {
	what := "Given to your agent: "
	if len(h.Also) > 0 {
		what = h.what() + " given to your agent: "
	}
	return what + typeRead(cmp.Or(h.Ref, h.Thread), h.Mine) + "."
}

// gaveMsg handles the end of a Give: with Deps.Hand, it starts handing it
// over; without, the person is told what to type, and the row waits for
// the read.
func (m *Model) gaveMsg(msg gave) tea.Cmd {
	if msg.err != nil {
		m.note, m.bad = one(msg.err.Error()), true
		return nil
	}
	delete(m.failed, msg.h.Thread)
	if m.deps.Hand == nil {
		m.noteHand(msg.h.Thread, msg.h.Seq, msg.at, toType(msg.h), false)
		return m.sync()
	}
	m.giving[msg.h.Thread] = &giving{h: msg.h, grant: msg.at, at: m.now(), until: m.now().Add(giveFor)}
	return tea.Batch(m.handOver(msg.h.Thread), m.spinTick(), m.sync())
}

// handOver tries Deps.Hand on thread's given document, off the UI goroutine.
func (m *Model) handOver(thread string) tea.Cmd {
	g := m.giving[thread]
	if g == nil || g.busy || g.queued || m.deps.Hand == nil || m.now().Before(g.next) {
		return nil
	}
	g.busy = true
	ctx, hand, h := m.ctx, m.deps.Hand, g.h
	return func() tea.Msg {
		pane, open := hand(ctx, h)
		return handMsg{h.Thread, pane, open}
	}
}

// handEnd handles the end of a Hand: a Claude has it, and the row waits
// for its read, the focus going to that pane and the reading screen
// closing, but only while the sidebar still has the focus and within
// focusFor of the Give, else the note alone; the workspace asked to open
// Claude once, right after the Give, which takes the focus; or, Cancelled
// or past giveFor, failed.
func (m *Model) handEnd(msg handMsg) tea.Cmd {
	g := m.giving[msg.thread]
	if g == nil {
		return nil
	}
	g.busy, g.next = false, m.now().Add(handEvery)
	where := map[bool]string{true: " in " + g.h.Mine}[g.h.Mine != ""]
	switch {
	case msg.pane != "":
		g.queued, g.until = true, m.now().Add(readFor)
		m.noteHand(msg.thread, g.h.Seq, g.grant, "Waiting for your Claude"+where+" to read "+g.h.what()+"…", false)
		if !m.focused || m.now().Sub(g.at) > focusFor {
			return m.sync() // the person is elsewhere by now: the note only
		}
		m.closeThread() // the person talks to their Claude next
		m.menu = nil
		f := FocusPane(msg.pane)
		return tea.Batch(m.sync(), func() tea.Msg { return f })
	case msg.open == Cancelled:
		m.fail(msg.thread)
		return m.sync()
	case msg.open != "" && !g.opened:
		g.opened = true
		m.noteHand(msg.thread, g.h.Seq, g.grant, "Opening Claude"+where+"…", false)
		m.closeThread()
		m.menu = nil
		o := OpenClaude(msg.open)
		return func() tea.Msg { return o }
	case m.now().After(g.until):
		m.fail(msg.thread)
		return m.sync()
	}
	return nil
}

// fail ends thread's hand-over here as failed: its row offers Retry.
func (m *Model) fail(thread string) {
	g := m.giving[thread]
	delete(m.giving, thread)
	m.failed[thread] = g.h.Seq
	m.noteHand(thread, g.h.Seq, g.grant, "Delivery failed: your agent did not read "+map[bool]string{false: "it", true: "all you gave it"}[len(g.h.Also) > 0]+". Choose Retry in its actions (m), or "+typeRead(cmp.Or(g.h.Ref, thread), g.h.Mine)+".", true)
}

// retry tries Deps.Hand again on each given document not handed yet, and
// fails each that waited for its read past readFor.
func (m *Model) retry() tea.Cmd {
	var cmds []tea.Cmd
	for t, g := range m.giving {
		if g.queued && !g.busy && m.now().After(g.until) {
			m.fail(t)
			continue
		}
		cmds = append(cmds, m.handOver(t))
	}
	return tea.Batch(cmds...)
}

// live is the hand-over here that r's state shows: of its latest
// document, and not ended by the receipts of its record and of those given
// with it (row.read), or of later ones.
func (m *Model) live(r row) *giving {
	g := m.giving[r.thread]
	if g == nil || g.h.Seq != r.give || r.read && !r.grant.Before(g.grant) {
		return nil
	}
	return g
}

// handNote is the note a hand-over here last set: of the document at seq
// of thread, under its record made at grant.
type handNote struct {
	thread string
	seq    int
	grant  time.Time
	text   string
}

// noteHand sets the note to text, bad if an error, about the hand-over of
// the document at seq of thread under its record made at grant: settle
// clears it once it no longer holds.
func (m *Model) noteHand(thread string, seq int, grant time.Time, text string, bad bool) {
	m.note, m.bad = text, bad
	m.handNote = handNote{thread, seq, grant, text}
}

// settle drops the hand-overs a new snapshot ended: read, or no longer of
// the thread's latest document someone else wrote; and the note of a
// hand-over, while it is still the note, once it ended so: read under its
// record or a later one, a late read after a failure too, or superseded by
// a newer document or the thread's close. Until then the note stays, the
// manual read's guidance too.
func (m *Model) settle() {
	if n := m.handNote; n.thread != "" {
		for _, sec := range m.snap.secs[:2] {
			for _, r := range sec {
				if r.thread != n.thread || r.kind != 't' && r.kind != 'D' {
					continue
				}
				if r.give != n.seq || r.read && !r.grant.Before(n.grant) {
					if m.note == n.text {
						m.note, m.bad = "", false
					}
					m.handNote = handNote{}
				}
			}
		}
	}
	for _, sec := range m.snap.secs[:2] {
		for _, r := range sec {
			if r.kind != 't' && r.kind != 'D' {
				continue
			}
			if g := m.giving[r.thread]; g != nil && !g.busy && m.live(r) == nil {
				delete(m.giving, r.thread)
			}
			if r.read || m.failed[r.thread] != r.give {
				delete(m.failed, r.thread)
			}
		}
	}
}

// retryGive hands r's document, given or delivered to my agent and not
// read, over again, with those given with it, one of them read or not,
// under the records they have: Retry. Without Deps.Hand, the person is
// told again what to type, and the row waits for the read.
func (m *Model) retryGive(r row) tea.Cmd {
	h := Handover{Thread: r.thread, Seq: r.give, From: r.from, By: m.snap.me, Project: m.snap.states[r.thread].Messages[0].To.Project, Mine: r.mine, Sum: r.sum, Ref: m.snap.numbers.Ref(m.snap.numbers.Of(r.path)), Also: m.snap.documentsOf(m.snap.with[r.thread])}
	for _, x := range m.snap.views[r.thread] {
		if x.Err == nil && x.Msg.Seq == r.give && x.Sum == r.sum {
			h.ID, h.Path = x.Msg.ID, x.Path
		}
	}
	delete(m.failed, r.thread)
	g := &giving{h: h, grant: r.grant, at: m.now(), until: m.now().Add(giveFor)}
	m.giving[r.thread] = g
	if m.deps.Hand == nil {
		g.queued, g.until = true, m.now().Add(readFor)
		m.noteHand(r.thread, r.give, r.grant, toType(h), false)
		return m.spinTick()
	}
	m.noteHand(r.thread, r.give, r.grant, "Connecting to your agent…", false)
	return tea.Batch(m.handOver(r.thread), m.spinTick())
}

// pending is the glyph and status, short and in full, of r, whose latest
// document is given or delivered to my agent, which has not read it yet:
// waiting for it within readFor of its record, unless its hand-over here
// failed, else failed. standalone: no Deps.Hand, so the full status says
// what to type in Claude.
func pending(r row, now time.Time, failed, standalone bool) (glyph int, status, full string) {
	if !failed && now.Sub(r.grant) < readFor {
		return waitingFor(r, standalone)
	}
	full = "Your agent did not read it: choose Retry"
	switch {
	case r.several:
		full = "Your agent did not read all you gave it: choose Retry"
	case r.traced:
		full = "Your agent read it before, but not since you gave it: choose Retry"
	}
	if standalone {
		full += ", or " + typeRead(cmp.Or(r.ref, r.thread), r.mine)
	}
	return needs, "delivery failed", full
}

// waitingFor is the glyph and status, short and in full, of r, whose
// latest document waits for my agent to read it.
func waitingFor(r row, standalone bool) (glyph int, status, full string) {
	full = "Waiting for your agent to read " + map[bool]string{false: "it", true: "all you gave it"}[r.several]
	if standalone {
		full += ": " + typeRead(cmp.Or(r.ref, r.thread), r.mine)
	}
	return busy, "agent to read", full
}

// ahead is the first document in r's thread, one not closed, that my agent
// read at its call and I neither opened on the reading screen, as it is
// (Model.opened), nor gave it; ok is false for none.
func (m *Model) ahead(r row) (x flow.Msg, ok bool) {
	if r.kind != 't' || r.give == 0 {
		return x, false
	}
	for _, x := range m.snap.ahead[r.thread] {
		if g := m.giving[r.thread]; m.opened[x.Path] != x.Sum && (g == nil || !g.h.has(x.Msg.Seq)) {
			return x, true
		}
	}
	return x, false
}

// drafterUnread ends the full status of a reply that went to my Claude that
// drafted in the thread, which did not read it, while another one did.
const drafterUnread = " · the Claude that drafted in this thread has not read the latest reply"

// readAhead is r, as state has it, while its thread holds a document my
// agent read before me (ahead): it needs me and says so until I open it,
// whatever else goes on in the thread, my reply after it or a newer one on
// its way to my agent. A row that needs me for something newer (a reply, a
// note, a delivery that failed) keeps its words, and adds that in full.
func (m *Model) readAhead(r row) row {
	x, ok := m.ahead(r)
	switch {
	case !ok:
	case r.glyph == needs:
		r.full += " · your agent read an earlier document before you"
	default:
		tail := map[bool]string{true: drafterUnread}[strings.HasSuffix(r.full, drafterUnread)]
		r.glyph, r.status, r.about = needs, "agent read it", m.snap.numbers.Of(x.Path)
		r.full = "Your agent read " + m.name(x.Msg.From) + "'s document before you: open it to read it too" + tail
	}
	return r
}

// A reply to my document that just arrived goes by itself to my own
// Claude that drafted in the thread (Deps.Reply), unless the scanner
// flags it or that session is gone: then its row says why, and Give to
// agent hands it over.

// held is why a reply to my document waits for me: "gone", the session
// that drafted in the thread is not there; "flagged", the scanner flagged
// it or it holds a character a terminal does not show.
type held struct {
	seq int
	why string
}

// replied ends a Reply.
type replied struct {
	thread string
	seq    int
	ok     bool
	why    string
}

// otherSide reports whether from is on the other side of t, a thread of
// documents, from me: its opener's if I am not it, else an owner's.
func otherSide(t message.Thread, me, from string) bool {
	opener := t.Messages[0].From
	return (from == opener) != (me == opener)
}

// unread are the replies to my document in r's thread that the read
// before did not hold (seen, by thread and seq): the documents from the
// other side after my latest one, in seq order.
func (m *Model) unread(r row, seen map[news]bool, me string) []Handover {
	t := m.snap.states[r.thread]
	mine := 0
	for _, x := range t.Messages {
		if x.Kind == message.KindDocument && x.From == me {
			mine = x.Seq
		}
	}
	var hs []Handover
	for _, x := range m.snap.views[r.thread] {
		d := x.Msg
		if x.Err == nil && d.Kind == message.KindDocument && d.Seq > mine && otherSide(t, me, d.From) && !seen[news{r.thread, d.Seq, ""}] {
			hs = append(hs, Handover{Thread: r.thread, Seq: d.Seq, From: d.From, Project: t.Messages[0].To.Project, Mine: r.mine, Sum: x.Sum, Ref: m.snap.numbers.Ref(m.snap.numbers.Of(x.Path))})
		}
	}
	return hs
}

// reply hands hs, replies to my document in one thread, each in seq
// order, to my session through Deps.Reply, off the UI goroutine; it stops
// at the first one not handed.
func (m *Model) reply(hs []Handover) tea.Cmd {
	thread, last := hs[0].Thread, hs[len(hs)-1].Seq
	m.replying[thread] = last
	ctx, reply := m.ctx, m.deps.Reply
	return func() tea.Msg {
		for _, h := range hs {
			if ok, why := reply(ctx, h); !ok {
				return replied{thread, last, false, why}
			}
		}
		return replied{thread, last, true, ""}
	}
}

// repliedMsg handles the end of a Reply: its row shows it with my agent
// once synced, or why it waits.
func (m *Model) repliedMsg(msg replied) tea.Cmd {
	delete(m.replying, msg.thread)
	if msg.ok {
		delete(m.held, msg.thread)
		return m.sync()
	}
	m.held[msg.thread] = held{msg.seq, msg.why}
	return nil
}
