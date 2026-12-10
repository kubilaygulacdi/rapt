package inbox

import (
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// Give to agent (docs/design.md §6): on a thread of documents whose latest
// document someone else wrote, the person gives it to their own agent.
// rapt records that here (delivery.Give), never a tool the agent can call;
// only then does rapt_read show it. In rapt ui Deps.Hand then wakes the
// person's own Claude in the project with rapt's fixed words; if none
// waits there, the workspace opens one in the project's folder (OpenClaude)
// and the inbox tries again while the row says "Going to your agent", for
// giveFor. Elsewhere the person is told what to type in their Claude.

// Handover is a document given to my agent, for Deps.Hand: its thread and
// seq, its sender, me (By), the thread's project, and the project on my
// side ("" for none).
type Handover struct {
	Thread        string
	Seq           int
	From, By      string
	Project, Mine string
	ID, Path, Sum string // the document's id, hub path and SHA-256, for the audit log
}

// OpenClaude asks the workspace to open Claude, with rapt's rules, in a new
// tab in the folder it names (app.Opener).
type OpenClaude string

func (o OpenClaude) ClaudeIn() string { return string(o) }

// giveFor is how long the inbox keeps trying to hand a given document to
// my Claude.
const giveFor = 2 * time.Minute

// handEvery is how often the inbox tries again to hand a given document
// to my Claude.
const handEvery = 2 * time.Second

// focusFor is how soon after the Give a hand-over takes the focus to that
// Claude: a later one, after a retry, would take it from whatever the
// person is typing in by then.
const focusFor = 2 * time.Second

// giving is a given document Deps.Hand has not handed yet.
type giving struct {
	h      Handover
	at     time.Time // when it was given
	until  time.Time
	opened bool      // OpenClaude was asked for
	busy   bool      // a Hand runs
	next   time.Time // the next try, after one that found no session
}

// gave ends a Give: what was given, or why not.
type gave struct {
	h   Handover
	err error
}

// handMsg ends a Hand: the pane whose session took it, else the folder
// to open Claude in.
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

// give records r's document as given to my agent, off the UI goroutine.
func (m *Model) give(r row) tea.Cmd {
	ctx, open, now := m.ctx, m.deps.Open, m.now()
	h := Handover{Thread: r.thread, Seq: r.give, From: r.from, Project: m.snap.states[r.thread].Messages[0].To.Project, Mine: r.mine}
	m.note, m.bad = "giving "+r.title+" to your agent…", false
	sum := r.sum // what the row and its reading screen showed
	return func() tea.Msg {
		var f *flow.Flow
		d, err := delivery.Give(func() (*flow.Flow, error) {
			var err error
			f, err = open(ctx)
			return f, err
		}, h.Thread, h.Seq, sum, now)
		if f != nil {
			h.By = f.Me.Handle
		}
		h.ID, h.Path, h.Sum = d.Msg.ID, d.Path, d.Sum
		return gave{h, err}
	}
}

// typeRead is the line that tells the person what to type in their Claude in
// project for thread.
func typeRead(thread, project string) string {
	where := "your Claude"
	if project != "" {
		where += " in " + project
	}
	return "in " + where + ", type /rapt read " + thread
}

// gaveMsg handles the end of a Give.
func (m *Model) gaveMsg(msg gave) tea.Cmd {
	switch {
	case msg.err != nil:
		m.note, m.bad = one(msg.err.Error()), true
		return nil
	case m.deps.Hand == nil:
		m.note, m.bad = "Given to your agent: "+typeRead(msg.h.Thread, msg.h.Mine)+".", false
		return m.sync()
	}
	m.giving[msg.h.Thread] = &giving{h: msg.h, at: m.now(), until: m.now().Add(giveFor)}
	return tea.Batch(m.handOver(msg.h.Thread), m.agentTick())
}

// handOver tries Deps.Hand on thread's given document, off the UI goroutine.
func (m *Model) handOver(thread string) tea.Cmd {
	g := m.giving[thread]
	if g == nil || g.busy || m.deps.Hand == nil || m.now().Before(g.next) {
		return nil
	}
	g.busy = true
	ctx, hand, h := m.ctx, m.deps.Hand, g.h
	return func() tea.Msg {
		pane, open := hand(ctx, h)
		return handMsg{h.Thread, pane, open}
	}
}

// handEnd handles the end of a Hand: done, the focus going to that pane
// and the reading screen closing, but only while the sidebar still has the
// focus and within focusFor of the Give, else the note alone; the
// workspace asked to open Claude once, right after the Give, which takes
// the focus; or, past giveFor, given up.
func (m *Model) handEnd(msg handMsg) tea.Cmd {
	g := m.giving[msg.thread]
	if g == nil {
		return nil
	}
	g.busy, g.next = false, m.now().Add(handEvery)
	where := map[bool]string{true: " in " + g.h.Mine}[g.h.Mine != ""]
	switch {
	case msg.pane != "":
		delete(m.giving, msg.thread)
		m.note, m.bad = "Your Claude"+where+" was woken to read it; if it doesn't, type /rapt read "+msg.thread+" there.", false
		if !m.focused || m.now().Sub(g.at) > focusFor {
			return m.sync() // the person is elsewhere by now: the note only
		}
		m.thread, m.menu = false, nil // the person talks to their Claude next
		f := FocusPane(msg.pane)
		return tea.Batch(m.sync(), func() tea.Msg { return f })
	case msg.open != "" && !g.opened:
		g.opened = true
		m.note, m.bad = "Opening Claude"+where+"…", false
		m.thread, m.menu = false, nil
		o := OpenClaude(msg.open)
		return func() tea.Msg { return o }
	case m.now().After(g.until):
		delete(m.giving, msg.thread)
		m.note, m.bad = "No Claude took it: "+typeRead(msg.thread, g.h.Mine)+".", true
		return m.sync()
	}
	return nil
}

// retry tries Deps.Hand again on each given document not handed yet.
func (m *Model) retry() tea.Cmd {
	var cmds []tea.Cmd
	for t := range m.giving {
		cmds = append(cmds, m.handOver(t))
	}
	return tea.Batch(cmds...)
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
			hs = append(hs, Handover{Thread: r.thread, Seq: d.Seq, From: d.From, Project: t.Messages[0].To.Project, Mine: r.mine, Sum: x.Sum})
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
