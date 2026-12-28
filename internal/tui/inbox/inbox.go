// Package inbox is rapt's inbox in the terminal (docs/design.md §2.4): a
// sidebar of my threads grouped by where they stand (groups.go), the
// selected thread's messages, and the gate screens, approve and deliver (gate.go), which keep
// the rules of 'rapt approve' and 'rapt deliver' (§5) by calling the same
// flow and delivery functions.
//
// Model is a Bubble Tea v2 model with SetSize, for the workspace's sidebar
// slot; 'rapt inbox --tui' runs it alone, full screen. Everything it shows
// that someone else wrote goes through flow.Printable.
package inbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// Deps is what the model uses of the outside world. Open syncs the hub and
// returns my flow. Peek is a cheap look at what Open would read: a string
// that changes whenever Open would read something new (the hub's main on
// its remote, my drafts and deliveries); nil: every check opens. Check is
// the terminal check of 'rapt approve': it fails unless this process is
// the foreground job of its terminal. Drain discards what was typed ahead
// there. Editor is the command of my editor on a file, for the menu's
// Edit (edit.go): $VISUAL, $EDITOR, else this system's; nil: no editing
// here. Tick schedules the background loop's next check (tea.Tick if nil), and Now is
// the clock.
//
// Answer, which rapt ui sets too, hands an answer to my request that just
// arrived to my own Claude session waiting for it, with no deliver screen,
// unless the scanner flags something in it (delivery.Arrive), off the UI
// goroutine. It reports whether it did; if not, its row waits for the
// deliver screen. Nil: every answer does.
//
// Seen is what is not new to me, kept across sessions: by thread, the
// latest seq new to me when I last opened it, or its gate screen, or gave
// it (Saw records it); ok false: nothing is kept yet,
// so the first sync takes all it lists as seen. Saw records what I opened
// since, merged with what is kept. Nil: nothing is kept.
//
// Opened is which documents someone else wrote the reading screen showed
// me, kept across sessions: by hub path, the SHA-256 of the file it showed
// (KeepOpened records them, merged with what is kept). Only that clears
// "Agent read it" (ahead): Seen's seq also moves by the first sync, a
// gate screen or a Give, which show no document. ok false: nothing is kept
// yet, so the first sync learns what an older rapt left (learnOpened).
//
// Attend, which rapt ui sets, tells my own Claude session that a row newly
// needs me to act in rapt, off the UI goroutine, once per thread and seq:
// my draft waits for my OK, an answer for the deliver screen, a request
// whose agent stopped without a draft. Nil: no session is told.
//
// Hand, which rapt ui sets, hands a document I gave to my agent (give.go)
// to my own Claude session in a pane of the project on my side, waking it
// with rapt's fixed words, and reports the pane that took it (its
// RAPT_PANE, which then gets the focus: FocusPane); if none, the project's
// folder on this machine to open Claude in ("" for none). Nil: the person
// is told what to type in their Claude.
//
// Reply, which rapt ui sets, hands a reply to my document that just
// arrived to my own Claude session that drafted in the thread, with no
// one choosing it, unless the scanner flags something in it
// (delivery.ArriveDocument), off the UI goroutine. It reports whether it
// did, and if not why: "gone" (no such session waits) or "flagged". Nil:
// every reply waits for Give to agent.
type Deps struct {
	Open       func(context.Context) (*flow.Flow, error)
	Peek       func(context.Context) (string, error)
	Check      func() error
	Drain      func() error
	Editor     func(file string) (argv []string, err error)
	Tick       func(time.Duration, func(time.Time) tea.Msg) tea.Cmd
	Now        func() time.Time
	Answer     func(ctx context.Context, thread string, seq int) bool
	Seen       func() (seen map[string]int, ok bool)
	Saw        func(map[string]int)
	Opened     func() (opened map[string]string, ok bool)
	KeepOpened func(map[string]string)
	Attend     func(context.Context, Attention)
	Hand       func(context.Context, Handover) (pane, open string)
	Reply      func(context.Context, Handover) (ok bool, why string)
}

// Attention is what Deps.Attend tells: thread and seq, what I must do
// there (wake.Need's words: "send", "reply", "deliver" or "stopped"), the
// handle of the other side, the project asked, and the project on my side
// (the one asked, or the one I asked from; "" for none). Ref is an
// answer's number, "emma 7", "" for none and for my draft.
type Attention struct {
	Thread, Need, Ref    string
	Seq                  int
	Other, Project, Mine string
}

// Every is how often the background loop checks for something new: Peek,
// and Open only once it moved. Each failed sync doubles the wait, up to
// MaxWait, so a hub on a git host is not hammered; a good one starts again
// at Every.
const (
	Every   = 5 * time.Second
	MaxWait = 5 * time.Minute
)

// TickMsg is the background loop's tick. It checks for something new
// unless a sync is running or a gate screen is open or opening; then it
// waits for the next tick.
type TickMsg time.Time

// Notice is a line about what arrived, for the workspace's status bar
// (app.Noticer): "New request from Ada: Refund webhook", once per arrival.
type Notice string

func (n Notice) Notice() string { return string(n) }

// Alert says that rows need me that did not at the last look, for the
// workspace's bell and desktop notification (app.Alerter): rapt's words
// and project slugs only, "core-api: Ready: check and send".
type Alert string

func (a Alert) Alert() string { return string(a) }

// row is one item of the sidebar. Its kind: 'h' a group's heading, with
// the group as seq, 'D' my draft (approve), 'A' an answer to my request
// not delivered (deliver), 'R' a request or follow-up to answer, 't' a
// thread with nothing for me to do but read it, 'z' the CLOSED group's
// heading, which opens and folds it, 'i' the Invalid heading, 'x' an
// invalid message, never actionable; the TEAM section's (team.go), never
// selected: '-' the blank line above it, 'T' its heading, with the hub's
// name as label and the approved people as seq, 'p' a person, with their
// tree glyph as label.
// A thread has one item, the first of those it has. An item shows its
// thread's title, then what happens next for me, the other person and how
// long ago its thread last moved (groups.go); its project is in the
// details. Its state: a glyph's (needs, busy or done) and its status, what
// happens next for me, short and in full; all printable already. todo is
// what is left to do in
// my draft answer not finished yet, which Approve refuses and Edit
// finishes in my editor: "answer Q6"; "" for none. label is a heading's or an invalid
// message's text. ver is the seq of its latest state new to me: its own
// seq, or a thread's last message from the other side; 0 for none. other
// is the other side's handle, mine the project on my side, as Attention
// has them. at is its thread's latest activity: its newest message on the
// hub or draft of mine, which orders the rows, newest first. old: my draft
// is a request or follow-up an older rapt drafted, which never goes out
// (flow.OlderDraft): Delete is its one action.
type row struct {
	kind                byte
	at                  time.Time
	old                 bool
	label               string
	title, who, project string
	glyph               int
	status, full        string
	thread              string
	seq, ver            int
	other, mine         string
	num                 flow.Number // its thread's latest document's number, which the row shows; zero for none
	about               flow.Number // the number of the document its words on my agent, on one held for me or on an answer to deliver are about (number); zero for none
	with                string      // whose number num is, on a screen: "Emma"
	ref                 string      // give's number as the person types it: "emma 7"; "" for none
	todo                string
	given               bool      // the latest incoming document was given or delivered to my agent: a record holds it (delivery.Given)
	read                bool      // and my agent read it under that record, and all given with it: rapt_read's receipts hold them (delivery.Acked)
	several             bool      // it was given together with earlier documents (snapshot.with)
	pending             bool      // given, not read, and it is the thread's latest message, or one given with it is not read: what happens next is my agent's read (pending)
	arrived             bool      // that record is a reply's that came back by itself (delivery.Record.Arrived)
	traced              bool      // my agent read that document at its call, with no record of it then: rapt_read's trace holds it (delivery.Traced)
	grant               time.Time // when that record was made
	give                int       // a thread of documents': the seq of its latest document someone else wrote, not closed; 0 for none
	from, sum, path     string    // that document's sender, the SHA-256 of its file as read, and its hub path
	reply               bool      // that document replies to one of mine: it came after one, from the other side of the thread
	lead                string    // the name of who wrote a thread of documents' latest message
	origin              string    // the project its thread was opened from (its request's Ref), "" if unknown
	out                 bool      // its thread is mine, opened from my side (the Outbox): rows sets it
	mate
}

