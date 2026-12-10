// Package inbox is rapt's inbox in the terminal (docs/design.md §2.4): a
// sidebar of what needs me, my Inbox and my Outbox, the selected thread's
// messages, and the gate screens, approve and deliver (gate.go), which keep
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
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/harness"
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
// Research runs the responder on thread's request as 'rapt reply --agent'
// does, off the UI goroutine: rapt's own lines go to note and the agent's
// events to event as they come. It returns the draft it saved, and why the
// agent's run stopped short of an answer if it did (that draft has none).
// Cancelling ctx stops it with no draft. Nil: r does nothing.
//
// Route, which rapt ui sets, gives a request or follow-up to my project
// that just arrived to my own Claude session in a pane of that project, if
// one waits for rapt there, and reports whether one took it: its row then
// says so. One that none takes gets an agent at once, as [ Draft answer ]
// starts it. Nil: nothing starts by itself.
//
// Answer, which rapt ui sets too, hands an answer to my request that just
// arrived to my own Claude session waiting for it, with no deliver screen,
// unless the scanner flags something in it (delivery.Arrive), off the UI
// goroutine. It reports whether it did; if not, its row waits for the
// deliver screen. Nil: every answer does.
//
// Seen is what I opened, kept across sessions: by thread, the latest seq
// new to me it showed then (Saw records it); ok false: nothing is kept yet,
// so the first sync takes all it lists as seen. Saw records what I opened
// since, merged with what is kept. Nil: nothing is kept.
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
//
// Opens, which rapt ui sets, takes the threads of my drafts whose dialog
// in Claude Code a hook kept closed (wake.Opens): the inbox opens each
// one's approve screen by itself, once no gate screen is open or opening,
// as if I pressed Enter on its row, with the keys typed ahead dropped.
// Nil: none opens by itself.
type Deps struct {
	Open     func(context.Context) (*flow.Flow, error)
	Peek     func(context.Context) (string, error)
	Check    func() error
	Drain    func() error
	Editor   func(file string) (argv []string, err error)
	Tick     func(time.Duration, func(time.Time) tea.Msg) tea.Cmd
	Now      func() time.Time
	Research func(ctx context.Context, thread string, note func(string), event func(harness.Event)) (draft message.Message, stopped string, err error)
	Route    func(message.Message) bool
	Answer   func(ctx context.Context, thread string, seq int) bool
	Seen     func() (seen map[string]int, ok bool)
	Saw      func(map[string]int)
	Attend   func(context.Context, Attention)
	Opens    func() []string
	Hand     func(context.Context, Handover) (pane, open string)
	Reply    func(context.Context, Handover) (ok bool, why string)
}

