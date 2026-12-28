package app

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/term"
)

// noteFor is how long a note such as "copied 12 chars" stays, and
// noticeFor a sidebar's notice.
var noteFor, noticeFor = 2 * time.Second, 10 * time.Second

// say shows note in the status bar for d.
func (a *App) say(note string, d time.Duration) tea.Cmd {
	a.notes++
	n := a.notes
	a.note = note
	return tea.Tick(d, func(time.Time) tea.Msg { return noteMsg(n) })
}

// doubleClick is the most time between two clicks on a cell that select
// the word there.
const doubleClick = 400 * time.Millisecond

type noteMsg int

// selection is a left-button drag selecting text inside r, from the press
// at (ax, ay) to the pointer at (x, y), in window cells. It selects once
// the pointer has left the press's cell.
type selection struct {
	r            rect
	ax, ay, x, y int
	moved        bool
}

func (s *selection) move(x, y int) {
	s.x, s.y = min(max(x, s.r.x), s.r.x+s.r.w-1), min(max(y, s.r.y), s.r.y+s.r.h-1)
	s.moved = s.moved || s.x != s.ax || s.y != s.ay
}

// span is the columns [x0, x1) selected in row y, as a terminal selects:
// from the start to the end point, whole rows between.
func (s *selection) span(y int) (x0, x1 int) {
	if s == nil || !s.moved {
		return 0, 0
	}
	a, b := [2]int{s.ay, s.ax}, [2]int{s.y, s.x}
	if b[0] < a[0] || b[0] == a[0] && b[1] < a[1] {
		a, b = b, a
	}
	if y < a[0] || y > b[0] {
		return 0, 0
	}
	x0, x1 = s.r.x, s.r.x+s.r.w
	if y == a[0] {
		x0 = a[1]
	}
	if y == b[0] {
		x1 = b[1] + 1
	}
	return x0, x1
}

// word selects the word around the press in row, the frame row it is on.
func (s *selection) word(row string) {
	in := func(x int) bool { return strings.TrimSpace(ansi.Strip(ansi.Cut(row, x, x+1))) != "" }
	for s.ax > s.r.x && in(s.ax-1) {
		s.ax--
	}
	for s.x < s.r.x+s.r.w-1 && in(s.x+1) {
		s.x++
	}
	s.moved = in(s.x)
}

type clickAt struct {
	at   time.Time
	x, y int
}

// mouse routes a mouse event: to the sidebar, relative to its area, as the
// Sidebar interface says; a click on a tab's title to that tab; else it
// focuses the pane under a click or the wheel and passes the event to the
// focused pane relative to it, if inside it (a release always, so a drag
// ends). A left drag selects text where nothing takes the mouse: in the
// sidebar's area or a pane whose program doesn't report the mouse. The
// release copies it.
func (a *App) mouse(msg tea.MouseMsg) tea.Cmd {
	if a.help {
		return nil
	}
	if a.dlg != nil && !a.taken {
		return a.dialogMouse(msg)
	}
	m := msg.Mouse()
	_, click := msg.(tea.MouseClickMsg)
	_, wheel := msg.(tea.MouseWheelMsg)
	_, release := msg.(tea.MouseReleaseMsg)
	var cmd tea.Cmd
	if s := a.sel; s != nil && release {
		cmd = a.copy()
	} else if s != nil && !click && !wheel {
		s.move(m.X, m.Y)
	}
	t := a.tabs[a.cur]
	f := a.layout(t)
	start := func(r rect) { // a left press in r starts a selection; a second one copies the word
		if click && m.Button == tea.MouseLeft && r.has(m.X, m.Y) {
			last := a.click
			a.click = clickAt{time.Now(), m.X, m.Y}
			a.sel = &selection{r: r, ax: m.X, ay: m.Y, x: m.X, y: m.Y}
			if a.click.at.Sub(last.at) < doubleClick && last.x == m.X && last.y == m.Y {
				a.sel.word(a.draw(&tea.View{})[m.Y])
				cmd = a.copy()
			}
		}
	}
	side := f.sidebar.has(m.X, m.Y)
	if a.taken || side && !release || a.inbox && !click && !wheel {
		r := f.sidebar.inner()
		if !a.taken && !a.inbox && (click || wheel) {
			a.inbox = true
			a.relayout()
		}
		start(r)
		m.X, m.Y = m.X-r.x, m.Y-r.y
		return tea.Batch(cmd, a.toSidebar(typed(msg, m)))
	}
	if click && m.Y == 0 {
		for i, s := range a.tabSpans() {
			if m.X >= s[0] && m.X < s[1] {
				a.unfull()
				a.cur = i
				a.relayout()
			}
		}
		return cmd
	}
	if n := a.badgeAt(f, m.X, m.Y); click && m.Button == tea.MouseLeft && n != nil {
		t.focus, a.inbox = n, false
		a.relayout()
		return tea.Batch(cmd, a.connect(n))
	}
	if click || wheel {
		for n, r := range f.panes {
			if r.has(m.X, m.Y) && (n != t.focus || a.inbox) {
				t.focus, a.inbox = n, false
				a.relayout()
			}
		}
	}
	if a.inbox {
		return cmd
	}
	r := f.panes[t.focus].inner()
	if !r.has(m.X, m.Y) && !release {
		return cmd
	}
	if t.focus.p.s.Emulator().Modes().Mouse == term.MouseOff {
		start(r)
	}
	m.X, m.Y = min(max(m.X-r.x, 0), r.w-1), min(max(m.Y-r.y, 0), r.h-1)
	return tea.Batch(cmd, a.toFocus(typed(msg, m)))
}