// The states, which with the status say a row's group (groups.go): needs
// me; busy, while the other side answers or something goes to my agent;
// done.
const (
	needs = iota
	busy
	done
)

// snapshot is what one sync read, at Peek's ver: by who opened them,
// the threads I opened (Outbox), those to my projects (Inbox), not
// shown so (rows groups them), and Invalid, each listed thread's checked
// messages and state, the thread panes laid out so far, and a notice for
// each message of my threads, by thread and seq.
type snapshot struct {
	dismissals flow.Dismissals

	at     time.Time
	ver    string
	secs   [3][]row
	views  map[string][]flow.Msg
	states map[string]message.Thread
	drafts map[string]message.Message // by thread, the draft of mine its row is about
	panes  map[string]*pane
	names  map[string]string // display names by handle, of the listed threads' people
	// earlier is, by thread I asked, the line on how many other threads of
	// mine to its project have an answer delivered to me ('rapt known').
	earlier map[string]string
	// ahead is, by thread, the documents someone else wrote that my agent
	// read at its call and I did not give it, in seq order; acked, the seq of
	// the last one it read under a record (delivery.Acked).
	ahead map[string][]flow.Msg
	acked map[string]int
	// held is, by thread of documents not closed, the documents someone else
	// wrote that are held for me and that I did not give (delivery.Held), in
	// seq order; late, the earlier ones among such that I gave and my agent
	// has not read; with, the earlier ones I gave together with the latest.
	held, late, with map[string][]flow.Msg
	numbers          *flow.Numbers // the documents' numbers on the hub
	team             team
	news             []news
	me               string // my handle
	err              error
}

// news is the notice of a thread's message at seq.
type news struct {
	thread string
	seq    int
	text   string
}

var (
	bold  = ansi.Style{}.Bold()
	faint = ansi.Style{}.Faint()
	rev   = ansi.Style{}.Reverse(true)
	red   = ansi.Style{}.ForegroundColor(ansi.Red)
)

// Model is the inbox.
type Model struct {
	ctx      context.Context
	deps     Deps
	w, h     int
	snap     snapshot
	synced   bool
	syncing  bool
	syncErr  string             // why the last sync failed
	opening  bool               // a gate screen is being opened
	gate     *gate              // the open gate screen, or nil
	cur      int                // the selected row
	scroll   int                // of the thread view
	invalid  bool               // the Invalid group is expanded
	closed   bool               // the CLOSED group is open
	parked   bool               // the selection is on the top heading, CLOSED's gone from under it, until I move it
	anchor   anchor             // where the thread just opened starts, or the title just opened stays, until I scroll it
	fold     *folds             // what the open thread shows in full; nil while none is open
	focused  bool               // the model has the input: its selection shows
	thread   bool               // the selected thread is open, in a narrow box
	zoom     bool               // it has the whole box, and in rapt ui the whole workspace
	pos      string             // how far down the open thread the screen is: "42%"
	cancel   bool               // the focus left while a gate screen was opening
	queries  int                // the terminal queries (DA1) sent, one per confirm line
	answers  int                // the terminal's answers to them so far, in order, and lost queries; never more than queries
	ticking  bool               // the spinners' loop has a tick scheduled
	again    bool               // sync again once the running sync ends: one was asked for meanwhile
	question *question          // a y/n question on the last line, or nil
	menu     *menu              // the actions menu, or nil
	editing  *editing           // my draft open in my editor, or nil
	help     bool               // the key list shows, until a key or a click
	full     string             // the thread that shows its exact text, not a person's view
	spin     int                // the spinners' frame
	seen     map[string]int     // what I opened: by thread, the latest seq new to me it showed (Deps.Seen)
	learn    bool               // nothing was kept: the first sync takes what it lists as seen
	opened   map[string]string  // the documents the reading screen showed me: by hub path, their SHA-256 (Deps.Opened)
	adopt    bool               // none was kept: the first sync learns those an older rapt left (learnOpened)
	needing  map[need]bool      // the rows that needed me at the last look; nil before the first sync
	handing  map[string]int     // the seq of each thread's answer Deps.Answer works on
	told     map[need]bool      // the rows Deps.Attend told my session of, by thread and seq
	giving   map[string]*giving // by thread, a document on its way to my agent, or waiting for it to read it (give.go)
	failed   map[string]int     // by thread, the seq of a document whose hand-over failed here: Retry tries again
	handNote handNote           // the note a hand-over set last, which settle clears once it no longer holds
	replying map[string]int     // by thread, the seq of a reply to my document Deps.Reply works on
	held     map[string]held    // by thread, a reply to my document Deps.Reply did not hand, and why
	note     string
	bad      bool // note is an error

	// By thread, my draft read to its last line on the reading screen at
	// this size, every character of it shown: the SHA-256 of its bytes
	// (pane.mine), which approve's popup counts as read when they are the
	// bytes it sends.
	reads map[string][32]byte

	recheckDismissals bool // the pending sync may predate a local deletion

	// The background loop's: the wait until its next check, and what
	// arrived with the last read that brought something.
	wait   time.Duration
	notice string
}

// New returns the inbox; Init starts its first sync.
func New(ctx context.Context, d Deps) *Model {
	if d.Tick == nil {
		d.Tick = tea.Tick
	}
	m := &Model{ctx: ctx, deps: d, w: 80, h: 24, focused: true, wait: Every, snap: snapshot{panes: map[string]*pane{}}, handing: map[string]int{}, told: map[need]bool{}, giving: map[string]*giving{}, failed: map[string]int{}, replying: map[string]int{}, held: map[string]held{}}
	if d.Seen != nil {
		ok := false
		m.seen, ok = d.Seen()
		m.learn = !ok
	}
	if m.seen == nil {
		m.seen = map[string]int{}
	}
	if d.Opened != nil {
		ok := false
		m.opened, ok = d.Opened()
		m.adopt = !ok
	}
	if m.opened == nil {
		m.opened = map[string]string{}
	}
	return m
}

// SetSize sets the box's size. A change closes approve's popup, or stops
// its drain, back to the approve screen, and what was read on it, or on
// the reading screen, counts no more: a click aimed at one of its buttons
// before the change must not land on another after it, nor the popup
// count text laid out for another width. Approve opens it again.
func (m *Model) SetSize(w, h int) {
	w, h = max(w, 1), max(h, 1)
	if w == m.w && h == m.h {
		return
	}
	if g := m.gate; g != nil && !g.deliver {
		if g.popOn(m.h) {
			g.note = "The window changed size: read to the end again, then choose Approve."
		}
		g.seen, g.saw, g.prior = [2]bool{}, [2]map[int]bool{}, false
		if g.mode == 'w' || g.mode == confirming {
			g.mode = 0
		}
		g.want = false
	}
	m.w, m.h, m.reads = w, h, nil
}

// DocumentProgress reports the last signed document and the last incoming
// document given to the agent in this snapshot. Drafts never advance the demo.
func (m *Model) DocumentProgress(thread string) (sent, given int) {
	for _, msg := range m.snap.states[thread].Messages {
		if msg.Kind == message.KindDocument {
			sent = msg.Seq
		}
	}
	for _, section := range m.snap.secs {
		for _, r := range section {
			if r.thread == thread && r.given && r.kind == 't' {
				return sent, r.give
			}
		}
	}
	return sent, 0
}