// Attention is what Deps.Attend tells: thread and seq, what I must do
// there (wake.Need's words: "send", "reply", "deliver" or "stopped"), the
// handle of the other side, the project asked, and the project on my side
// (the one asked, or the one I asked from; "" for none).
type Attention struct {
	Thread, Need         string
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

// row is one item of the sidebar. Its kind: 'h' a section heading, 'D' my
// draft (approve), 'A' an answer to my request not delivered (deliver), 'R'
// a request or follow-up to answer, 't' a thread with nothing for me to
// do, 'i' the Invalid heading, 'x' an invalid message, never actionable;
// the TEAM section's (team.go), never selected: '-' the blank line above
// it, 'T' its heading, with the hub's name as label and the approved
// people as seq, 'p' a person, with their tree glyph as label.
// A thread has one item, the first of those it has. An item shows its
// project, its thread's title and the other person, and its state: a
// glyph's (needs, busy or done) and its status, what happens next for me,
// short and in full; all printable already. todo is the main button's
// words of my draft answer not finished yet, which opens its form or my
// editor:
// "Answer Q6"; "" for none. label is a heading's or an invalid
// message's text. ver is the seq of its latest state new to me: its own
// seq, or a thread's last message from the other side; 0 for none. other
// is the other side's handle, mine the project on my side, as Attention
// has them. at is its thread's latest activity: its newest message on the
// hub or draft of mine, which orders the rows, newest first. form: my
// draft answer has questions left to me, which todo opens in the answer
// form (else in my editor).
type row struct {
	kind                byte
	at                  time.Time
	form                bool
	label               string
	title, who, project string
	glyph               int
	status, full        string
	thread              string
	seq, ver            int
	other, mine         string
	todo                string
	give                int    // a thread of documents': the seq of its latest document someone else wrote, not closed; 0 for none
	from, sum           string // that document's sender, and the SHA-256 of its file as read
	reply               bool   // that document replies to one of mine: it came after one, from the other side of the thread
	mate
}

// The glyphs, in the order the rows of a section go: ! what needs me, a
// spinner while something happens (an agent works, the other side
// answers), ✓ what is done.
const (
	needs = iota
	busy
	done
)

// snapshot is what one sync read, at Peek's ver: the sections Outbox (my
// threads), Inbox (to my projects) and Invalid, each listed thread's checked
// messages and state, the thread panes laid out so far, and a notice for
// each message of my threads, by thread and seq.
type snapshot struct {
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
	team    team
	news    []news
	me      string // my handle
	err     error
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
	auto     bool               // by itself (Deps.Opens), not by a key
	pending  []pend             // the drafts to open by itself, in order
	gate     *gate              // the open gate screen, or nil
	cur      int                // the selected row
	scroll   int                // of the thread view
	invalid  bool               // the Invalid group is expanded
	focused  bool               // the model has the input: its selection shows
	thread   bool               // the selected thread is open, in a narrow box
	cancel   bool               // the focus left while a gate screen was opening
	queries  int                // the terminal queries (DA1) sent, one per confirm line
	answers  int                // the terminal's answers to them so far, in order, and lost queries; never more than queries
	agents   []*agent           // this session's agents, in the order they started
	routed   map[string]int     // the seq of each thread's request Route gave to my own session
	ticking  bool               // the agents' loop has a tick scheduled
	again    bool               // sync again once the running sync ends: one was asked for meanwhile
	question *question          // a y/n question on the last line, or nil
	menu     *menu              // the actions menu, or nil
	editing  *editing           // my draft open in my editor, or nil
	help     bool               // the key list shows, until a key or a click
	viewed   *agent             // the agent whose transcript shows, or nil
	shown    int                // the transcript's first line shown, as last drawn
	tail     bool               // the transcript showed its end, and keeps to it
	full     string             // the thread that shows its exact text, not a person's view
	spin     int                // the spinners' frame
	seen     map[string]int     // what I opened: by thread, the latest seq new to me it showed (Deps.Seen)
	learn    bool               // nothing was kept: the first sync takes what it lists as seen
	needing  map[need]bool      // the rows that needed me at the last look; nil before the first sync
	handing  map[string]int     // the seq of each thread's answer Deps.Answer works on
	told     map[need]bool      // the rows Deps.Attend told my session of, by thread and seq
	giving   map[string]*giving // by thread, a document I gave that Deps.Hand has not handed yet
	replying map[string]int     // by thread, the seq of a reply to my document Deps.Reply works on
	held     map[string]held    // by thread, a reply to my document Deps.Reply did not hand, and why
	note     string
	bad      bool // note is an error

	// The background loop's: the wait until its next check, and what
	// arrived with the last read that brought something.
	wait   time.Duration
	notice string
}

// pend is a draft to open by itself (Deps.Opens): its thread, and when
// rapt learned of it.
type pend struct {
	thread string
	at     time.Time
}

// New returns the inbox; Init starts its first sync.
func New(ctx context.Context, d Deps) *Model {
	if d.Tick == nil {
		d.Tick = tea.Tick
	}
	m := &Model{ctx: ctx, deps: d, w: 80, h: 24, focused: true, wait: Every, snap: snapshot{panes: map[string]*pane{}}, routed: map[string]int{}, handing: map[string]int{}, told: map[need]bool{}, giving: map[string]*giving{}, replying: map[string]int{}, held: map[string]held{}}
	if d.Seen != nil {
		ok := false
		m.seen, ok = d.Seen()
		m.learn = !ok
	}
	if m.seen == nil {
		m.seen = map[string]int{}
	}
	return m
}

// SetSize sets the size of the model's box.
func (m *Model) SetSize(w, h int) { m.w, m.h = max(w, 1), max(h, 1) }

// Gated reports whether a gate screen is open: it takes every key.
func (m *Model) Gated() bool { return m.gate != nil }

// Focus says whether the model has the input, as in the workspace's
// sidebar slot (app.Sidebar).
// Losing it while a gate screen opens cancels that screen.
// One that opens by itself (Deps.Opens) takes the focus once it shows.
// Losing it closes the actions menu.
func (m *Model) Focus(on bool) {
	m.focused, m.cancel = on, m.cancel || m.opening && !on && !m.auto
	if !on {
		m.menu = nil
	}
}

// TakesEsc reports whether Esc is the inbox's own, to close its actions
// menu, a y/n line or the key list, not the workspace's (app.escTaker).
func (m *Model) TakesEsc() bool { return m.menu != nil || m.question != nil || m.help }

// Wide reports whether the inbox shows a panel beside its rows, an open
// thread or a gate screen: the workspace widens its slot beside the panes.
func (m *Model) Wide() bool { return m.gate != nil || m.thread }

// Takeover reports whether a gate screen is open: it keeps all input.
func (m *Model) Takeover() bool { return m.gate != nil }

// Close releases the approve lock an open gate screen or an edit holds,
// removes the edit's file, and stops the agents that still run, waiting
// for them to end.
func (m *Model) Close() {
	m.closeGate("", nil)
	if m.editing != nil {
		m.editing.done()
		m.editing = nil
	}
	m.stopAgents()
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
	opens      []string // Deps.Opens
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
		var opens []string
		if d.Opens != nil { // first: its drafts are saved by now, so read below
			opens = d.Opens()
		}
		var ver string
		if d.Peek != nil {
			v, err := d.Peek(ctx)
			switch {
			case err != nil && poll:
				return snapMsg{snapshot{err: err}, poll, false, opens}
			case err == nil && skip && v == last:
				return snapMsg{snapshot{at: d.Now()}, poll, true, opens}
			}
			ver = v
		}
		f, err := d.Open(ctx)
		if err != nil {
			return snapMsg{snapshot{err: err}, poll, false, opens}
		}
		s := read(f, d.Now())
		s.ver = ver
		return snapMsg{s, poll, false, opens}
	}
}

