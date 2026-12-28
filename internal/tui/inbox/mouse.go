package inbox

import (
	"strings"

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

// keys is the keys of b's buttons, in order.
func (b bar) keys() []string {
	var out []string
	for _, p := range b {
		if p.key != "" {
			out = append(out, p.key)
		}
	}
	return out
}

// focus is b as shown with its i-th button reversed, the one Enter presses.
func (b bar) focus(i int) string {
	var s strings.Builder
	n, k := max(len(b.keys()), 1), 0
	for _, p := range b {
		if p.key == "" {
			s.WriteString(p.text)
			continue
		} else if k == i%n {
			s.WriteString(rev.Styled(p.text))
		} else {
			s.WriteString(p.text)
		}
		k++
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

// click is the key a left click at c presses: a button's on a gate's last
// line or a question's, or row on either line of a row, which it selects
// first: it opens on the reading screen. On the selected row's ⋯ it opens
// the row's actions menu instead, as a right click does. On the reading
// screen it opens or folds a title (clickReading). Anywhere but on a
// question's buttons it drops the question.
func (m *Model) click(c tea.Mouse) string {
	if c.Button != tea.MouseLeft || c.X < 0 || c.Y < 0 || c.X >= m.w || c.Y >= m.h { // the box's border, or beyond
		return ""
	} else if g := m.gate; g != nil {
		if m.w < gateW || m.h < gateH || c.Y != m.h-1 { // as small, it takes only Esc
			return ""
		}
		return g.bar(m.answers >= g.fence, m.w).at(c.X, m.w)
	} else if a := m.question; a != nil {
		if k := a.bar(m.w).at(c.X, m.w); c.Y == m.h-1 && k != "" {
			return k
		}
		m.question = nil
	}
	rows, body := m.rows(), m.h-len(m.foot())
	if x := map[bool]int{false: m.side() + 1}[m.side() == m.w]; m.synced && c.X >= x && (m.thread || x > 0) {
		m.clickReading(c.Y)
		return ""
	}
	switch n, sub := rowAt(rows, m.top(body), c.Y); {
	case !m.synced || c.X >= m.side() || m.thread && m.side() == m.w || c.Y >= body || n < 0 || !rows[n].pick():
	case n == m.cur && sub == 0 && m.button(rows[n], c.X): // the selected row's ⋯: its actions menu, below the row
		m.openMenu(rows[n], c.X, c.Y+height(rows[n]))
	default:
		if n != m.cur {
			m.cur, m.scroll, m.parked = n, 0, false
		}
		return "row"
	}
	return ""
}

// wheel scrolls by 3 lines: a gate's text while it reads, as the arrow keys
// do, the reading screen under the pointer, or, over the rows, the
// selection by one. On a gate screen asked to confirm, reaching the end of
// the text shows the confirm line (wanted).
func (m *Model) wheel(c tea.Mouse) tea.Cmd {
	d := map[tea.MouseButton]int{tea.MouseWheelUp: -1, tea.MouseWheelDown: 1}[c.Button]
	switch g := m.gate; {
	case c.X < 0 || c.Y < 0 || c.X >= m.w || c.Y >= m.h:
	case g != nil:
		if (g.mode == 0 || g.dialog()) && m.w >= gateW && m.h >= gateH { // its view notes the last line seen
			g.top = max(g.top+3*d, 0)
			return m.wanted(g, false)
		}
	case c.X >= m.side() || m.thread && m.side() == m.w:
		m.scroll = max(m.scroll+3*d, 0)
	default:
		m.move(d)
	}
	return nil
}
