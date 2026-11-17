package inbox

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/harness"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// The AGENTS section (docs/design.md §2.4): r on a request to answer runs
// the responder on it in the background, as 'rapt reply --agent' does
// (Deps.Research), and its draft lands in Needs me for the gate. Each run
// of this session is a row with its status; x stops a running one.

// AgentEvery is how often the sidebar reads its running agents.
const AgentEvery = 500 * time.Millisecond

// agent is one run of this session. Its goroutine writes the fields under
// mu; the rest are the UI goroutine's.
type agent struct {
	n               int // its number in this session, 1 first: its row's seq
	thread, project string
	start, end      time.Time // end: zero until the UI saw the run end
	cancel          context.CancelFunc
	done            chan struct{}
	shown           string // the status its row showed last

	mu      sync.Mutex
	status  string // once it ended: "draft ready", "stopped: …" or "failed: …"
	cost    *float64
	stopped bool // stopped by me: x, or quitting
}

func (a *agent) row() row { return row{kind: 'G', thread: a.thread, seq: a.n} }

// run runs research for a.thread until it ends or ctx is cancelled.
func (a *agent) run(ctx context.Context, research func(context.Context, string, func(string), func(harness.Event)) (message.Message, string, error)) {
	defer close(a.done)
	_, stopped, err := research(ctx, a.thread, func(string) {}, func(ev harness.Event) {
		if ev.Kind == harness.Result {
			a.mu.Lock()
			a.cost = &ev.CostUSD
			a.mu.Unlock()
		}
	})
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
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

// stop cancels the run: it ends with no draft.
func (a *agent) stop() {
	a.mu.Lock()
	a.stopped = true
	a.mu.Unlock()
	a.cancel()
}

// state is the run's status, "running" until the UI saw it end.
func (a *agent) state() string {
	if a.end.IsZero() {
		return "running"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status
}

// label is a's row: thread, project, status, elapsed time and the cost
// once known.
func (m *Model) label(a *agent) string {
	end := a.end
	if end.IsZero() {
		end = m.deps.Now()
	}
	d := max(end.Sub(a.start), 0).Round(time.Second)
	s := fmt.Sprintf("%s %s %s %d:%02d", a.thread, a.project, a.state(), int(d.Minutes()), int(d.Seconds())%60)
	a.mu.Lock()
	if a.cost != nil {
		s += fmt.Sprintf(" $%.2f", *a.cost)
	}
	a.mu.Unlock()
	return one(s)
}

// text is what r's row says.
func (m *Model) text(r row) string {
	if a := m.agentOf(r); a != nil {
		return m.label(a)
	}
	return r.label
}

// agentOf is the agent of an AGENTS row, or nil.
func (m *Model) agentOf(r row) *agent {
	if r.kind != 'G' || r.seq < 1 || r.seq > len(m.agents) {
		return nil
	}
	return m.agents[r.seq-1]
}

func (m *Model) agentRows() []row {
	out := make([]row, len(m.agents))
	for i, a := range m.agents {
		out[i] = a.row()
	}
	return out
}

// Running is how many agents of this session still run. Quitting stops
// them (Close).
func (m *Model) Running() int {
	n := 0
	for _, a := range m.agents {
		if a.end.IsZero() {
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

// research starts an agent on r's thread, a request to answer, or selects
// the one running on it.
func (m *Model) research(r row) tea.Cmd {
	if i := slices.IndexFunc(m.agents, func(a *agent) bool { return a.thread == r.thread && a.end.IsZero() }); i >= 0 {
		m.cur, m.scroll, m.note = slices.Index(m.rows(), m.agents[i].row()), 0, "the agent for "+r.thread+" runs: x stops it"
		return nil
	} else if m.deps.Research == nil {
		return nil
	}
	ctx, cancel := context.WithCancel(m.ctx)
	a := &agent{n: len(m.agents) + 1, thread: r.thread, start: m.deps.Now(), cancel: cancel, done: make(chan struct{}), shown: "running"}
	if t := m.snap.states[r.thread]; len(t.Messages) > 0 {
		a.project = t.Messages[0].To.Project
	}
	sel := m.selected()
	m.agents = append(m.agents, a)
	m.cur = max(slices.Index(m.rows(), sel), 0)
	m.note = "an agent answers " + r.thread + " in the background: see AGENTS, where x stops it"
	go a.run(ctx, m.deps.Research)
	return m.agentTick()
}

// agentTicked is the tick of the agents' loop.
type agentTicked struct{}

// agentTick schedules the next look at the agents while one runs.
func (m *Model) agentTick() tea.Cmd {
	if m.ticking || m.Running() == 0 {
		return nil
	}
	m.ticking = true
	return m.deps.Tick(AgentEvery, func(time.Time) tea.Msg { return agentTicked{} })
}

// ticked notes the agents that ended, marks the rows whose status changed
// new, and syncs once a run ended, so its draft shows in Needs me.
func (m *Model) ticked() tea.Cmd {
	m.ticking = false
	ended := false
	for _, a := range m.agents {
		select {
		case <-a.done:
			if a.end.IsZero() {
				a.end, ended = m.deps.Now(), true
			}
		default:
		}
		if s := a.state(); s != a.shown {
			a.shown, m.fresh[a.row()] = s, true
		}
	}
	var sync tea.Cmd
	if ended {
		if sync = m.sync(); sync == nil && m.syncing {
			m.again = true
		}
	}
	return tea.Batch(sync, m.agentTick())
}

// stopAgents stops every running agent and waits for them to end.
func (m *Model) stopAgents() {
	for _, a := range m.agents {
		a.stop()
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

func (a *question) bar() bar { return bar{{a.q + " ", ""}, {"[ y ]", "y"}, {" ", ""}, {"[ n ]", "n"}} }