// read builds the sidebar from what the flow verified.
func read(f *flow.Flow, now time.Time) snapshot {
	s := snapshot{at: now, views: map[string][]flow.Msg{}, states: map[string]message.Thread{}, drafts: map[string]message.Message{}, panes: map[string]*pane{}, names: map[string]string{}, earlier: map[string]string{}}
	ds, err := f.Drafts.List()
	var reqs, answers, invalid, invalid2 []flow.Msg
	var threads []message.Thread
	if err == nil {
		reqs, answers, _, invalid, err = f.Inbox()
	}
	if err == nil {
		threads, invalid2, err = f.Status("")
	}
	if s.err = err; err != nil {
		return s
	}
	me := f.Me.Handle
	s.me = me
	last := map[string]int{} // by thread, its last message's seq from the other side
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
				last[t.ID] = max(last[t.ID], x.Seq)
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
		r := row{kind: kind, at: latest[thread], title: title(req), project: one(req.To.Project), glyph: glyph, status: status, full: full, thread: thread, seq: seq, ver: seq, other: who, mine: mine}
		if who != "" {
			r.who = name(who)
		}
		if kind == 't' {
			r.ver = last[thread]
			r.glyph, r.status, r.full = settled(s.states[thread].State, sec == 0, r.who)
			if t := s.states[thread]; t.Messages[0].Kind == message.KindDocument {
				var last flow.Msg // their latest document
				for _, x := range s.views[thread] {
					if x.Err == nil && x.Msg.Kind == message.KindDocument && x.Msg.From != me {
						last = x
					}
				}
				recs, _ := delivery.Of(delivery.Dir(f.Data), thread)
				r.glyph, r.status, r.full = documents(t, me, name, last.Path != "" && delivery.Given(recs, last))
				if t.State != message.StateClosed {
					r.give, r.from, r.sum = last.Msg.Seq, last.Msg.From, last.Sum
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
		case errors.Is(err, flow.ErrPending):
			status, full, todo := unfinished(d)
			if r := item('D', d.Thread, d.Seq, d, needs, status, full); r != nil {
				r.todo, r.form = todo, len(flow.Needs(d)) > 0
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
					status, full = "deliver correction", fmt.Sprintf("Corrected answer arrived, replacing seq %d: deliver it to your Claude", of.Seq)
				}
			}
			item('A', a.Msg.Thread, a.Msg.Seq, a.Msg, needs, status, full)
		}
	}
	for _, r := range reqs {
		item('R', r.Msg.Thread, r.Msg.Seq, r.Msg, needs, "new", "New "+map[bool]string{false: "request", true: "follow-up"}[r.Msg.Kind == message.KindFollowup]+": draft an answer")
	}
	for _, t := range threads {
		item('t', t.ID, 0, t.Messages[0], 0, "", "")
	}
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
// theirs, a document given to my agent (given); or theirs, which needs me:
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
// is not finished (flow.Unfinished), and the words of the main button that
// opens its form or my editor: the questions left to me, or, with none, the
// agent's note it holds.
func unfinished(d message.Message) (status, full, todo string) {
	left, todo2 := flow.Left(d)
	var qs []string
	for _, q := range left {
		qs = append(qs, fmt.Sprint("Q", q))
	}
	switch n := len(qs); {
	case n == 1:
		return "answer " + qs[0], qs[0] + " needs your answer", "Answer " + qs[0]
	case n > 1:
		return "answer " + strings.Join(qs, ", "), strings.Join(qs[:n-1], ", ") + " and " + qs[n-1] + " need your answer", "Answer " + strings.Join(qs, ", ")
	case todo2:
		return "finish answer", "Your answer is not finished", "Finish answer"
	}
	return "rewrite answer", "Your answer repeats the agent's note, which never goes out", "Rewrite answer"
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

// rows is the sidebar's rows: the Inbox, then the Outbox, each its heading,
// with how many of its rows need me ("INBOX (2)"), and its items, newest
// first (row.at), whatever their state: the glyph, bold and the count say
// what needs me; then the Invalid group, and last the TEAM section.
func (m *Model) rows() []row {
	var out []row
	for _, i := range []int{1, 0} {
		sec := slices.Clone(m.snap.secs[i])
		slices.SortStableFunc(sec, func(a, b row) int { return b.at.Compare(a.at) })
		h := row{kind: 'h', label: fmt.Sprintf("%s (%d)", [2]string{"OUTBOX", "INBOX"}[i], m.needs(sec))}
		out = append(append(out, h), sec...)
	}
	if n := len(m.snap.secs[2]); n > 0 {
		out = append(out, row{kind: 'i', label: fmt.Sprintf("INVALID (%d), never acted on %s", n, map[bool]string{false: "▸", true: "▾"}[m.invalid])})
		if m.invalid {
			out = append(out, m.snap.secs[2]...)
		}
	}
	return append(out, m.snap.team.rows()...)
}

// item reports whether r is an item: a thread's row.
func (r row) item() bool { return strings.IndexByte("hix-Tp", r.kind) < 0 }

// pick reports whether r can be selected: not a heading nor the TEAM
// section's.
func (r row) pick() bool { return strings.IndexByte("h-Tp", r.kind) < 0 }

// state is r with the glyph and status of the agent working on it, if it
// is a request one works on, else of my own session if Route gave it one,
// or, for an answer, while Answer hands it to my session.
func (m *Model) state(r row) row {
	if g := m.giving[r.thread]; g != nil && r.kind == 't' {
		r.glyph, r.status, r.full = busy, "to your agent", "Going to your agent"
	}
	if s, ok := m.replying[r.thread]; ok && s == r.give && r.kind == 't' {
		r.glyph, r.status, r.full = busy, "to your Claude", "Going to your Claude"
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
	a := m.agentOf(r)
	if a == nil && r.kind == 'R' && m.routed[r.thread] == r.seq {
		r.glyph, r.status, r.full = busy, "in your Claude", "Your Claude is drafting the answer"
	}
	if s, ok := m.handing[r.thread]; ok && s == r.seq && r.kind == 'A' {
		r.glyph, r.status, r.full = busy, "to your Claude", "Going to your Claude"
	}
	if a == nil || r.kind != 'R' {
		return r
	}
	switch s := a.state(); {
	case s == "waiting":
		r.glyph, r.status, r.full = busy, "agent queued", fmt.Sprintf("Agent queued: at most %d run at once; it starts when one ends", MaxAgents)
	case s == "running":
		r.glyph, r.status, r.full = busy, "drafting "+m.elapsed(a), r.project+"'s agent is drafting · "+m.elapsed(a)
	case s == "draft ready":
		r.status, r.full = "check and send", "Ready: check and send"
		a.mu.Lock()
		if _, todo := flow.Left(a.draft); todo {
			r.status, r.full, _ = unfinished(a.draft)
		}
		a.mu.Unlock()
	default: // "failed: …" or "stopped: …"
		r.status, r.full = "agent "+strings.TrimSuffix(strings.Fields(s)[0], ":"), "Agent "+one(s)
	}
	return r
}

var (
	yellow = ansi.Style{}.ForegroundColor(ansi.Yellow)
	green  = ansi.Style{}.ForegroundColor(ansi.Green)
	spin   = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
)

// cols is how wide the items' status column is in w columns: the widest
// status; 0, none, when a title would get fewer than 12 columns beside
// the widest project and person.
func (m *Model) cols(rows []row, w int) (status int) {
	fixed := 0
	for _, r := range rows {
		if r.item() {
			fixed = max(fixed, ansi.StringWidth(r.project)+min(ansi.StringWidth(r.who), 14))
			status = max(status, ansi.StringWidth(m.state(r).status))
		}
	}
	if w-3-fixed-6-2-status < 12 {
		status = 0
	}
	return status
}

// item is r's project, title and person, "core-api · Refund webhook · Ada",
// at most w columns wide: the person at most 14, then the title cut first,
// then the project, never the person.
func item(r row, w int) string {
	who := fit(r.who, 14)
	join := func(p, t string) string {
		return strings.Join(slices.DeleteFunc([]string{p, t, who}, func(s string) bool { return s == "" }), " · ")
	}
	over := func(s string) int { return ansi.StringWidth(s) - w }
	switch s := join(r.project, r.title); {
	case over(s) <= 0:
		return s
	case ansi.StringWidth(r.title)-over(s) >= 2: // at least "R…"
		return join(r.project, fit(r.title, ansi.StringWidth(r.title)-over(s)))
	case ansi.StringWidth(r.project)-over(join(r.project, "")) >= 2:
		return join(fit(r.project, ansi.StringWidth(r.project)-over(join(r.project, ""))), "")
	default:
		return fit(who, w)
	}
}

// line is what r shows, w columns wide: a heading or an invalid message;
// an item as its glyph after a blank column, then its project, title and
// person (item) and, if status > 0, its status, in a column status wide;
// bold while its latest state is new to me (unseen), faint once done and
// seen. The section says whether I asked or am asked. sel: r is the
// selected row, shown reversed.
func (m *Model) line(r row, w, status int, sel bool) string {
	if strings.IndexByte("-Tp", r.kind) >= 0 {
		return teamLine(r, w)
	} else if !r.item() {
		l := fit(r.label, w)
		switch head, n, ok := strings.Cut(l, " "); {
		case sel:
			return rev.Styled(pad(l, w))
		case r.kind == 'x':
			return l
		case r.kind == 'h' && ok && n != "(0)":
			return bold.Styled(head+" ") + yellow.Bold().Styled(n)
		default:
			return bold.Styled(l)
		}
	}
	mark, g, gs, rs := " ", string(spin[m.spin%len(spin)]), ansi.Style{}, ansi.Style{}
	if r = m.state(r); m.unseen(r) {
		rs = bold
	} else if r.glyph == done {
		rs = faint
	}
	switch r.glyph {
	case needs:
		g, gs = "!", yellow
	case done:
		g, gs = "✓", green
	}
	iw := w - 3 - min(status, 1)*(2+status)
	rest := " " + pad(item(r, iw), iw)
	if status > 0 {
		rest += "  " + r.status
	}
	if rest = pad(rest, w-2); sel {
		return rev.Styled(mark) + gs.Reverse(true).Styled(g) + slices.Clone(rs).Reverse(true).Styled(rest)
	}
	return mark + gs.Styled(g) + rs.Styled(rest)
}

// top is the first row shown in a body of n lines: the selected row and
// one more on screen.
func (m *Model) top(n int) int { return max(m.cur+2-n, 0) }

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
			m.cur, m.scroll = i, 0
			return
		}
	}
}

