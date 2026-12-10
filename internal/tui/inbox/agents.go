package inbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/harness"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// Agents (docs/design.md §2.4): [ Draft answer ] on a request to answer
// runs the responder on it in the background, as 'rapt reply --agent' does
// (Deps.Research), and its draft lands on the request's row for the gate.
// While it works, the request's row spins and shows its time, Enter there
// its live transcript, and [ Stop ] stops it.

// MaxAgents is how many agents of a session run at once: each is a
// headless Claude run on a snapshot of the repo, paid for by me, and
// requests that arrive start them by themselves, so a flood of requests
// must not start a flood of runs. The rest wait on their rows, in the
// order they came, and start as runs end.
const MaxAgents = 2

// AgentEvery is how often the sidebar reads its running agents and turns
// its spinners while one runs; SpinEvery how often it turns them while
// none runs, so a thread that waits for days costs little.
const (
	AgentEvery = 150 * time.Millisecond
	SpinEvery  = 800 * time.Millisecond
)

// agent is one run of this session. Its goroutine writes the fields under
// mu; the rest are the UI goroutine's.
type agent struct {
	thread, project string
	seq             int       // of the request it answers
	start, end      time.Time // end: zero until the UI saw the run end
	ctx             context.Context
	cancel          context.CancelFunc
	done            chan struct{}
	queued          bool // waiting for a run of the MaxAgents to end; no goroutine yet

	mu      sync.Mutex
	lines   []string // the transcript so far: rapt's lines and the agent's events, printable
	status  string   // once it ended: "draft ready", "stopped: …" or "failed: …"
	cost    *float64
	draft   message.Message
	stopped bool // stopped by me: [ Stop ], or quitting
}

// run runs research for a.thread until it ends or ctx is cancelled.
func (a *agent) run(ctx context.Context, research func(context.Context, string, func(string), func(harness.Event)) (message.Message, string, error)) {
	defer close(a.done)
	draft, stopped, err := research(ctx, a.thread, func(s string) { a.add(nil, one(s)) }, func(ev harness.Event) {
		var cost *float64
		if ev.Kind == harness.Result {
			cost = &ev.CostUSD
		}
		a.add(cost, event(ev)...)
	})
	a.mu.Lock()
	defer a.mu.Unlock()
	switch a.draft = draft; {
	case err != nil && a.stopped:
		a.status = "stopped: by you"
	case err != nil:
		a.status = "failed: " + err.Error()
	case stopped != "":
		a.status = "stopped: " + stopped
	default:
		a.status = "draft ready"
	}
}

// add adds lines to the transcript, and the cost once known.
func (a *agent) add(cost *float64, lines ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lines = append(a.lines, lines...)
	if cost != nil {
		a.cost = cost
	}
}

// event is ev as the transcript view shows it, through flow.Printable: a
// tool call as its name and path or pattern, as 'rapt reply --agent'
// prints it, and the agent's text after the gutter, as its own words.
// Tool results are never events.
func event(ev harness.Event) []string {
	switch ev.Kind {
	case harness.Init:
		return []string{one("agent: started, model " + ev.Model)}
	case harness.Tool:
		return []string{one("agent: " + strings.Join(strings.Fields(strings.Join([]string{ev.Tool, ev.Pattern, ev.Glob, ev.Path}, " ")), " "))}
	case harness.Result:
		return []string{one(fmt.Sprintf("agent: finished: %s after %d turns, $%.4f", ev.Status, ev.Turns, ev.CostUSD))}
	case harness.Text:
		var out []string
		for _, l := range strings.Split(strings.TrimRight(flow.Printable(ev.Text), "\n"), "\n") {
			out = append(out, flow.Gutter+l)
		}
		return out
	}
	return nil
}

// transcript is a's live transcript view from line top, at most n lines w
// columns wide: its row's line in full, then rapt's lines and the agent's
// events so far, its text after the gutter. It opens at its end and keeps
// to it as lines come, until scrolled away from it.
func (m *Model) transcript(a *agent, top, n, w int) []string {
	head := m.label(a)
	a.mu.Lock()
	src := slices.Clone(a.lines)
	a.mu.Unlock()
	lines := strings.Split(ansi.Hardwrap(head, w, true), "\n")
	lines = append(lines, "")
	for _, l := range src {
		if !strings.HasPrefix(l, flow.Gutter) {
			lines = append(lines, strings.Split(ansi.Hardwrap(l, w, true), "\n")...)
		} else {
			lines = append(lines, strings.Split(strings.TrimSuffix(flow.Screen(strings.TrimPrefix(l, flow.Gutter)+"\n", w), "\n"), "\n")...)
		}
	}
	end := max(len(lines)-n, 0)
	if a != m.viewed || m.tail && top == m.shown {
		top = end
	}
	top = min(top, end)
	m.viewed, m.tail, m.scroll, m.shown = a, top == end, top, top
	return lines[top:min(len(lines), top+n)]
}