// Gated reports whether a gate screen is open: it takes every key.
func (m *Model) Gated() bool { return m.gate != nil }

// Focus says whether the model has the input, as in the workspace's
// sidebar slot (app.Sidebar).
// Losing it while a gate screen opens cancels that screen.
// Losing it closes the actions menu, and the reading screen's full screen.
func (m *Model) Focus(on bool) {
	m.focused, m.cancel = on, m.cancel || m.opening && !on
	if !on {
		m.setZoom(false)
		m.menu = nil
	}
}

// TakesEsc reports whether Esc is the inbox's own, to close its actions
// menu, a y/n line or the key list, not the workspace's (app.escTaker).
func (m *Model) TakesEsc() bool { return m.menu != nil || m.question != nil || m.help }

// Wide reports whether the inbox shows a panel beside its rows, an open
// thread or a gate screen: the workspace widens its slot beside the panes.
func (m *Model) Wide() bool { return m.gate != nil || m.thread }

// Full reports whether the reading screen has the whole workspace, the z
// key (app.fuller), and a gate screen opened from it too: what was read
// there counts at its width.
func (m *Model) Full() bool { return m.zoom }

// Takeover reports whether a gate screen is open: it keeps all input.
func (m *Model) Takeover() bool { return m.gate != nil }

// Close releases the approve lock an open gate screen or an edit holds,
// and removes the edit's file.
func (m *Model) Close() {
	m.closeGate("", nil)
	if m.editing != nil {
		m.editing.done()
		m.editing = nil
	}
}

func (m *Model) Init() tea.Cmd { return m.load(true) }

func (m *Model) tick() tea.Cmd {
	return m.deps.Tick(m.wait, func(t time.Time) tea.Msg { return TickMsg(t) })
}

// snapMsg ends a sync: what it read, or, same, that nothing moved since
// the last read. A poll is the loop's; its end schedules the next tick.
type snapMsg struct {
	snapshot
	poll, same bool
}

// sync reads the hub in the background now, as after my own send.
func (m *Model) sync() tea.Cmd { return m.load(false) }

// load reads the hub in the background, never while a gate screen is open
// or opening, so no refresh changes what a gate shows. One asked for while
// another runs follows it. A poll, the loop's, reads only once Peek moved.
func (m *Model) load(poll bool) tea.Cmd {
	if m.syncing || m.opening || m.gate != nil {
		if m.again = m.again || m.syncing && !poll; poll {
			return m.tick()
		}
		return nil
	}
	m.syncing = true
	ctx, d, last, skip := m.ctx, m.deps, m.snap.ver, poll && m.synced
	return func() tea.Msg {
		var ver string
		if d.Peek != nil {
			v, err := d.Peek(ctx)
			switch {
			case err != nil && poll:
				return snapMsg{snapshot{err: err}, poll, false}
			case err == nil && skip && v == last:
				return snapMsg{snapshot{at: d.Now()}, poll, true}
			}
			ver = v
		}
		f, err := d.Open(ctx)
		if err != nil {
			return snapMsg{snapshot{err: err}, poll, false}
		}
		s := read(f, d.Now())
		s.ver = ver
		return snapMsg{s, poll, false}
	}
}