func (m *Model) Update(msg tea.Msg) (_ tea.Model, cmd tea.Cmd) {
	defer func() { cmd = tea.Batch(cmd, m.alert(), m.openPending()) }()
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.SetSize(msg.Width, msg.Height)
	case TickMsg:
		return m, m.load(true)
	case snapMsg:
		m.syncing = false
		for _, t := range msg.opens {
			if !slices.ContainsFunc(m.pending, func(p pend) bool { return p.thread == t }) {
				m.pending = append(m.pending, pend{t, m.deps.Now()})
			}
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
		sel := m.selected()
		if m.learn {
			m.learn = false
			m.saw(slices.Concat(msg.secs[0], msg.secs[1])...)
		}
		cmd = tea.Batch(cmd, m.arrived(msg.news))
		old, first := m.snap, !m.synced
		m.snap, m.synced = msg.snapshot, true
		if !first {
			cmd = tea.Batch(cmd, m.route(old))
		}
		cmd = tea.Batch(cmd, m.agentTick()) // its spinners turn
		// The same row, else one of the same thread: its draft, once an
		// agent's lands.
		if m.cur = slices.Index(m.rows(), sel); m.cur < 0 {
			m.cur = max(slices.IndexFunc(m.rows(), func(r row) bool { return sel.thread != "" && r.thread == sel.thread }), 0)
		}
		if !m.rows()[m.cur].pick() {
			m.move(1)
		}
		return m, cmd
	case agentTicked:
		return m, m.ticked()
	case handed:
		if msg.ok {
			return m, m.sync() // its row shows it delivered
		}
		delete(m.handing, msg.thread) // it waits for the deliver screen
		return m, nil
	case editReady, edited, editSaved, deleted:
		return m, m.editMsg(msg)
	case gave:
		return m, m.gaveMsg(msg)
	case handMsg:
		return m, m.handEnd(msg)
	case replied:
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
	default:
		return m, m.gateMsg(msg)
	}
	return m, nil
}

