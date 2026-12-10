package inbox

import (
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

// What needs me (docs/design.md §2.4): a row is bold while its latest
// state is new to me, until I open it; the headings count the rows that
// need me, and the workspace says how many (Needs) and rings once for each
// new one (Alert).

// need is a row that needs me, at its seq.
type need struct {
	thread string
	kind   byte
	seq    int
}

// unseen reports whether r's latest state is new to me: I have not opened
// its thread since.
func (m *Model) unseen(r row) bool { return r.item() && r.ver > m.seen[r.thread] }

// saw records that I saw rs as they are now, here and through Deps.Saw.
func (m *Model) saw(rs ...row) {
	got := map[string]int{}
	for _, r := range rs {
		if m.unseen(r) {
			m.seen[r.thread], got[r.thread] = r.ver, r.ver
		}
	}
	if len(got) > 0 && m.deps.Saw != nil {
		m.deps.Saw(got)
	}
}

// needs is how many of rs need me.
func (m *Model) needs(rs []row) int {
	n := 0
	for _, r := range rs {
		if r.item() && m.state(r).glyph == needs {
			n++
		}
	}
	return n
}

// Needs is how many rows need me, Inbox and Outbox: the workspace's status
// bar and window title say so.
func (m *Model) Needs() int { return m.needs(m.snap.secs[0]) + m.needs(m.snap.secs[1]) }

// alert notes the rows that need me now, and returns an Alert for those
// that did not at the last look, and tells my session of those I must act
// on in rapt (attend). The first sync only learns them.
func (m *Model) alert() tea.Cmd {
	if !m.synced {
		return nil
	}
	now, old := map[need]bool{}, m.needing
	var text []string
	var cmds []tea.Cmd
	for i, sec := range m.snap.secs[:2] {
		for _, r := range sec {
			if r = m.state(r); r.item() && r.glyph == needs {
				k := need{r.thread, r.kind, r.seq}
				if now[k] = true; old != nil && !old[k] && !m.quiet(r) {
					text = append(text, r.project+": "+r.full)
					cmds = append(cmds, m.attend(r, i == 1))
				}
			}
		}
	}
	if m.needing = now; len(text) == 0 {
		return nil
	}
	a := Alert(strings.Join(text, " · "))
	return tea.Batch(append(cmds, func() tea.Msg { return a })...)
}

// quiet reports whether r needs me for what I know already: a request
// whose agent's draft is ready, which lands as its own row, or whose agent
// I stopped.
func (m *Model) quiet(r row) bool {
	a := m.agentOf(r)
	if r.kind != 'R' || a == nil || a.end.IsZero() {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stopped || a.status == "draft ready"
}

// attend tells my session, through Deps.Attend, that r, which newly needs
// me, waits for me in rapt, once per thread and seq: my draft (in the
// Inbox, in), an answer to deliver, a request whose agent stopped.
func (m *Model) attend(r row, in bool) tea.Cmd {
	n := map[byte]string{'D': map[bool]string{false: "send", true: "reply"}[in], 'A': "deliver"}[r.kind]
	if a := m.agentOf(r); r.kind == 'R' && a != nil && !a.end.IsZero() {
		n = "stopped" // failed, or stopped short of a draft (quiet)
	}
	k := need{thread: r.thread, seq: r.seq}
	if n == "" || m.told[k] || m.deps.Attend == nil {
		return nil
	}
	m.told[k] = true
	attend, ctx := m.deps.Attend, m.ctx
	at := Attention{Thread: r.thread, Need: n, Seq: r.seq, Other: r.other, Project: r.project, Mine: r.mine}
	return func() tea.Msg { attend(ctx, at); return nil }
}

// pendFor is how long a draft to open by itself (Deps.Opens) waits for
// its row to show before it is dropped.
const pendFor = time.Minute

// openPending opens the approve screen of the first draft to open by
// itself (Deps.Opens) whose row shows, as Enter on that row would, once no
// gate screen is open or opening, no question waits for a key and no
// actions menu is open. The
// keys typed ahead, as in a Claude pane, are dropped first, and keys count
// only once they stop for a moment (mode 'h', as when the answer form
// hands over). A draft with answers left to me doesn't open by itself.
func (m *Model) openPending() tea.Cmd {
	if len(m.pending) == 0 || !m.synced || m.gate != nil || m.opening || m.question != nil || m.menu != nil {
		return nil
	}
	now := m.deps.Now()
	rows := m.rows()
	for j := 0; j < len(m.pending); j++ {
		p := m.pending[j]
		i := slices.IndexFunc(rows, func(r row) bool { return r.kind == 'D' && r.thread == p.thread })
		if i < 0 && now.Sub(p.at) < pendFor {
			continue // its row is not read yet: after the next sync
		}
		m.pending = slices.Delete(m.pending, j, j+1)
		j--
		if i < 0 || rows[i].todo != "" {
			continue
		}
		r := rows[i]
		m.cur, m.thread = i, false
		m.saw(r)
		m.opening, m.auto, m.cancel, m.note = true, true, false, "opening "+r.title+"…"
		return m.open(false, r.thread, r.seq, 0)
	}
	return nil
}