// read builds the sidebar from what the flow verified.
func read(f *flow.Flow, now time.Time) snapshot {
	s := snapshot{at: now, views: map[string][]flow.Msg{}, states: map[string]message.Thread{}, drafts: map[string]message.Message{}, panes: map[string]*pane{}, names: map[string]string{}, earlier: map[string]string{}, ahead: map[string][]flow.Msg{}, acked: map[string]int{},
		held: map[string][]flow.Msg{}, late: map[string][]flow.Msg{}, with: map[string][]flow.Msg{}}
	// The numbers come from the hub's history, read beside its threads: it
	// takes a while the first time, on a hub with thousands of messages.
	numbered := make(chan error, 1)
	go func() {
		var err error
		s.numbers, err = f.Numbers()
		numbered <- err
	}()
	ds, err := f.Drafts.List()
	var reqs, answers, invalid, invalid2 []flow.Msg
	var threads []message.Thread
	if err == nil {
		reqs, answers, _, invalid, err = f.Inbox()
	}
	if err == nil {
		threads, invalid2, err = f.Status("")
	}
	nerr := <-numbered
	if s.err = cmp.Or(err, nerr); s.err != nil {
		return s
	}
	me := f.Me.Handle
	s.me = me
	theirs := map[string]int{} // by thread, its last message's seq from the other side
	latest := activity(threads, ds)
	name := func(h string) string {
		if _, ok := s.names[h]; !ok {
			s.names[h] = h
			if p, err := f.Reg.Person(h); err == nil && p.Current != nil {
				s.names[h] = p.Current.Card.Name
			}
		}
		return s.name(h)
	}
	for _, t := range threads {
		s.states[t.ID] = t
		name(other(t, me))
		for _, x := range t.Messages {
			if name(x.From); x.From != me {
				theirs[t.ID] = max(theirs[t.ID], x.Seq)
			}
			s.news = append(s.news, news{t.ID, x.Seq, s.notice(t, x, me)})
		}
	}
	delivered := map[string][]string{} // by project, my threads with an answer delivered to me
	for _, t := range threads {        // only threads I asked have deliveries
		if recs, _ := delivery.Of(delivery.Dir(f.Data), t.ID); len(recs) > 0 {
			delivered[t.Messages[0].To.Project] = append(delivered[t.Messages[0].To.Project], t.ID)
		}
	}
	for _, t := range threads {
		r := t.Messages[0]
		if n := len(slices.DeleteFunc(slices.Clone(delivered[r.To.Project]), func(id string) bool { return id == t.ID })); r.From == me && n > 0 {
			s.earlier[t.ID] = fmt.Sprintf("Earlier with %s: %d thread%s", r.To.Project, n, map[bool]string{true: "s"}[n != 1])
		}
	}
	// An item goes to the Inbox if its thread asks one of my projects, else
	// to the Outbox, a draft of a new request too. A thread's item is the first
	// it has of my draft, an answer to deliver, a request or follow-up to
	// answer, and the thread itself.
	item := func(kind byte, thread string, seq int, req message.Message, glyph int, status, full string) *row {
		if _, ok := s.views[thread]; ok {
			return nil
		}
		sec, who, mine := 0, "", req.Ref.Project
		if len(req.To.Owners) > 0 {
			who = req.To.Owners[0]
		}
		if t, ok := s.states[thread]; ok {
			if who, req, mine = other(t, me), t.Messages[0], t.Messages[0].Ref.Project; req.From != me {
				sec, mine = 1, req.To.Project
			}
		}
		_, s.views[thread], _ = f.Thread(thread)
		if s.unnumbered(thread) { // it came since: another rapt of mine synced meanwhile
			if n, err := f.Numbers(); err == nil {
				s.numbers = n
			}
		}
		r := row{kind: kind, at: latest[thread], title: title(req), project: one(req.To.Project), origin: one(req.Ref.Project), glyph: glyph, status: status, full: full, thread: thread, seq: seq, ver: seq, other: who, mine: mine}
		if who != "" {
			r.who = name(who)
		}
		if r.num = s.numbers.Latest(s.views[thread]); r.num.N > 0 {
			r.with = one(s.numbers.Who(r.num))
		}
		var last flow.Msg // their latest document
		t := s.states[thread]
		open := len(t.Messages) > 0 && t.Messages[0].Kind == message.KindDocument && t.State != message.StateClosed
		type gift struct { // one I gave
			x     flow.Msg
			grant time.Time
			read  bool
		}
		var gifts []gift
		recs, _ := delivery.Of(delivery.Dir(f.Data), thread)
		rs, _ := delivery.Receipts(f.Data, thread)
		traces, _ := delivery.Traces(f.Data, thread)
		for _, x := range s.views[thread] {
			if x.Err != nil || x.Msg.Kind != message.KindDocument || x.Msg.From == me {
				continue
			}
			last, r.given, r.read, r.arrived, r.grant, r.traced = x, false, false, false, time.Time{}, delivery.Traced(traces, x, me)
			if i := slices.IndexFunc(recs, func(d delivery.Record) bool { return delivery.Given([]delivery.Record{d}, x) }); i >= 0 {
				r.given, r.read, r.grant, r.arrived = true, delivery.Acked(rs, recs[i], me), recs[i].Delivered, recs[i].Arrived
			}
			if r.read {
				s.acked[thread] = x.Msg.Seq
			}
			if r.given && !r.arrived {
				gifts = append(gifts, gift{x, r.grant, r.read})
			} else if open && !r.given && delivery.Held(x) {
				s.held[thread] = append(s.held[thread], x)
			}
			if r.traced && (!r.given || r.arrived) {
				s.ahead[thread] = append(s.ahead[thread], x)
			}
		}
		behind := false // one given with the latest is not read
		for _, g := range gifts {
			if g.x.Msg.Seq == last.Msg.Seq || !open {
				continue
			}
			if !g.read && delivery.Held(g.x) {
				s.late[thread] = append(s.late[thread], g.x)
			}
			if r.given && !r.arrived && g.grant.Equal(r.grant) { // one choice records all it gives at one time (delivery.Give)
				s.with[thread] = append(s.with[thread], g.x)
				r.several, behind = true, behind || !g.read
			}
		}
		r.read = r.read && !behind
		if open {
			r.give, r.from, r.sum, r.path, r.about = last.Msg.Seq, last.Msg.From, last.Sum, last.Path, s.numbers.Of(last.Path)
			r.ref = s.numbers.Ref(r.about)
		}
		if kind == 't' {
			r.ver = theirs[thread]
			r.glyph, r.status, r.full = settled(s.states[thread].State, sec == 0, r.who)
			if t.Messages[0].Kind == message.KindDocument {
				r.glyph, r.status, r.full = documents(t, me, name, r.read)
				if r.given && !r.read && open && (behind || r.status == "new" || r.status == "replied") {
					r.pending = true
					r.glyph, r.status, r.full = pending(r, now, false, false)
				}
				r.lead = name(t.Messages[len(t.Messages)-1].From)
				if open {
					r.reply = otherSide(t, me, last.Msg.From) && slices.ContainsFunc(t.Messages, func(x message.Message) bool {
						return x.Kind == message.KindDocument && x.From == me && x.Seq < last.Msg.Seq
					})
				}
			}
		}
		s.secs[sec] = append(s.secs[sec], r)
		return &s.secs[sec][len(s.secs[sec])-1]
	}
	// A thread may hold two of my drafts: only the first gets its row.
	for _, d := range ds {
		switch err := f.Unfinished(d); {
		case flow.OlderDraft(d) != nil:
			if r := item('D', d.Thread, d.Seq, d, needs, "delete it", "Drafted by an older rapt: delete it and draft a document instead"); r != nil {
				r.todo, r.old = "delete it", true
				s.drafts[d.Thread] = d
			}
		case errors.Is(err, flow.ErrPending):
			status, full := unfinished(d)
			if r := item('D', d.Thread, d.Seq, d, needs, status, full); r != nil {
				r.todo = status
				s.drafts[d.Thread] = d
			}
		case err != nil:
			if item('D', d.Thread, d.Seq, d, needs, "can't check", "Could not check the draft: "+one(err.Error())) != nil {
				s.drafts[d.Thread] = d
			}
		case d.Kind == message.KindDocument:
			if item('D', d.Thread, d.Seq, d, needs, "not sent yet", "Your document, not sent yet") != nil {
				s.drafts[d.Thread] = d
			}
		default:
			if item('D', d.Thread, d.Seq, d, needs, "check and send", "Ready: check and send") != nil {
				s.drafts[d.Thread] = d
			}
		}
	}
	for _, a := range answers {
		recs, _ := delivery.Of(delivery.Dir(f.Data), a.Msg.Thread)
		if !slices.ContainsFunc(recs, func(r delivery.Record) bool { return r.Path == a.Path && r.SHA256 == a.Sum }) {
			status, full := "deliver", "Answer arrived: deliver it to your Claude"
			if _, msgs, err := f.Thread(a.Msg.Thread); err == nil {
				if of, ok := flow.CorrectsIn(a.Msg, msgs); ok {
					// By its Ref, not its Label: rapt_setup tells my agent
					// this as rapt's own words (Waiting), with no name a
					// person chose.
					was := fmt.Sprintf("seq %d", of.Seq)
					if i := slices.IndexFunc(msgs, func(m flow.Msg) bool { return m.Err == nil && m.Msg.ID == of.ID }); i >= 0 {
						was = cmp.Or(s.numbers.Ref(s.numbers.Of(msgs[i].Path)), was)
					}
					status, full = "deliver correction", "Corrected answer arrived, replacing "+was+": deliver it to your Claude"
				}
			}
			if r := item('A', a.Msg.Thread, a.Msg.Seq, a.Msg, needs, status, full); r != nil {
				r.about = s.numbers.Of(a.Path) // my follow-up may have come after it
			}
		}
	}
	for _, r := range reqs {
		// Asked by an older rapt: read here, answered with a document, in
		// a thread of its own.
		item('R', r.Msg.Thread, r.Msg.Seq, r.Msg, needs, "asked", name(r.Msg.From)+" used the old format. Both need v0.2+ for new documents.")
	}
	for _, t := range threads {
		item('t', t.ID, 0, t.Messages[0], 0, "", "")
	}
	s.dismissals = f.Dismissals()
	s.filterDismissed()
	s.team = readTeam(f)
	seen := map[string]bool{}
	for _, x := range append(invalid, invalid2...) {
		if l := one(x.Path + ": " + x.Err.Error()); !seen[l] {
			seen[l] = true
			s.secs[2] = append(s.secs[2], row{kind: 'x', label: l})
		}
	}
	return s
}

// unnumbered reports whether thread has a valid message that counts and has
// no number in s.
func (s snapshot) unnumbered(thread string) bool {
	return slices.ContainsFunc(s.views[thread], func(x flow.Msg) bool {
		return x.Err == nil && x.Msg.Kind != message.KindNote && x.Msg.Kind != message.KindClose && s.numbers.Of(x.Path).N == 0
	})
}

// pathOf is the hub path of the valid message at seq of thread, "" if none.
func (s snapshot) pathOf(thread string, seq int) string {
	for _, x := range s.views[thread] {
		if x.Err == nil && x.Msg.Seq == seq {
			return x.Path
		}
	}
	return ""
}

// activity is, by thread, its latest activity: the newest Created of its
// messages on the hub (threads) and of my drafts in it (ds), a new
// request's draft too.
func activity(threads []message.Thread, ds []message.Message) map[string]time.Time {
	at := map[string]time.Time{}
	note := func(thread string, t time.Time) {
		if t.After(at[thread]) {
			at[thread] = t
		}
	}
	for _, t := range threads {
		for _, x := range t.Messages {
			note(t.ID, x.Created)
		}
	}
	for _, d := range ds {
		note(d.Thread, d.Created)
	}
	return at
}

