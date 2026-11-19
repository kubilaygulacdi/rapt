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
// there. Edit has me edit a draft in $EDITOR as 'rapt approve --edit'
// does, while the TUI is suspended. Tick schedules the background loop's
// next check (tea.Tick if nil), and Now is the clock.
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
type Deps struct {
	Open     func(context.Context) (*flow.Flow, error)
	Peek     func(context.Context) (string, error)
	Check    func() error
	Drain    func() error
	Edit     func(context.Context, *flow.Flow, message.Message) (message.Message, error)
	Tick     func(time.Duration, func(time.Time) tea.Msg) tea.Cmd
	Now      func() time.Time
	Research func(ctx context.Context, thread string, note func(string), event func(harness.Event)) (draft message.Message, stopped string, err error)
	Route    func(message.Message) bool
	Answer   func(ctx context.Context, thread string, seq int) bool
	Seen     func() (seen map[string]int, ok bool)
	Saw      func(map[string]int)
	Attend   func(context.Context, Attention)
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
// and project slugs only, "core-api: needs your OK".
type Alert string

func (a Alert) Alert() string { return string(a) }

// row is one item of the sidebar. Its kind: 'h' a section heading, 'D' my
// draft (approve), 'A' an answer to my request not delivered (deliver), 'R'
// a request or follow-up to answer, 't' a thread with nothing for me to
// do, 'i' the Invalid heading, 'x' an invalid message, never actionable.
// A thread has one item, the first of those it has. An item shows its
// thread's title, the other person after → (I asked) or ← (I am asked),
// and its state: a glyph's (needs, busy or done) and its status, short and
// in full; all printable already. label is a heading's or an invalid
// message's text. ver is the seq of its latest state new to me: its own
// seq, or a thread's last message from the other side; 0 for none. other
// is the other side's handle, mine the project on my side, as Attention
// has them.
type row struct {
	kind                byte
	label               string
	title, who, project string
	glyph               int
	status, full        string
	thread              string
	seq, ver            int
	other, mine         string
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
	panes  map[string]*pane
	names  map[string]string // display names by handle, of the listed threads' people
	// earlier is, by thread I asked, the line on how many other threads of
	// mine to its project have an answer delivered to me ('rapt known').
	earlier map[string]string
	news    []news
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
	syncErr  string         // why the last sync failed
	opening  bool           // a gate screen is being opened
	gate     *gate          // the open gate screen, or nil
	cur      int            // the selected row
	scroll   int            // of the thread view
	invalid  bool           // the Invalid group is expanded
	focused  bool           // the model has the input: its selection shows
	thread   bool           // the selected thread is open, in a narrow box
	cancel   bool           // the focus left while a gate screen was opening
	queries  int            // the terminal queries (DA1) sent, one per confirm line
	answers  int            // the terminal's answers to them so far, in order, and lost queries; never more than queries
	agents   []*agent       // this session's agents, in the order they started
	routed   map[string]int // the seq of each thread's request Route gave to my own session
	ticking  bool           // the agents' loop has a tick scheduled
	again    bool           // sync again once the running sync ends: one was asked for meanwhile
	question *question      // a y/n question on the last line, or nil
	btn      int            // the thread screen's button Enter presses
	viewed   *agent         // the agent whose transcript shows, or nil
	shown    int            // the transcript's first line shown, as last drawn
	tail     bool           // the transcript showed its end, and keeps to it
	full     string         // the thread that shows its exact text, not a person's view
	spin     int            // the spinners' frame
	seen     map[string]int // what I opened: by thread, the latest seq new to me it showed (Deps.Seen)
	learn    bool           // nothing was kept: the first sync takes what it lists as seen
	needing  map[need]bool  // the rows that needed me at the last look; nil before the first sync
	handing  map[string]int // the seq of each thread's answer Deps.Answer works on
	told     map[need]bool  // the rows Deps.Attend told my session of, by thread and seq
	note     string
	bad      bool // note is an error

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
	m := &Model{ctx: ctx, deps: d, w: 80, h: 24, focused: true, wait: Every, snap: snapshot{panes: map[string]*pane{}}, routed: map[string]int{}, handing: map[string]int{}, told: map[need]bool{}}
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
func (m *Model) Focus(on bool) {
	m.focused, m.cancel = on, m.cancel || m.opening && !on
}

// Wide reports whether the inbox shows a panel beside its rows, an open
// thread or a gate screen: the workspace widens its slot beside the panes.
func (m *Model) Wide() bool { return m.gate != nil || m.thread }

// Takeover reports whether a gate screen is open: it keeps all input.
func (m *Model) Takeover() bool { return m.gate != nil }

// Close releases the approve lock an open gate screen holds, and stops the
// agents that still run, waiting for them to end.
func (m *Model) Close() {
	m.closeGate("", nil)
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
	s := snapshot{at: now, views: map[string][]flow.Msg{}, states: map[string]message.Thread{}, panes: map[string]*pane{}, names: map[string]string{}, earlier: map[string]string{}}
	ds, err := f.Drafts.List()
	var reqs, answers, invalid, invalid2 []flow.Msg
	var threads []message.Thread
	if err == nil {
		reqs, answers, invalid, err = f.Inbox()
	}
	if err == nil {
		threads, invalid2, err = f.Status("")
	}
	if s.err = err; err != nil {
		return s
	}
	me := f.Me.Handle
	last := map[string]int{} // by thread, its last message's seq from the other side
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
			s.earlier[t.ID] = fmt.Sprintf("Earlier with %s: %d thread%s · rapt known %s", r.To.Project, n, map[bool]string{true: "s"}[n != 1], r.To.Project)
		}
	}
	// An item goes to the Inbox if its thread asks one of my projects, else
	// to the Outbox, a draft of a new request too. A thread's item is the first
	// it has of my draft, an answer to deliver, a request or follow-up to
	// answer, and the thread itself.
	item := func(kind byte, thread string, seq int, req message.Message, glyph int, status, full string) {
		if _, ok := s.views[thread]; ok {
			return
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
		r := row{kind: kind, title: title(req), project: one(req.To.Project), glyph: glyph, status: status, full: full, thread: thread, seq: seq, ver: seq, other: who, mine: mine}
		if kind == 't' {
			r.ver = last[thread]
		}
		if who != "" {
			r.who = name(who)
		}
		s.secs[sec] = append(s.secs[sec], r)
	}
	for _, d := range ds {
		item('D', d.Thread, d.Seq, d, needs, "needs your OK", "draft ready — your OK")
	}
	for _, a := range answers {
		recs, _ := delivery.Of(delivery.Dir(f.Data), a.Msg.Thread)
		if !slices.ContainsFunc(recs, func(r delivery.Record) bool { return r.Path == a.Path && r.SHA256 == a.Sum }) {
			item('A', a.Msg.Thread, a.Msg.Seq, a.Msg, needs, "answer ready", "answer ready — deliver it to your agent")
		}
	}
	for _, r := range reqs {
		item('R', r.Msg.Thread, r.Msg.Seq, r.Msg, needs, "new", "new "+map[bool]string{false: "request", true: "follow-up"}[r.Msg.Kind == message.KindFollowup])
	}
	for _, t := range threads {
		g, status, full := settled(t.State, t.Messages[0].From == me)
		item('t', t.ID, 0, t.Messages[0], g, status, full)
	}
	seen := map[string]bool{}
	for _, x := range append(invalid, invalid2...) {
		if l := one(x.Path + ": " + x.Err.Error()); !seen[l] {
			seen[l] = true
			s.secs[2] = append(s.secs[2], row{kind: 'x', label: l})
		}
	}
	return s
}

// settled is the glyph and status, short and in full, of a thread in
// state st with nothing for me to do; asked: I asked it, so its answers
// were delivered to my agent, else it would have one to deliver.
func settled(st message.State, asked bool) (glyph int, status, full string) {
	switch st {
	case message.StateOpen:
		return busy, "waiting for answer", "waiting for an answer"
	case message.StatePartly:
		status = "answered in part"
	case message.StateAnswered:
		status = "answered"
	default:
		return done, "closed", "closed"
	}
	if !asked {
		return done, status, status
	} else if st == message.StateAnswered {
		return done, "in your agent", "answered, in your agent"
	}
	return done, status, status + ", in your agent"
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
		return fmt.Sprintf("Your %s to %s was sent", cmp.Or(what, string(x.Kind)), who)
	}
	who = s.name(x.From)
	switch x.Kind {
	case message.KindRequest:
		return fmt.Sprintf("New request from %s: %s", who, ti)
	case message.KindFollowup:
		return fmt.Sprintf("Follow-up from %s: %s", who, ti)
	case message.KindAnswer:
		return fmt.Sprintf("%s answered: %s", who, ti)
	case message.KindClose:
		return fmt.Sprintf("%s closed the thread: %s", who, ti)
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
// with how many of its rows need me ("INBOX (2)"), and its items, those
// that need me first, then those busy, then those done.
func (m *Model) rows() []row {
	var out []row
	for _, i := range []int{1, 0} {
		sec := slices.Clone(m.snap.secs[i])
		slices.SortStableFunc(sec, func(a, b row) int { return cmp.Compare(m.state(a).glyph, m.state(b).glyph) })
		h := row{kind: 'h', label: fmt.Sprintf("%s (%d)", [2]string{"OUTBOX", "INBOX"}[i], m.needs(sec))}
		out = append(append(out, h), sec...)
	}
	if n := len(m.snap.secs[2]); n > 0 {
		out = append(out, row{kind: 'i', label: fmt.Sprintf("INVALID (%d), never acted on %s", n, map[bool]string{false: "▸", true: "▾"}[m.invalid])})
		if m.invalid {
			out = append(out, m.snap.secs[2]...)
		}
	}
	return out
}

// item reports whether r is an item: a thread's row.
func (r row) item() bool { return r.kind != 'h' && r.kind != 'i' && r.kind != 'x' }

// state is r with the glyph and status of the agent working on it, if it
// is a request one works on, else of my own session if Route gave it one,
// or, for an answer, while Answer hands it to my session.
func (m *Model) state(r row) row {
	a := m.agentOf(r)
	if a == nil && r.kind == 'R' && m.routed[r.thread] == r.seq {
		r.glyph, r.status, r.full = busy, "in your session", "researching in your session"
	}
	if s, ok := m.handing[r.thread]; ok && s == r.seq && r.kind == 'A' {
		r.glyph, r.status, r.full = busy, "to your session", "going to your session"
	}
	if a == nil || r.kind != 'R' {
		return r
	}
	switch s := a.state(); {
	case s == "running":
		r.glyph, r.status, r.full = busy, "drafting "+m.elapsed(a), "agent drafting… "+m.elapsed(a)
	case s == "draft ready":
		r.status, r.full = "needs your OK", "draft ready — your OK"
	default: // "failed: …" or "stopped: …"
		r.status, r.full = "agent "+strings.TrimSuffix(strings.Fields(s)[0], ":"), one(s)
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
	if !r.item() {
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
		if rows[i].kind != 'h' {
			m.cur, m.scroll = i, 0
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
		if m.rows()[m.cur].kind == 'h' {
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
	case tea.KeyPressMsg:
		if m.notice = ""; m.gate != nil {
			return m, m.gateKey(msg)
		} else if a := m.question; a != nil {
			if m.question = nil; msg.String() == "y" {
				return m, a.yes()
			}
			return m, nil
		}
		return m, m.key(msg.String())
	case tea.MouseClickMsg:
		m.notice = ""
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
		m.wheel(msg.Mouse())
	default:
		return m, m.gateMsg(msg)
	}
	return m, nil
}

// key acts on a key pressed, or a button's (threadBar): on the rows, up
// and down select and Enter opens what the selected row is about: the
// approve or deliver screen of a draft or an answer, else its thread
// screen, an agent's transcript while one works on the request. There,
// Tab picks a button and Enter presses it. The buttons' keys are words, so
// no single key typed presses one.
func (m *Model) key(k string) tea.Cmd {
	r := m.selected()
	switch k {
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "pgup", "pgdown":
		m.scroll = max(m.scroll+map[string]int{"pgup": -1, "pgdown": 1}[k]*(m.h-2), 0)
	case "f":
		m.fullText()
	case "esc", "q", "back":
		m.thread = false
	case "tab":
		if n := len(m.threadBar().keys()); m.thread {
			m.btn = (m.btn + 1) % n
		}
	case "draft":
		if r.kind == 'R' {
			return m.research(r)
		}
	case "stop":
		if a := m.agentOf(r); a != nil && a.end.IsZero() && r.kind == 'R' {
			m.question = &question{"Stop the agent for " + r.title + "?", func() tea.Cmd { a.stop(); return nil }}
		}
	case "enter", "row", "open": // row: a click on the selected row; open: [ Send ] or [ Deliver ]
		switch {
		case m.thread && k == "enter":
			keys := m.threadBar().keys()
			return m.key(keys[m.btn%len(keys)])
		case r.kind == 'i':
			m.invalid = !m.invalid
		case !m.opening && (r.kind == 'D' || r.kind == 'A'):
			m.saw(r)
			m.opening, m.cancel, m.note = true, false, "opening "+r.title+"…"
			return m.open(r.kind == 'A', r.thread, r.seq)
		case k != "open" && r.thread != "":
			m.saw(r)
			m.thread, m.btn = true, 0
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
	p, full := m.snap.panes[r.thread], m.full == r.thread
	if p == nil || p.w != w || p.full != full {
		p = newPane(m.snap.states[r.thread], m.snap.views[r.thread], w, full, m.name, m.snap.earlier[r.thread])
		m.snap.panes[r.thread] = p
	}
	p.fill(top + n)
	m.scroll = min(top, max(len(p.lines)-n, 0))
	return p.lines[m.scroll:min(len(p.lines), m.scroll+n)]
}

func (m *Model) View() tea.View {
	if m.gate != nil {
		return tea.NewView(m.gate.view(m.w, m.h, m.answers >= m.gate.fence))
	}
	rows, side, foot := m.rows(), m.side(), m.foot()
	body := m.h - len(foot)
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
	return tea.NewView(b.String())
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
	// Rows too narrow for their status: the selected row's, in full.
	if w := m.cols(m.rows(), m.side()-1); w == 0 && m.synced && m.selected().item() {
		r := m.state(m.selected())
		foot = strings.Split(ansi.Wrap(r.project+": "+r.full, m.w, ""), "\n")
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
	if hint := "↑↓ select · enter open · pgup/pgdn scroll"; m.note == "" && !m.thread {
		status += " · " + hint
	} else if m.note == "" {
		status += " · tab next button · enter press it · esc back"
	}
	if m.side() == m.w { // a narrow box: the status wraps onto up to 4 lines
		lines := strings.Split(ansi.Wrap(status, m.w, ""), "\n")
		foot = append(foot, lines[:min(len(lines), 4)]...)
	} else {
		foot = append(foot, fit(status, m.w))
	}
	if m.question != nil {
		foot = append(foot, fit(bold.Styled(m.question.bar().String()), m.w))
	} else if m.thread {
		foot = append(foot, fit(m.threadBar().focus(m.btn), m.w))
	}
	return foot
}

// fit cuts s, which may be styled, to w columns.
func fit(s string, w int) string { return ansi.Truncate(s, w, "…") }

// pad fits s to exactly w columns.
func pad(s string, w int) string {
	s = fit(s, w)
	return s + strings.Repeat(" ", max(w-ansi.StringWidth(s), 0))
}