// typed is m as the same kind of event as msg.
func typed(msg tea.MouseMsg, m tea.Mouse) tea.MouseMsg {
	switch msg.(type) {
	case tea.MouseClickMsg:
		return tea.MouseClickMsg(m)
	case tea.MouseReleaseMsg:
		return tea.MouseReleaseMsg(m)
	case tea.MouseWheelMsg:
		return tea.MouseWheelMsg(m)
	}
	return tea.MouseMotionMsg(m)
}

// copy ends the selection and copies its text, each row's trailing spaces
// trimmed: OSC 52 to the terminal, Config.Copy, and a note.
func (a *App) copy() tea.Cmd {
	rows := a.draw(&tea.View{})
	var lines []string
	for y, row := range rows {
		if x0, x1 := a.sel.span(y); x0 < x1 {
			lines = append(lines, strings.TrimRight(ansi.Strip(ansi.Cut(row, x0, x1)), " "))
		}
	}
	a.sel = nil
	text := strings.TrimRight(strings.Join(lines, "\n"), "\n")
	if text == "" {
		return nil
	}
	cp := a.cfg.Copy
	cmds := []tea.Cmd{tea.SetClipboard(text), a.say(fmt.Sprintf("copied %d chars", utf8.RuneCountInString(text)), noteFor)}
	if cp != nil {
		cmds = append(cmds, func() tea.Msg { cp(text); return nil })
	}
	return tea.Batch(cmds...)
}

// titleBar is the title bar's two ends: the project, and the tabs' titles
// when there are several.
func (a *App) titleBar() (left string, tabs []string) {
	for i, t := range a.tabs {
		if len(a.tabs) > 1 && i == a.cur {
			tabs = append(tabs, fmt.Sprintf(" [%d %s]", i+1, t.name))
		} else if len(a.tabs) > 1 {
			tabs = append(tabs, fmt.Sprintf("  %d %s ", i+1, t.name))
		}
	}
	return " rapt ─ " + a.tabs[a.cur].name + " ", tabs
}

// tabSpans are the columns [x0, x1) of each tab's title, as bar places them.
func (a *App) tabSpans() [][2]int {
	left, tabs := a.titleBar()
	lw, rw := ansi.StringWidth(left), ansi.StringWidth(strings.Join(tabs, "")+" ")
	x := lw + max(a.w-lw-rw, 1)
	var out [][2]int
	for _, s := range tabs {
		out = append(out, [2]int{x, x + ansi.StringWidth(s)})
		x += ansi.StringWidth(s)
	}
	return out
}