// settled is the glyph and status, short and in full, of a thread in
// state st with nothing for me to do, in plain words for me: asked, I
// asked it, so its answers were delivered to my Claude, else it would have
// one to deliver; who, the other person's name. Waiting for an answer is
// said only to the one who asked.
func settled(st message.State, asked bool, who string) (glyph int, status, full string) {
	who = cmp.Or(who, "them")
	switch {
	case st == message.StateClosed:
		return done, "closed", "Closed"
	case st == message.StateOpen && asked:
		return busy, "waiting for " + who, "At " + who + "'s side: waiting for the answer"
	case st == message.StateOpen:
		return busy, "not answered", "Not answered yet"
	case st == message.StatePartly && asked:
		return done, "answered in part", "Answered in part, in your Claude"
	case st == message.StatePartly:
		return done, "answered in part", "You answered part of it"
	case asked:
		return done, "in your Claude", "In your Claude"
	}
	return done, "answered", "You answered it"
}

// documents is the glyph and status, short and in full, of t, a thread of
// documents, with no draft of mine, in plain words for me, by its latest
// message of any kind: closed; mine, waiting for the other side's reply;
// theirs, a document my agent read (given: rapt_read's receipt holds it);
// or theirs, which needs me:
// a note, their first document, or a reply to a document of mine. name
// gives a handle's name.
func documents(t message.Thread, me string, name func(string) string, given bool) (glyph int, status, full string) {
	last := t.Messages[len(t.Messages)-1]
	mine := slices.ContainsFunc(t.Messages, func(x message.Message) bool { return x.Kind == message.KindDocument && x.From == me })
	switch who := name(other(t, me)); {
	case t.State == message.StateClosed:
		return done, "closed", "Closed"
	case last.From == me:
		return busy, "waiting for " + who, "Sent · waiting for " + who + "'s reply"
	case last.Kind != message.KindDocument:
		return needs, "note", name(last.From) + " wrote a note"
	case given:
		return done, "with your agent", "With your agent"
	case mine:
		return needs, "replied", name(last.From) + " replied"
	}
	return needs, "new", "New document from " + name(last.From)
}

// unfinished is the status, short and in full, of d, my draft answer that
// is not finished (flow.Pending): the questions left to me, if it names
// them.
func unfinished(d message.Message) (status, full string) {
	left, _ := flow.Left(d)
	var qs []string
	for _, q := range left {
		qs = append(qs, fmt.Sprint("Q", q))
	}
	switch n := len(qs); {
	case n == 1:
		return "answer " + qs[0], qs[0] + " needs your answer"
	case n > 1:
		return "answer " + strings.Join(qs, ", "), strings.Join(qs[:n-1], ", ") + " and " + qs[n-1] + " need your answer"
	}
	return "finish answer", "Your answer is not finished"
}

// title is what a row calls req's thread: its "# " title line, else its
// first question, else the project asked.
func title(req message.Message) string {
	for l := range strings.Lines(req.Body) {
		if t, ok := strings.CutPrefix(l, "# "); ok && strings.TrimSpace(t) != "" {
			return one(strings.TrimSpace(t))
		}
	}
	for _, l := range flow.Summary(req, message.Message{}, func(h string) string { return h }) {
		if l.Lead != "  " { // a question: "  1. "
			return l.Text
		}
	}
	return one(req.To.Project)
}

// name is handle's display name, as its people card has it, else the
// handle, as one printable line.
func (s snapshot) name(handle string) string { return one(cmp.Or(s.names[handle], handle)) }

// now is the clock's time, Deps.Now's if set.
func (m *Model) now() time.Time {
	if m.deps.Now != nil {
		return m.deps.Now()
	}
	return time.Now()
}

// name is handle's display name (snapshot.name).
func (m *Model) name(handle string) string { return m.snap.name(handle) }

// other is the person on the other side of t from me: the asker, or, in a
// thread I asked, the project's first owner.
func other(t message.Thread, me string) string {
	req := t.Messages[0]
	if req.From != me || len(req.To.Owners) == 0 {
		return req.From
	}
	return req.To.Owners[0]
}

// notice is what x, a message of t, says when it arrives: who sent what,
// and, unless I did, the thread's title.
func (s snapshot) notice(t message.Thread, x message.Message, me string) string {
	who, ti := s.name(other(t, me)), title(t.Messages[0])
	if x.From == me {
		what := map[message.Kind]string{message.KindFollowup: "follow-up", message.KindClose: "closing note"}[x.Kind]
		if _, ok := flow.Corrects(x, t.Messages); ok {
			what = "corrected answer"
		}
		return fmt.Sprintf("Your %s to %s was sent", cmp.Or(what, string(x.Kind)), who)
	}
	who = s.name(x.From)
	switch x.Kind {
	case message.KindRequest:
		return fmt.Sprintf("New request from %s: %s", who, ti)
	case message.KindFollowup:
		return fmt.Sprintf("Follow-up from %s: %s", who, ti)
	case message.KindAnswer:
		if _, ok := flow.Corrects(x, t.Messages); ok {
			return fmt.Sprintf("%s corrected an answer: %s", who, ti)
		}
		return fmt.Sprintf("%s answered: %s", who, ti)
	case message.KindClose:
		return fmt.Sprintf("%s closed the thread: %s", who, ti)
	case message.KindDocument:
		if x.Opens() {
			return fmt.Sprintf("New document from %s: %s", who, ti)
		}
		return fmt.Sprintf("%s replied: %s", who, ti)
	}
	return fmt.Sprintf("Note from %s: %s", who, ti)
}

// arrived notes what ns holds that the last read did not: in the status
// line until a key or a click here, and as a Notice for the workspace's.
// The first read only learns what is there.
func (m *Model) arrived(ns []news) tea.Cmd {
	if !m.synced {
		return nil
	}
	old := map[news]bool{}
	for _, n := range m.snap.news {
		old[news{n.thread, n.seq, ""}] = true
	}
	var lines []string
	for _, n := range ns {
		if !old[news{n.thread, n.seq, ""}] {
			lines = append(lines, n.text)
		}
	}
	if len(lines) == 0 {
		return nil
	}
	m.notice = strings.Join(lines, " · ")
	n := Notice(m.notice)
	return func() tea.Msg { return n }
}

// one is s as one printable line.
func one(s string) string { return strings.ReplaceAll(flow.Printable(s), "\n", " ") }

// item reports whether r is an item: a thread's row.
func (r row) item() bool { return strings.IndexByte("hzix-Tp", r.kind) < 0 }

// pick reports whether r can be selected: not a heading nor the TEAM
// section's.
func (r row) pick() bool { return strings.IndexByte("h-Tp", r.kind) < 0 }

