package inbox

import (
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
)

// SpinEvery is how often the sidebar turns its spinners while a row
// spins: only while something goes to my agent or my Claude.
const SpinEvery = 800 * time.Millisecond

// handed is whether Deps.Answer handed thread's answer to my own session.
type handed struct {
	thread string
	ok     bool
}

// route gives what the read before, old, did not hold to my own session:
// each answer to my request to deliver (Deps.Answer), and each reply to my
// document (Deps.Reply), off the UI goroutine. Without them nothing
// happens by itself.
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
	return tea.Batch(append(cmds, m.spinTick())...)
}

// spinTicked is the tick of the spinners' loop.
type spinTicked struct{}

// spinTick also drives handoff retries, even if another workspace
// removed the last visible row while the agent was starting.
func (m *Model) spinTick() tea.Cmd {
	if m.ticking || len(m.giving) == 0 && !slices.ContainsFunc(m.rows(), func(r row) bool { return r.item() && moving(m.state(r)) }) {
		return nil
	}
	m.ticking = true
	return m.deps.Tick(SpinEvery, func(time.Time) tea.Msg { return spinTicked{} })
}

// ticked turns the spinners and tries again to hand the documents I gave
// (retry). The selection stays on its row, which may have moved.
func (m *Model) ticked() tea.Cmd {
	m.ticking, m.spin = false, m.spin+1
	defer m.keep(m.selected())
	return tea.Batch(m.retry(), m.spinTick())
}

// question is a y/n question on the inbox's last line: y does yes, any other
// key or a click elsewhere drops it.
type question struct {
	q   string
	yes func() tea.Cmd
}

func (a *question) bar(width int) bar {
	b := bar{{a.q + " y / n  ", ""}, {"[ Yes ]", "y"}, {" ", ""}, {"[ No ]", "n"}}
	if len(b.String()) > width {
		b[0].text = a.q + " "
	}
	return b
}

// keep selects sel's thread's row again, after the rows' order changed.
func (m *Model) keep(sel row) {
	if i := slices.IndexFunc(m.rows(), func(r row) bool { return sel.thread != "" && r.thread == sel.thread }); i >= 0 {
		m.cur = i
	}
}
