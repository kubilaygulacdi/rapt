package inbox

import (
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// The mouse, as the workspace's sidebar slot gets it: coordinates relative
// to the model's box, 0,0 its top-left cell, the slot's or, while Takeover
// is true, the whole area's.

// part is a piece of a bar: text, or a button "[ … ]" that presses key.
type part struct{ text, key string }

// bar is a line of rapt's own text and buttons: the keys of a gate or the
// thread screen. Nothing someone else wrote goes on one.
type bar []part

func (b bar) String() string {
	var s strings.Builder
	for _, p := range b {
		s.WriteString(p.text)
	}
	return s.String()
}

// at is the key of the button at column x of b drawn w columns wide, or "".
// Only a button wholly on screen has one; a bar wider than w is cut to w-1
// columns and "…".
func (b bar) at(x, w int) string {
	if ansi.StringWidth(b.String()) > w {
		w--
	}
	for _, p := range b {
		pw := ansi.StringWidth(p.text)
		if x >= 0 && x < pw && pw <= w {
			return p.key
		}
		x, w = x-pw, w-pw
	}
	return ""
}

// selected is the selected row.
func (m *Model) selected() row { return m.rows()[min(m.cur, len(m.rows())-1)] }

// threadBar is the thread screen's buttons, back and, if Needs me has a
// draft or an answer of the open thread (the selected row first), send or
// deliver it, and if it has a request of it to answer, research it; on an
// agent's transcript, back and, once its draft is listed, send it. A click
// selects that row, at[key], and presses its key.
func (m *Model) threadBar() (b bar, at map[string]int) {
	rows, r := m.rows(), m.selected()
	b, at = bar{{"[ Back ]", "q"}}, map[string]int{}
	add := func(p part, i int) {
		if i >= 0 {
			b, at[p.key] = append(bar{p, {" ", ""}}, b...), i
		}
	}
	if a := m.agentOf(r); a != nil {
		add(part{"[ Send ]", "a"}, m.draftRow(a))
		return b, at
	}
	add(part{"[ Research ]", "r"}, slices.IndexFunc(rows, func(x row) bool { return x.thread == r.thread && x.kind == 'R' }))
	i := slices.IndexFunc(rows, func(x row) bool { return x.thread == r.thread && (x.kind == 'D' || x.kind == 'A') })
	if r.kind == 'D' || r.kind == 'A' {
		i = m.cur
	}
	if i >= 0 {
		add(map[byte]part{'D': {"[ Send ]", "a"}, 'A': {"[ Deliver ]", "d"}}[rows[i].kind], i)
	}
	return b, at
}

// click is the key a left click at c presses: a button's on a gate's last
// line, a question's or the thread screen's, or enter on the selected row.
// A click on another row selects it; anywhere but on a question's buttons
// it drops the question.
func (m *Model) click(c tea.Mouse) string {
	if c.Button != tea.MouseLeft || c.X < 0 || c.Y < 0 || c.X >= m.w || c.Y >= m.h { // the box's border, or beyond
		return ""
	} else if g := m.gate; g != nil {
		if m.w < gateW || m.h < gateH || c.Y != m.h-1 { // as small, it takes only Esc
			return ""
		}
		return g.bar(m.answers >= g.fence, m.w).at(c.X, m.w)
	} else if a := m.question; a != nil {
		if k := a.bar().at(c.X, m.w); c.Y == m.h-1 && k != "" {
			return k
		}
		m.question = nil
	} else if b, at := m.threadBar(); m.thread && c.Y == m.h-1 {
		k := b.at(c.X, m.w)
		if i, ok := at[k]; ok {
			m.cur = i
		}
		return k
	}
	rows, body := m.rows(), m.h-len(m.foot())
	r := max(m.cur-body+2, 0) + c.Y
	switch {
	case !m.synced || c.X >= m.side() || c.Y >= body || r >= len(rows) || rows[r].kind == 'h':
	case r == m.cur:
		return "enter"
	default:
		m.cur, m.scroll = r, 0
	}
	return ""
}

// wheel scrolls by 3 lines: a gate's text while it reads, as the arrow keys
// do, the thread under the pointer, or, over the rows, the selection by one.
func (m *Model) wheel(c tea.Mouse) {
	d := map[tea.MouseButton]int{tea.MouseWheelUp: -1, tea.MouseWheelDown: 1}[c.Button]
	switch g := m.gate; {
	case c.X < 0 || c.Y < 0 || c.X >= m.w || c.Y >= m.h:
	case g != nil:
		if g.mode == 0 && m.w >= gateW && m.h >= gateH { // its view notes the last line seen
			g.top = max(g.top+3*d, 0)
		}
	case c.X >= m.side():
		m.scroll = max(m.scroll+3*d, 0)
	default:
		m.move(d)
	}
}

// looked ends the second a new row was selected for, the looks-th.
type looked int

// mark keeps the rows of secs that no sync listed before, or that are new
// still, as new; the first sync only learns what is there. AGENTS rows
// stay new as they were.
func (m *Model) mark(secs [4][]row) {
	known, fresh := map[row]bool{}, map[row]bool{}
	for r := range m.fresh {
		if r.kind == 'G' {
			fresh[r] = true
		}
	}
	for _, sec := range secs[:3] {
		for _, r := range sec {
			known[r] = true
			if m.synced && (m.fresh[r] || !m.known[r]) {
				fresh[r] = true
			}
		}
	}
	m.known, m.fresh = known, fresh
}

// watch notes the row selected where it shows; one that stays selected for
// a second, while new, is new no more.
func (m *Model) watch() tea.Cmd {
	r := m.selected()
	if !m.focused || !m.synced || m.gate != nil {
		r = row{}
	}
	if r == m.looking {
		return nil
	}
	m.looking, m.looks = r, m.looks+1
	if n := m.looks; m.fresh[r] {
		return m.deps.Tick(time.Second, func(time.Time) tea.Msg { return looked(n) })
	}
	return nil
}