// state is r with the glyph and status of what works on it now: a document
// I gave, or that came back to my Claude, on its way to my agent, waiting
// for it to read it, or not read (pending); a reply to mine going to my
// Claude, or why it did not; and an answer while Answer hands it to my
// session. A document only my agent read comes before all that needs
// nothing of me (readAhead).
func (m *Model) state(r row) row {
	if r.kind == 't' && r.give > 0 {
		switch g := m.live(r); {
		case g != nil && g.queued:
			r.glyph, r.status, r.full = waitingFor(r, m.deps.Hand == nil)
		case g != nil:
			r.glyph, r.status, r.full = busy, "connecting", "Connecting to your agent…"
		case r.pending || r.given && !r.read && m.failed[r.thread] == r.give:
			if r.glyph, r.status, r.full = pending(r, m.now(), m.failed[r.thread] == r.give, m.deps.Hand == nil); r.glyph == needs && r.arrived && r.traced {
				r.glyph, r.status, r.full = done, "with your agent", "With your agent"+drafterUnread // another of my sessions read it: nothing failed
			}
		case r.traced && !r.given && (r.status == "new" || r.status == "replied"):
			r.glyph, r.status, r.full = done, "with your agent", "With your agent"
		}
	}
	if s, ok := m.replying[r.thread]; ok && s == r.give && r.kind == 't' {
		r.glyph, r.status, r.full = busy, "connecting", "Connecting to your agent…"
	}
	if h, ok := m.held[r.thread]; ok && h.seq == r.give && r.kind == 't' && r.glyph == needs && r.status == "replied" {
		if r.mine == "" {
			h.why = cmp.Or(map[string]string{"gone": "none"}[h.why], h.why)
		}
		r.full += map[string]string{
			"none":    " · give it to your agent",
			"gone":    " · no Claude of yours in " + r.mine + " is waiting for rapt: give it to your agent",
			"flagged": " · the scanner flagged it: read it, then give it to your agent",
		}[h.why]
	}
	if s, ok := m.handing[r.thread]; ok && s == r.seq && r.kind == 'A' {
		r.glyph, r.status, r.full = busy, "to your Claude", "Going to your Claude"
	}
	if r.kind == 'D' && r.give > 0 { // my draft comes first: what I gave meanwhile is said in full
		switch {
		case m.live(r) != nil:
			r.full += " · what you gave is on its way to your agent"
		case m.retriable(r):
			r.full += " · your agent did not read what you gave it: choose Retry"
		}
	}
	return m.snap.holding(m.readAhead(r), m.toHold(r))
}

var (
	yellow = ansi.Style{}.ForegroundColor(ansi.Yellow)
	green  = ansi.Style{}.ForegroundColor(ansi.Green)
	spin   = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
)

// Selected is the thread and seq of the selected row, "" and 0 if it has
// none: what the rows' text does not name, for tests.
func (m *Model) Selected() (thread string, seq int) {
	r := m.selected()
	return r.thread, r.seq
}

// move moves the selection by d rows, past headings.
func (m *Model) move(d int) {
	rows := m.rows()
	for i := m.cur + d; i >= 0 && i < len(rows); i += d {
		if rows[i].pick() {
			m.cur, m.scroll, m.parked = i, 0, false
			return
		}
	}
}

func (m *Model) Update(msg tea.Msg) (_ tea.Model, cmd tea.Cmd) {
	defer func() { cmd = tea.Batch(cmd, m.alert()) }()
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.SetSize(msg.Width, msg.Height)
	case TickMsg:
		return m, m.load(true)
	case snapMsg:
		m.syncing = false
		if m.recheckDismissals {
			m.recheckDismissals = false
			msg.filterDismissed()
		}
		if m.again {
			m.again, cmd = false, m.sync()
		}
		if msg.err != nil {
			m.syncErr, m.wait = msg.err.Error(), min(2*m.wait, MaxWait)
		} else {
			m.syncErr, m.wait = "", Every
		}
		if msg.poll {
			cmd = tea.Batch(cmd, m.tick())
		}
		if msg.same {
			m.snap.at = msg.at
		}
		if msg.err != nil || msg.same {
			return m, cmd
		}
		sel, picked := m.selected(), slices.ContainsFunc(m.rows(), row.pick)
		if m.learn {
			m.learn = false
			m.learnSeen(msg.snapshot)
		}
		if m.adopt {
			m.adopt = false
			m.learnOpened(msg.snapshot)
		}
		cmd = tea.Batch(cmd, m.arrived(msg.news))
		old, first := m.snap, !m.synced
		m.snap, m.synced = msg.snapshot, true
		m.settle()
		if !first {
			cmd = tea.Batch(cmd, m.route(old))
		}
		cmd = tea.Batch(cmd, m.spinTick()) // its spinners turn
		// The same row, else one of the same thread: its draft, once an
		// agent's lands.
		if m.folded(sel.thread) { // the selected thread closed: CLOSED opens, the selection stays on it
			m.closed = true
		}
		// CLOSED's or Invalid's heading, whose count may change: the same
		// kind; gone, the top heading, where the selection stays parked,
		// sync after sync, until I move it: Enter opens no thread I did not
		// choose. Parked on an empty list, the first row to arrive is
		// selected, as at the start.
		m.parked = m.parked && picked
		heading := sel.thread == "" && (sel.kind == 'z' || sel.kind == 'i' || m.parked)
		rows := m.rows()
		if i := slices.Index(rows, sel); i >= 0 {
			m.cur = i
		} else if heading {
			i = slices.IndexFunc(rows, func(r row) bool { return r.kind == sel.kind })
			m.cur, m.parked = max(i, 0), m.parked || i < 0
		} else {
			m.cur = max(slices.IndexFunc(rows, func(r row) bool { return sel.thread != "" && r.thread == sel.thread }), 0)
		}
		if sel.thread != "" && m.selected().thread != sel.thread {
			m.closeThread()
		}
		if !m.rows()[m.cur].pick() && !heading {
			m.move(1)
		}
		return m, cmd
	case spinTicked:
		return m, m.ticked()
	case handed:
		defer m.keep(m.selected()) // its row changes group: the selection stays on its thread
		if msg.ok {
			return m, m.sync() // its row shows it delivered
		}
		delete(m.handing, msg.thread) // it waits for the deliver screen
		return m, nil
	case editReady, edited, editSaved, deleted:
		return m, m.editMsg(msg)
	case gave:
		defer m.keep(m.selected())
		return m, m.gaveMsg(msg)
	case handMsg:
		defer m.keep(m.selected())
		return m, m.handEnd(msg)
	case replied:
		defer m.keep(m.selected())
		return m, m.repliedMsg(msg)
	case tea.KeyPressMsg:
		if m.notice = ""; m.menu != nil {
			cmd, press := m.menuKey(msg.String())
			if press != "" && m.gate != nil { // the gate's actions: its key, pressed on the terminal
				return m.Update(tea.KeyPressMsg{Code: []rune(press)[0], Text: press})
			}
			return m, cmd
		} else if m.gate != nil {
			return m, m.gateKey(msg)
		} else if m.help {
			m.help = false
			return m, nil
		} else if a := m.question; a != nil {
			if m.question = nil; msg.String() == "y" {
				return m, a.yes()
			}
			return m, nil
		}
		return m, m.key(msg.String())
	case tea.MouseClickMsg:
		if m.notice = ""; m.help && m.gate == nil {
			m.help = false
			return m, nil
		}
		switch c := msg.Mouse(); {
		case m.gate != nil && m.gate.popOn(m.h):
			return m, m.dialogClick(c)
		case m.menu != nil:
			cmd, press := m.menuClick(c)
			if press != "" && m.gate != nil { // the gate's actions: its key, pressed on the terminal
				return m.Update(tea.KeyPressMsg{Code: []rune(press)[0], Text: press})
			}
			return m, cmd
		case c.Button == tea.MouseRight:
			return m, m.rightClick(c)
		}
		switch k := m.click(msg.Mouse()); {
		case k == "":
		case m.gate != nil || m.question != nil:
			// A click on a gate's or a question's button is its key,
			// pressed on the terminal.
			return m.Update(tea.KeyPressMsg{Code: []rune(k)[0], Text: k})
		default:
			return m, m.key(k)
		}
	case tea.MouseWheelMsg:
		if m.menu == nil {
			return m, m.wheel(msg.Mouse())
		}
	case tea.MouseMotionMsg: // only the menu's hover: any other motion changes nothing
		if m.menu != nil && m.menu.hover(msg.Mouse(), m.w, m.h) {
			return m, nil
		}
	default:
		return m, m.gateMsg(msg)
	}
	return m, nil
}