// key acts on a key pressed, or a click's (row: a left click on a row).
// On the rows, up and down select, Enter or a click opens the row on the
// reading screen, m opens its actions menu. On the reading screen the
// arrows, PgUp, PgDn, Home and End scroll, Enter or m opens the menu, and
// Esc goes back to the rows.
func (m *Model) key(k string) tea.Cmd {
	if m.thread && k != "row" {
		page := max(m.h-len(m.foot())-1, 1)
		switch k {
		case "up", "k", "down", "j", "pgup", "pgdown":
			m.scroll = max(m.scroll+map[string]int{"up": -1, "k": -1, "down": 1, "j": 1, "pgup": -page, "pgdown": page}[k], 0)
		case "home":
			m.scroll = 0
		case "end":
			m.scroll = 1 << 30 // the view keeps it to the last screen
		case "enter", "m":
			m.menuHere()
		case "f":
			m.fullText()
		case "?":
			m.help = true
		case "esc", "q", "back":
			m.thread = false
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
	case "esc", "q", "back":
		m.thread = false
	case "enter", "row":
		return m.act("open")
	}
	return nil
}

// act does what an item of the actions menu (items) does on the selected
// row: open it on the reading screen; open the approve or deliver screen,
// which shows the confirm line once all of it was read; open my draft
// answer's form; edit or delete my draft; start or stop an agent on a
// request.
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
		case r.thread != "":
			m.saw(r)
			m.thread, m.scroll = true, 0
		}
	case "approve", "deliver":
		if !m.opening && (k == "approve" && r.kind == 'D' && r.todo == "" || k == "deliver" && r.kind == 'A') {
			m.saw(r)
			m.opening, m.cancel, m.note, m.bad = true, false, "opening "+r.title+"…", false
			return m.open(r.kind == 'A', r.thread, r.seq, 'a')
		}
	case "answer": // my draft answer's form, or my editor
		if r.kind == 'D' && r.todo != "" && !m.opening {
			m.saw(r)
			m.opening, m.cancel, m.note, m.bad = true, false, "opening "+r.title+"…", false
			return m.open(false, r.thread, r.seq, 'q')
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
	case "draft":
		if r.kind == 'R' {
			return m.research(r)
		}
	case "give":
		if r.kind == 't' && r.give > 0 && m.giving[r.thread] == nil {
			m.saw(r)
			return m.give(r)
		}
	case "stop":
		if a := m.agentOf(r); a != nil && a.end.IsZero() && r.kind == 'R' {
			m.question = &question{"Stop the agent for " + r.title + "?", func() tea.Cmd { m.stopAgent(a); return nil }}
		}
	}
	return nil
}

