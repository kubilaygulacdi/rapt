package inbox

import (
	"slices"
	"strings"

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
// that did not at the last look. The first sync only learns them.
func (m *Model) alert() tea.Cmd {
	if !m.synced {
		return nil
	}
	now, old := map[need]bool{}, m.needing
	var text []string
	for _, r := range slices.Concat(m.snap.secs[1], m.snap.secs[0]) {
		if r = m.state(r); r.item() && r.glyph == needs {
			k := need{r.thread, r.kind, r.seq}
			if now[k] = true; old != nil && !old[k] {
				text = append(text, r.project+": "+r.status)
			}
		}
	}
	if m.needing = now; len(text) == 0 {
		return nil
	}
	a := Alert(strings.Join(text, " · "))
	return func() tea.Msg { return a }
}