// key acts on a key pressed, or a click's (row: a left click on a row).
// On the rows, up and down select, Enter or a click opens the row on the
// reading screen, m opens its actions menu. On the reading screen the
// arrows, PgUp, PgDn, Home and End scroll, Tab and Shift+Tab select a
// heading, Enter or Space opens or folds the title selected, m, or Enter
// with none, opens the menu, z gives it the whole screen, and Esc takes it
// back from that, then to the rows.
func (m *Model) key(k string) tea.Cmd {
	if m.thread && k != "row" {
		page := max(m.body()-1, 1)
		switch k {
		case "up", "k", "down", "j", "pgup", "pgdown":
			m.scroll = max(m.scroll+map[string]int{"up": -1, "k": -1, "down": 1, "j": 1, "pgup": -page, "pgdown": page}[k], 0)
		case "home":
			m.scroll = 0
		case "end":
			m.scroll = 1 << 30 // the view keeps it to the last screen
		case "tab":
			m.step(1)
		case "shift+tab":
			m.step(-1)
		case "enter", "space":
			if h, ok := m.chosen(m.selected()); ok && h.fold {
				m.toggle(m.selected(), h)
			} else if k == "enter" {
				m.menuHere()
			}
		case "m":
			m.menuHere()
		case "f":
			m.fullText()
		case "?":
			m.help = true
		case "z":
			m.setZoom(!m.zoom)
		case "esc", "q", "back":
			if m.zoom && k == "esc" {
				m.setZoom(false)
				break
			}
			m.closeThread()
		}
		return nil
	}
	switch k {
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "pgup", "pgdown":
		m.scroll = max(m.scroll+map[string]int{"pgup": -1, "pgdown": 1}[k]*(m.h-2), 0)
	case "f":
		m.fullText()
	case "?":
		m.help = true
	case "m":
		m.menuHere()
	case "enter", "row":
		return m.act("open")
	}
	return nil
}

// act does what an item of the actions menu (items) does on the selected
// row: open it on the reading screen; open the approve or deliver screen,
// which shows the confirm line once all of it was read; edit or delete my
// draft; give a document to my agent, or hand it over again when it was
// not read (Retry).
func (m *Model) act(k string) tea.Cmd {
	if m.gate != nil || m.opening { // never under a gate screen, open or opening
		return nil
	}
	r := m.selected()
	switch k {
	case "open":
		switch {
		case r.kind == 'i':
			m.invalid = !m.invalid
		case r.kind == 'z':
			m.closed = !m.closed
		case r.thread != "":
			defer m.keep(r) // one my agent read before me moves to WITH AGENT
			m.openThread(r)
		}
	case "approve", "deliver":
		if !m.opening && (k == "approve" && r.kind == 'D' && r.todo == "" || k == "deliver" && r.kind == 'A') {
			m.saw(r)
			m.opening, m.cancel, m.note, m.bad = true, false, "opening "+r.title+"…", false
			return m.open(r.kind == 'A', r.thread, r.seq, 'a')
		}
	case "edit":
		if r.kind == 'D' {
			m.saw(r)
			return m.startEdit(r.thread, r.seq, r.title)
		}
	case "delete": // the draft the row shows, and only as it was read
		if seen, ok := m.snap.drafts[r.thread]; ok && r.kind == 'D' {
			m.question = &question{"Delete this draft?", func() tea.Cmd { return m.deleteDraft(seen) }}
		}
	case "give":
		if m.givable(r) && m.giving[r.thread] == nil {
			defer m.keep(r)                       // going to my agent, it moves to WAITING
			if xs := m.unopened(r); len(xs) > 0 { // held, and not seen as it is: shown first, not given
				m.openThread(r, xs...)
				what := "This document is"
				if len(xs) > 1 {
					what = fmt.Sprintf("%d documents here are", len(xs))
				}
				m.note, m.bad = what+" held for you: read first, then choose "+m.giveWords(r)+" again (m).", false
				return nil
			}
			m.saw(r)
			return m.give(r)
		}
	case "retry": // the same record, handed over again: nothing more to read or give
		if m.retriable(r) {
			defer m.keep(r) // going to my agent again, it moves to WAITING
			m.saw(r)
			return m.retryGive(r)
		}
	}
	return nil
}

// threadView is the lines of the selected row's thread from line top, at
// most n of them, w columns wide, the last one naming what is below that a
// long text would hide (pane.below); for an invalid message, its path and
// why it is invalid.
func (m *Model) threadView(r row, top, n, w int) []string {
	if r.kind == 'x' {
		return strings.Split(ansi.Hardwrap(r.label, w, true), "\n")
	}
	if r.thread == "" {
		return nil
	}
	p := m.pane(r, w)
	if a := m.anchor; a.thread != "" {
		if a.thread != r.thread || a.at >= 0 && a.at != top { // another thread, or scrolled since
			m.anchor = anchor{}
		} else if a.place.n > 0 {
			top, _ = p.lineOf(a.place)
		} else if l, ok := p.find(a.key); ok && a.row >= 0 {
			top = max(l-a.row, 0)
		} else if ok {
			top = map[bool]int{true: l}[l > n/2 || n-l < leastBody]
		}
	}
	p.fill(top + n)
	m.scroll = min(top, max(len(p.lines)-n, 0))
	if m.anchor.thread != "" {
		m.anchor.at = m.scroll
	}
	if p.whole && p.done() && m.scroll+n >= len(p.lines) && m.menu == nil { // my draft's last line shows, and every character of it
		if m.reads == nil {
			m.reads = map[string][32]byte{}
		}
		m.reads[r.thread] = p.mine
	}
	lines := slices.Clone(p.lines[m.scroll:min(len(p.lines), m.scroll+n)])
	if h, ok := m.chosen(r); ok && h.line-m.scroll < len(lines) {
		lines[h.line-m.scroll] = rev.Styled(pad(ansi.Strip(lines[h.line-m.scroll]), p.w))
	}
	last := m.scroll + len(lines)
	if h, ok := p.foot(m.scroll, n); ok {
		lines[n-1] = belowLine(h, p.w)
		last--
	}
	m.pos = p.far(last)
	if in := (w - p.w) / 2; m.zoom && in > 0 { // the document in the middle of a wide screen
		for i, l := range lines {
			lines[i] = strings.Repeat(" ", in) + l
		}
	}
	return lines
}

// pane is r's thread's pane for a screen w columns wide, laid out as far as
// it was: a document no wider than docW.
func (m *Model) pane(r row, w int) *pane {
	p, full, head := m.snap.panes[r.thread], m.full == r.thread, m.state(r).full
	room := w
	if !full {
		if w = min(w, docW); m.zoom {
			room -= (room - w) / 2 // it starts in the middle (threadView)
		}
	}
	f, keep := m.foldOf(r), recent(m.h)
	if p == nil || p.w != w || p.room != room || p.full != full || p.head != head || p.fold != f || f != nil && p.gen != f.gen || p.keep != keep {
		var d *message.Message
		if dr, ok := m.snap.drafts[r.thread]; ok && r.kind == 'D' {
			d = &dr
		}
		how := f
		if how == nil {
			how = m.snap.foldsOf(r.thread)
		}
		p = newPane(m.snap, r, m.itemsOf(r, how), keep, how.all, d, w, room, full, head)
		p.fold, p.gen = f, how.gen
		m.snap.panes[r.thread] = p
	}
	return p
}

// paneW is how wide the reading screen is: beside the rows, or alone.
func (m *Model) paneW() int {
	if side := m.side(); side < m.w {
		return m.w - side - 1
	}
	return m.w
}

// openThread shows r's thread on the reading screen: its latest document in
// full, the earlier ones as titles, but for first, which show in full too
// and where it starts then. It records what it shows.
func (m *Model) openThread(r row, first ...flow.Msg) {
	f := m.snap.foldsOf(r.thread)
	at := f.latest
	for i, x := range first {
		if f.open[x.Path] = true; i == 0 {
			at = x.Path
		}
	}
	m.fold, m.thread, m.scroll, m.anchor = f, true, 0, anchor{}
	if at != "" {
		m.anchor = anchor{thread: r.thread, key: at, row: -1, at: -1}
	}
	m.saw(r)
	m.keepOpened(r.thread)
}