// threadView is the lines of the selected row's thread from line top, at
// most n of them, w columns wide; for an invalid message, its path and why
// it is invalid.
func (m *Model) threadView(r row, top, n, w int) []string {
	if a := m.agentOf(r); a != nil {
		return m.transcript(a, top, n, w)
	} else if m.viewed = nil; r.kind == 'x' {
		return strings.Split(ansi.Hardwrap(r.label, w, true), "\n")
	}
	p, full, head := m.snap.panes[r.thread], m.full == r.thread, m.state(r).full
	if p == nil || p.w != w || p.full != full || p.head != head {
		var d *message.Message
		if dr, ok := m.snap.drafts[r.thread]; ok && r.kind == 'D' {
			d = &dr
		}
		p = newPane(r.thread, m.snap.states[r.thread], m.snap.views[r.thread], d, w, full, m.name, m.snap.earlier[r.thread], head)
		m.snap.panes[r.thread] = p
	}
	p.fill(top + n)
	m.scroll = min(top, max(len(p.lines)-n, 0))
	return p.lines[m.scroll:min(len(p.lines), m.scroll+n)]
}

func (m *Model) View() tea.View {
	v := m.view()
	if m.menu != nil {
		v = m.menu.over(v, m.w, m.h)
	}
	return tea.NewView(v)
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
	} else {
		m.viewed = nil // a transcript opens at its end
	}
	top := m.top(body)
	status := m.cols(rows, side-1)
	rows = fitTeam(rows, top+body)
	var b strings.Builder
	for i := range body {
		l := ""
		if n := top + i; n < len(rows) {
			l = m.line(rows[n], side-1, status, n == m.cur && m.focused && m.synced)
		}
		b.WriteString(pad(l, side))
		if i < len(right) {
			b.WriteString("│" + fit(right[i], m.w-side-1))
		}
		b.WriteString("\n")
	}
	b.WriteString(strings.Join(foot, "\n"))
	return b.String()
}