// stop cancels the run: it ends with no draft.
func (a *agent) stop() {
	a.mu.Lock()
	a.stopped = true
	a.mu.Unlock()
	a.cancel()
}

// state is the run's status: "waiting" while queued, "running" until the
// UI saw it end.
func (a *agent) state() string {
	if a.queued {
		return "waiting"
	}
	if a.end.IsZero() {
		return "running"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status
}

// elapsed is a's run time so far, as m:ss.
func (m *Model) elapsed(a *agent) string {
	end := a.end
	if end.IsZero() {
		end = m.deps.Now()
	}
	d := max(end.Sub(a.start), 0).Round(time.Second)
	return fmt.Sprintf("%d:%02d", int(d.Minutes()), int(d.Seconds())%60)
}

// label is a's transcript header: thread, project, status, elapsed time
// and the cost once known.
func (m *Model) label(a *agent) string {
	s := fmt.Sprintf("%s %s %s %s", a.thread, a.project, a.state(), m.elapsed(a))
	a.mu.Lock()
	if a.cost != nil {
		s += fmt.Sprintf(" $%.2f", *a.cost)
	}
	a.mu.Unlock()
	return one(s)
}

// agentOf is the agent whose work r shows, the last started on r's
// request or the one whose draft r is, or nil.
func (m *Model) agentOf(r row) *agent {
	for _, a := range slices.Backward(m.agents) {
		a.mu.Lock()
		d := a.draft
		a.mu.Unlock()
		if a.thread == r.thread && (r.kind == 'R' && a.seq == r.seq || r.kind == 'D' && d.Seq == r.seq) {
			return a
		}
	}
	return nil
}

// Running is how many agents of this session still run, not counting
// those waiting to start. Quitting stops them (Close).
func (m *Model) Running() int {
	n := 0
	for _, a := range m.agents {
		if a.end.IsZero() && !a.queued {
			n++
		}
	}
	return n
}

// Quit is tea.Quit, after a y/n while agents run and no gate screen is
// open.
func (m *Model) Quit() tea.Cmd {
	if n := m.Running(); n > 0 && m.gate == nil {
		m.question = &question{fmt.Sprintf("Quit and stop %d running agent(s)?", n), func() tea.Cmd { return tea.Quit }}
		return nil
	}
	return tea.Quit
}

// research starts an agent on r, a request to answer, unless one works on
// or waits for its thread already: at once while fewer than MaxAgents
// run, else once enough of them ended.
func (m *Model) research(r row) tea.Cmd {
	m.drop()
	if slices.ContainsFunc(m.agents, func(a *agent) bool { return a.thread == r.thread && a.end.IsZero() }) || m.deps.Research == nil {
		return nil
	}
	ctx, cancel := context.WithCancel(m.ctx)
	a := &agent{thread: r.thread, seq: r.seq, start: m.deps.Now(), ctx: ctx, cancel: cancel, done: make(chan struct{}), queued: true}
	if t := m.snap.states[r.thread]; len(t.Messages) > 0 {
		a.project = t.Messages[0].To.Project
	}
	m.agents = append(m.agents, a)
	m.launch()
	m.keep(r) // its row spins now, among the busy ones
	return m.agentTick()
}

// launch starts the agents waiting, oldest first, while fewer than
// MaxAgents run, once those with nothing left to answer are dropped.
func (m *Model) launch() {
	m.drop()
	for _, a := range m.agents {
		if a.queued && m.Running() < MaxAgents {
			a.queued, a.start = false, m.deps.Now()
			go a.run(a.ctx, m.deps.Research)
		}
	}
}

// drop removes the agents waiting whose request no longer waits for an
// answer: answered meanwhile, or a draft of mine for it there now (in my
// own Claude, say), or a follow-up after it, so its row is no longer that
// request's; or handed to my own Claude by Route.
func (m *Model) drop() {
	m.agents = slices.DeleteFunc(m.agents, func(a *agent) bool {
		stale := a.queued && (m.routed[a.thread] == a.seq || !slices.ContainsFunc(m.snap.secs[1], func(r row) bool {
			return r.kind == 'R' && r.thread == a.thread && r.seq == a.seq
		}))
		if stale {
			a.cancel()
		}
		return stale
	})
}

// stopAgent stops a: a run is cancelled; one still waiting ends at once,
// with no run.
func (m *Model) stopAgent(a *agent) {
	if !a.queued {
		a.stop()
		return
	}
	a.queued, a.end = false, m.deps.Now()
	a.mu.Lock()
	a.stopped, a.status = true, "stopped: by you"
	a.mu.Unlock()
	a.cancel()
	close(a.done)
}

// handed is whether Deps.Answer handed thread's answer to my own session.
type handed struct {
	thread string
	ok     bool
}

// route gives what the read before, old, did not hold to my own session:
// each request or follow-up to answer (Deps.Route), or else to an agent,
// as [ Draft answer ] does; each answer to my request to deliver
// (Deps.Answer); and each reply to my document (Deps.Reply), off the UI
// goroutine. Without them nothing happens by itself.
func (m *Model) route(old snapshot) tea.Cmd {
	seen := map[news]bool{}
	for _, n := range old.news {
		seen[news{n.thread, n.seq, ""}] = true
	}
	var cmds []tea.Cmd
	// Not while a deliver screen is open or opening: its own answer there
	// waits for its human's y.
	delivering := m.opening || m.gate != nil && m.gate.deliver
	for _, r := range m.snap.secs[0] {
		if answer, ctx := m.deps.Answer, m.ctx; answer != nil && r.kind == 'A' && !seen[news{r.thread, r.seq, ""}] && !(delivering && (m.gate == nil || m.gate.ans.Msg.Thread == r.thread)) {
			m.handing[r.thread] = r.seq
			cmds = append(cmds, func() tea.Msg { return handed{r.thread, answer(ctx, r.thread, r.seq)} })
		}
	}
	for _, sec := range m.snap.secs[:2] { // a reply to my document, to the session that drafted in the thread
		for _, r := range sec {
			if _, busy := m.replying[r.thread]; m.deps.Reply != nil && r.kind == 't' && r.reply && m.state(r).glyph == needs && r.status == "replied" && !busy && !seen[news{r.thread, r.give, ""}] {
				if hs := m.unread(r, seen, m.snap.me); len(hs) > 0 {
					cmds = append(cmds, m.reply(hs))
				}
			}
		}
	}
	if m.deps.Route == nil {
		return tea.Batch(cmds...)
	}
	for _, r := range m.snap.secs[1] {
		i := slices.IndexFunc(m.snap.states[r.thread].Messages, func(x message.Message) bool { return x.Seq == r.seq })
		if r.kind != 'R' || seen[news{r.thread, r.seq, ""}] || i < 0 {
			continue
		}
		if m.deps.Route(m.snap.states[r.thread].Messages[i]) {
			m.routed[r.thread] = r.seq
		} else {
			cmds = append(cmds, m.research(r))
		}
	}
	return tea.Batch(append(cmds, m.agentTick())...)
}

// agentTicked is the tick of the agents' loop.
type agentTicked struct{}

// agentTick schedules the next look at the agents while one runs, or the
// next turn of the spinners while a row spins.
func (m *Model) agentTick() tea.Cmd {
	d := AgentEvery
	if m.ticking {
		return nil
	} else if m.Running() == 0 {
		if !slices.ContainsFunc(m.rows(), func(r row) bool { return r.item() && m.state(r).glyph == busy }) {
			return nil
		}
		d = SpinEvery
	}
	m.ticking = true
	return m.deps.Tick(d, func(time.Time) tea.Msg { return agentTicked{} })
}

// ticked turns the spinners, notes the agents that ended, and syncs once a
// run ended, so its draft shows.
// The selection stays on its row, which may have moved.
func (m *Model) ticked() tea.Cmd {
	m.ticking, m.spin = false, m.spin+1
	ended, sel := false, m.selected()
	defer m.keep(sel)
	for _, a := range m.agents {
		select {
		case <-a.done:
			if a.end.IsZero() {
				a.end, ended = m.deps.Now(), true
			}
		default:
		}
	}
	var sync tea.Cmd
	if ended {
		m.launch()
		sync = m.sync()
	}
	return tea.Batch(sync, m.retry(), m.agentTick())
}

// stopAgents stops every agent, running or waiting, and waits for them to
// end.
func (m *Model) stopAgents() {
	for _, a := range m.agents {
		m.stopAgent(a)
	}
	for _, a := range m.agents {
		<-a.done
	}
}

// question is a y/n question on the inbox's last line: y does yes, any other
// key or a click elsewhere drops it.
type question struct {
	q   string
	yes func() tea.Cmd
}

func (a *question) bar() bar {
	return bar{{a.q + " y / n  ", ""}, {"[ Yes ]", "y"}, {" ", ""}, {"[ No ]", "n"}}
}

// keep selects sel's thread's row again, after the rows' order changed.
func (m *Model) keep(sel row) {
	if i := slices.IndexFunc(m.rows(), func(r row) bool { return sel.thread != "" && r.thread == sel.thread }); i >= 0 {
		m.cur = i
	}
}