// anchor keeps the heading key of a thread on line row of the reading
// screen, found again at each width (a resize, the workspace widening its
// slot) for as long as the person has not scrolled it: at is the scroll it
// left, -1 before it is shown. With row -1 the thread just opened: it starts
// at its top while the heading is in the screen's upper half with room for
// some text under it, else at the heading. With a place, that line of its
// text is the top one instead (setZoom).
type anchor struct {
	thread, key string
	row, at     int
	place       place
}

// View is the box's lines, the actions menu over them while it is open.
// Its mouse mode asks for every motion of the pointer while the menu is
// open, for its hover, and is left unset otherwise: the workspace's, or
// the terminal's for rapt inbox --tui, reports clicks.
func (m *Model) View() tea.View {
	v := m.view()
	if m.menu != nil {
		v = m.menu.over(v, m.w, m.h)
	}
	tv := tea.NewView(v)
	if m.menu != nil {
		tv.MouseMode = tea.MouseModeAllMotion
	}
	return tv
}

// view is the box's lines: the gate screen, the key list, or the rows with
// the reading screen beside them, or alone in a narrow box, and the foot.
func (m *Model) view() string {
	if m.gate != nil {
		return m.gate.view(m.w, m.h, m.answers >= m.gate.fence)
	} else if m.help {
		lines := append(slices.Clone(inboxKeys), make([]string, m.h)...)[:m.h-1]
		for i := range lines {
			lines[i] = fit(lines[i], m.w)
		}
		return strings.Join(append(lines, bold.Styled(fit("Any key closes this list.", m.w))), "\n")
	}
	rows, side, foot := m.rows(), m.side(), m.foot()
	body := m.h - len(foot)
	if m.thread && side == m.w && m.synced && m.cur < len(rows) { // the reading screen alone
		lines := append(m.threadView(rows[m.cur], m.scroll, body, m.w), make([]string, body)...)[:body]
		foot = m.foot() // with where it is now
		for i := range lines {
			lines[i] = fit(lines[i], m.w)
		}
		return strings.Join(append(lines, foot...), "\n")
	}
	var right []string
	if !m.synced && m.syncErr != "" {
		rows = nil
		for _, l := range strings.Split(ansi.Wrap(one(m.syncErr), side-1, ""), "\n") {
			rows = append(rows, row{kind: 'x', label: l})
		}
	} else if side < m.w && m.cur < len(rows) {
		right = m.threadView(rows[m.cur], m.scroll, body, m.w-side-1)
		foot = m.foot()
	}
	top := 0
	if m.synced {
		top = m.top(body)
	}
	rows = fitTeam(rows, top+body)
	// Only the rows on screen are drawn: from the one holding line top.
	lines := map[int]string{}
	off := offsets(rows)
	for n := max(sort.SearchInts(off, top+1)-1, 0); n < len(rows) && off[n] < top+body; n++ {
		for i, l := range m.line(rows[n], side-1, n == m.cur && m.focused && m.synced) {
			lines[off[n]+i] = l
		}
	}
	var b strings.Builder
	for i := range body {
		l := lines[top+i]
		b.WriteString(pad(l, side))
		if i < len(right) {
			b.WriteString("│" + fit(right[i], m.w-side-1))
		}
		b.WriteString("\n")
	}
	b.WriteString(strings.Join(foot, "\n"))
	return b.String()
}

// side is how wide the rows are: the box's width when the thread has no
// room beside them, or has the whole box (zoom).
func (m *Model) side() int {
	if m.zoom && m.thread {
		return m.w
	}
	return m.rowsW()
}

// narrow reports whether the box has no room for a thread beside the rows.
func (m *Model) narrow() bool { return m.rowsW() == m.w }

// rowsW is side but for zoom.
func (m *Model) rowsW() int {
	if side := min(max(m.w*2/5, 20), 64); m.w-side > 20 {
		return side
	}
	return m.w
}

// foot is the lines below the rows: the status, wrapped onto up to 4 lines
// in a narrow box, then a question's. In a box too low for them all, the
// first ones, the details, go: one line stays for the rows, or, in a box of
// one line, the last of them.
func (m *Model) foot() []string {
	status := "not synced yet"
	if m.synced {
		status = "synced " + m.snap.at.Format("15:04:05")
	}
	if m.syncErr != "" {
		status = red.Styled(status + " · the last sync failed: " + one(m.syncErr))
	}
	var foot []string
	// A narrow box, with no reading screen beside the rows: the selected
	// row's details, what happens next in full and its projects.
	if m.narrow() && m.synced && m.selected().item() {
		r := m.state(m.selected())
		foot = strings.Split(ansi.Wrap(r.full+" · "+details(r), m.w, ""), "\n")
		foot = foot[:min(len(foot), 2)]
	}
	// What my last action did comes first, then what arrived, then the
	// keys: a line too long is cut.
	if note := one(m.note); m.bad {
		status += " · " + red.Styled(note)
	} else if note != "" {
		status += " · " + note
	}
	if m.notice != "" {
		status += " · " + bold.Styled(m.notice)
	}
	if m.note == "" && !m.thread {
		status += " · ↑↓ select · enter open · m actions · ? keys"
	} else if m.note == "" {
		// The ones a person can't guess first: a line too long is cut.
		keys := map[bool]string{true: "esc leaves full screen · m actions", false: "z full screen · m actions · esc back"}[m.zoom] + map[bool]string{true: " · tab, enter expand"}[m.folds()] + " · ↑↓ scroll"
		if m.syncErr == "" && m.notice == "" {
			status = keys + " · " + status
		} else {
			status += " · " + keys
		}
	}
	if m.thread && m.narrow() { // of one width, so the lines it wraps onto stay as many
		status = fmt.Sprintf("%-4s · %s", m.pos, status)
	} else if m.thread {
		status = pad(status, m.w-6) + bold.Styled(fmt.Sprintf("%6s", m.pos))
	}
	if m.narrow() { // the status wraps onto up to 4 lines
		lines := strings.Split(ansi.Wrap(status, m.w, ""), "\n")
		foot = append(foot, lines[:min(len(lines), 4)]...)
	} else {
		foot = append(foot, fit(status, m.w))
	}
	if m.question != nil {
		foot = append(foot, fit(bold.Styled(m.question.bar(m.w).String()), m.w))
	}
	return foot[max(len(foot)-max(m.h-1, 1), 0):]
}

// inboxKeys is the inbox's key list, its ? key.
var inboxKeys = []string{
	bold.Styled("Keys in the inbox"),
	"  ↑↓ k j       select a row; on the reading screen, scroll",
	"  enter        open the row on the reading screen; there, its actions",
	"               on ▸ CLOSED: open or fold the closed threads",
	"  m            the row's actions: open, approve, edit, delete, deliver…",
	"               a right click on a row, or a click on its ⋯, too",
	"  ↑↓ m enter   in the actions: choose one; esc closes them",
	"  f            the reading screen's exact text, or the reading view",
	"  pgup pgdn    scroll the reading screen; home, end: its top, its end",
	"  tab          the next heading there, shift+tab the one before;",
	"               enter opens or folds an earlier message (▸), as a click",
	"  z            the reading screen alone, full screen; z or esc: back",
	"  esc q        back to the rows",
	"  ?            this list",
}

// fit cuts s, which may be styled, to w columns.
func fit(s string, w int) string { return ansi.Truncate(s, w, "…") }

// pad fits s to exactly w columns.
func pad(s string, w int) string {
	s = fit(s, w)
	return s + strings.Repeat(" ", max(w-ansi.StringWidth(s), 0))
}