// side is how wide the rows are: the box's width when there is no room for
// the thread beside them.
func (m *Model) side() int {
	if side := min(max(m.w*2/5, 20), 64); m.w-side > 20 {
		return side
	}
	return m.w
}

// foot is the lines below the rows: the status, wrapped onto up to 4 lines
// in a narrow box, then on the thread screen its buttons.
func (m *Model) foot() []string {
	status := "not synced yet"
	if m.synced {
		status = "synced " + m.snap.at.Format("15:04:05")
	}
	if m.syncErr != "" {
		status = red.Styled(status + " · the last sync failed: " + one(m.syncErr))
	}
	var foot []string
	// Rows too narrow for their status: the selected row's, in full, what
	// happens next.
	if w := m.cols(m.rows(), m.side()-1); w == 0 && m.synced && m.selected().item() {
		r := m.state(m.selected())
		foot = strings.Split(ansi.Wrap(r.full, m.w, ""), "\n")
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
		status += " · ↑↓ pgup pgdn scroll · m actions · esc back"
	}
	if m.side() == m.w { // a narrow box: the status wraps onto up to 4 lines
		lines := strings.Split(ansi.Wrap(status, m.w, ""), "\n")
		foot = append(foot, lines[:min(len(lines), 4)]...)
	} else {
		foot = append(foot, fit(status, m.w))
	}
	if m.question != nil {
		foot = append(foot, fit(bold.Styled(m.question.bar().String()), m.w))
	}
	return foot
}

// inboxKeys is the inbox's key list, its ? key.
var inboxKeys = []string{
	bold.Styled("Keys in the inbox"),
	"  ↑↓ k j       select a row; on the reading screen, scroll",
	"  enter        open the row on the reading screen; there, its actions",
	"  m            the row's actions: open, approve, edit, delete, deliver…",
	"               a right click on a row opens them too",
	"  ↑↓ m enter   in the actions: choose one; esc closes them",
	"  f            the reading screen's exact text, or the reading view",
	"  pgup pgdn    scroll the reading screen; home, end: its top, its end",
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
