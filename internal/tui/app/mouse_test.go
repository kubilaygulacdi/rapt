package app

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// fakeSide is a Sidebar that records the mouse events, keys and pastes it
// gets.
type fakeSide struct {
	mouse               []tea.MouseMsg
	keys                []string
	focused, take, wide bool
	motion              bool // its view asks for every motion, as the inbox's menu does
	text                string
}

func (s *fakeSide) Init() tea.Cmd { return nil }
func (s *fakeSide) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch m := msg.(type) {
	case tea.MouseMsg:
		s.mouse = append(s.mouse, m)
	case tea.KeyPressMsg:
		s.keys = append(s.keys, m.String())
	case tea.PasteMsg:
		s.keys = append(s.keys, "paste "+m.Content)
	}
	return s, nil
}
func (s *fakeSide) View() tea.View {
	v := tea.NewView(s.text)
	if s.motion {
		v.MouseMode = tea.MouseModeAllMotion
	}
	return v
}
func (s *fakeSide) SetSize(int, int)   {}
func (s *fakeSide) Focus(f bool)       { s.focused = f }
func (s *fakeSide) Wide() bool         { return s.wide || s.take }
func (s *fakeSide) Takeover() bool     { return s.take }
func (s *fakeSide) last() tea.MouseMsg { return s.mouse[len(s.mouse)-1] }

// shellApp opens a 100×30 workspace whose panes run script. Its sidebar
// slot is 0,1 32×28, text from 1,2; the pane's text starts at 33,2, 66×26.
func shellApp(t *testing.T, script string, side Sidebar, cp func(string)) *App {
	t.Helper()
	a, err := New(Config{Argv: []string{"sh", "-c", script}, Env: os.Environ(), Dir: t.TempDir(), Cols: 100, Rows: 30, Sidebar: side, Copy: cp})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a
}

// run runs cmd and the commands it batches, and returns their messages.
func run(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	switch msg := cmd().(type) {
	case nil:
		return nil
	case tea.BatchMsg:
		var out []tea.Msg
		for _, c := range msg {
			out = append(out, run(c)...)
		}
		return out
	default:
		return []tea.Msg{msg}
	}
}

var (
	lclick = func(x, y int) tea.MouseClickMsg { return tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft} }
	ldrag  = func(x, y int) tea.MouseMotionMsg { return tea.MouseMotionMsg{X: x, Y: y, Button: tea.MouseLeft} }
	lup    = func(x, y int) tea.MouseReleaseMsg { return tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft} }
)

// TestMouseSidebar: the sidebar gets its events relative to the area
// inside its border; a click or the wheel focuses it; while focused it
// keeps a drag that leaves it; while it takes over it gets every event.
func TestMouseSidebar(t *testing.T) {
	side := &fakeSide{}
	a := shellApp(t, "exec sleep 30", side, nil)
	steps := []struct {
		in    tea.MouseMsg
		want  tea.MouseMsg // nil: the sidebar gets nothing
		inbox bool         // the sidebar has the focus after
	}{
		{tea.MouseMotionMsg{X: 5, Y: 4}, tea.MouseMotionMsg{X: 4, Y: 2}, false}, // hovering, unfocused
		{lclick(5, 4), lclick(4, 2), true},
		{ldrag(50, 10), ldrag(49, 8), true}, // a drag out, over the pane
		{lup(50, 10), lup(49, 8), true},
		{tea.MouseWheelMsg{X: 0, Y: 1, Button: tea.MouseWheelDown}, tea.MouseWheelMsg{X: -1, Y: -1, Button: tea.MouseWheelDown}, true}, // its border
		{lclick(50, 10), nil, false}, // the pane takes the focus back
		{lup(50, 10), nil, false},
		{lup(5, 4), nil, false}, // a release over it, of a press on the pane
		{tea.MouseWheelMsg{X: 10, Y: 20, Button: tea.MouseWheelUp}, tea.MouseWheelMsg{X: 9, Y: 18, Button: tea.MouseWheelUp}, true},
		{lclick(50, 0), nil, true}, // the title bar
	}
	for i, s := range steps {
		n := len(side.mouse)
		a.Update(s.in)
		if s.want == nil && len(side.mouse) != n || s.want != nil && (len(side.mouse) != n+1 || side.last() != s.want) {
			t.Errorf("step %d: %v reached the sidebar as %v, want %v", i, s.in, side.mouse[n:], s.want)
		}
		if a.inbox != s.inbox || side.focused != s.inbox {
			t.Errorf("step %d: %v: the sidebar's focus is %v (told %v), want %v", i, s.in, a.inbox, side.focused, s.inbox)
		}
	}
	side.take = true
	a.relayout()
	for _, m := range []tea.MouseMsg{lclick(50, 29), tea.MouseMotionMsg{X: 99, Y: 0}, lup(1, 2)} { // the status bar, the title bar, the first cell
		a.Update(m)
	}
	want := []tea.MouseMsg{lclick(49, 27), tea.MouseMotionMsg{X: 98, Y: -2}, lup(0, 0)}
	if got := side.mouse[len(side.mouse)-3:]; !slices.Equal(got, want) {
		t.Errorf("while it takes over the sidebar got %v, want %v", got, want)
	}
}

// TestMouseTabs: a click on a tab's title goes to that tab, and nowhere
// else in the title bar.
func TestMouseTabs(t *testing.T) {
	a := shellApp(t, "exec sleep 30", nil, nil)
	press(a, ctrlP, char('c'))
	bar := []rune(strings.Split(ansi.Strip(a.View().Content), "\n")[0])
	spans := a.tabSpans()
	if len(spans) != 2 {
		t.Fatalf("spans %v", spans)
	}
	name := a.tabs[0].name
	for i, want := range []string{"  1 " + name + " ", " [2 " + name + "]"} {
		if s := spans[i]; s[1] > len(bar) || string(bar[s[0]:s[1]]) != want {
			t.Errorf("tab %d's span %v in %q, want it on %q", i+1, s, string(bar), want)
		}
	}
	if spans[1][1] != len(bar)-1 {
		t.Errorf("the last span ends at %d, want %d", spans[1][1], len(bar)-1)
	}
	for _, c := range []struct{ x, cur int }{{spans[0][0], 0}, {spans[1][0] - 1, 0}, {spans[1][1] - 1, 1}, {2, 1}, {spans[1][1], 1}} {
		a.Update(lclick(c.x, 0))
		if a.cur != c.cur {
			t.Errorf("a click at %d, 0 left tab %d, want %d", c.x, a.cur+1, c.cur+1)
		}
	}
}

// quickNotes makes notes last a millisecond, for run.
func quickNotes(t *testing.T) {
	old := noteFor
	noteFor = time.Millisecond
	t.Cleanup(func() { noteFor = old })
}

// TestSelectCopy: a drag over a shell pane selects cells, highlighted,
// clamped to the pane's text; the release copies it, trailing spaces
// trimmed, with OSC 52 and Config.Copy, and says so for noteFor.
func TestSelectCopy(t *testing.T) {
	quickNotes(t)
	var copied []string
	a := shellApp(t, `printf 'hello world  \nsecond line\n'; exec sleep 30`, nil, func(s string) { copied = append(copied, s) })
	shows(t, a.tabs[0].focus, "second line")
	tests := []struct {
		name       string
		from, to   [2]int
		want, note string
	}{
		{"two rows", [2]int{39, 2}, [2]int{35, 3}, "world\nsec", " copied 9 chars"},
		{"backwards", [2]int{35, 3}, [2]int{39, 2}, "world\nsec", " copied 9 chars"},
		{"out of the pane", [2]int{39, 2}, [2]int{5, 29}, "world\nsecond line", " copied 17 chars"},
		{"one cell, no drag", [2]int{39, 2}, [2]int{39, 2}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			copied, a.click = nil, clickAt{} // no double click
			a.Update(lclick(tt.from[0], tt.from[1]))
			a.Update(ldrag(tt.to[0], tt.to[1]))
			if lit(a) != (tt.want != "") {
				t.Errorf("highlighted: %v, want %v", lit(a), tt.want != "")
			}
			_, cmd := a.Update(lup(tt.to[0], tt.to[1]))
			msgs := run(cmd)
			last := strings.Split(ansi.Strip(a.View().Content), "\n")[29]
			if tt.want == "" {
				if len(copied) > 0 || a.sel != nil {
					t.Errorf("copied %q", copied)
				}
				return
			}
			if !slices.Equal(copied, []string{tt.want}) || !slices.Contains(msgs, tea.SetClipboard(tt.want)()) || !strings.HasPrefix(last, tt.note+" ") {
				t.Errorf("copied %q, messages %v, status %q", copied, msgs, last)
			}
			if lit(a) {
				t.Error("still highlighted after the release")
			}
			for _, m := range msgs {
				a.Update(m)
			}
			if last := strings.Split(ansi.Strip(a.View().Content), "\n")[29]; strings.Contains(last, "copied") {
				t.Errorf("the note stayed: %q", last)
			}
		})
	}
}

// TestSelectWord: a second click on the same cell, soon, copies the word
// there; a click elsewhere, or on a blank, does not.
func TestSelectWord(t *testing.T) {
	quickNotes(t)
	var copied []string
	a := shellApp(t, `printf 'hello world  \nsecond line\n'; exec sleep 30`, nil, func(s string) { copied = append(copied, s) })
	shows(t, a.tabs[0].focus, "second line")
	click := func(x, y int) {
		_, cmd := a.Update(lclick(x, y))
		run(cmd)
		run(a.mouse(lup(x, y)))
	}
	click(41, 2) // in "world"
	click(41, 2)
	click(36, 3)
	click(37, 3) // another cell
	click(44, 2) // a blank
	click(44, 2)
	click(33, 3)
	click(33, 3)
	if !slices.Equal(copied, []string{"world", "second"}) {
		t.Errorf("copied %q", copied)
	}
}

// lit reports whether a row between the bars, which are drawn reversed,
// shows a highlight.
func lit(a *App) bool {
	rows := strings.Split(a.View().Content, "\n")
	return slices.ContainsFunc(rows[1:len(rows)-1], func(r string) bool { return strings.Contains(r, "\x1b[7m") })
}

// TestSelectProgramMouse: where the pane's program reports the mouse, a
// drag goes to it and selects nothing.
func TestSelectProgramMouse(t *testing.T) {
	a := newApp(t, "\x1b[?1002h\x1b[?1006h")
	a.Update(lclick(40, 5))
	a.Update(ldrag(45, 6))
	if a.sel != nil {
		t.Fatal("a drag over a program that reports the mouse selects")
	}
	// The pane's text starts at 33, 2: cells 8,4 and 13,5, 1-based in SGR.
	received(t, a.tabs[0].focus, "1b 5b 3c 30 3b 38 3b 34 4d 1b 5b 3c 33 32 3b 31 33 3b 35 4d")
}

// TestSelectSidebar: a drag selects what rapt drew in the sidebar, and on
// a takeover screen, while the sidebar still gets the events.
func TestSelectSidebar(t *testing.T) {
	quickNotes(t)
	var copied []string
	side := &fakeSide{text: "NEEDS ME (2)\n▸ approve: T-7f3k from bora, about core-api"}
	a := shellApp(t, "exec sleep 30", side, func(s string) { copied = append(copied, s) })
	a.Update(lclick(1, 2))
	a.Update(ldrag(8, 2))
	run(a.mouse(lup(8, 2)))
	if !slices.Equal(side.mouse, []tea.MouseMsg{lclick(0, 0), ldrag(7, 0), lup(7, 0)}) {
		t.Errorf("the sidebar got %v", side.mouse)
	}
	side.take = true
	a.relayout()
	a.Update(lclick(3, 3))
	a.Update(ldrag(60, 3)) // past the narrow slot's width
	run(a.mouse(lup(60, 3)))
	if !slices.Equal(copied, []string{"NEEDS ME", "approve: T-7f3k from bora, about core-api"}) {
		t.Errorf("copied %q", copied)
	}
}

type notice string

func (n notice) Notice() string { return string(n) }

// TestNotice: a sidebar's Noticer shows in the status bar for noticeFor; a
// later one replaces it, and the earlier one's timer leaves it.
func TestNotice(t *testing.T) {
	old := noticeFor
	noticeFor = time.Millisecond
	t.Cleanup(func() { noticeFor = old })
	a := newApp(t, "")
	status := func() string { return strings.Split(ansi.Strip(a.View().Content), "\n")[29] }
	_, first := a.Update(notice("New request from Ada (core-api)"))
	if !strings.HasPrefix(status(), " New request from Ada (core-api) ") {
		t.Fatalf("status %q", status())
	}
	_, second := a.Update(notice("Bora answered (core-api)"))
	for _, m := range run(first) {
		a.Update(m)
	}
	if !strings.HasPrefix(status(), " Bora answered (core-api) ") {
		t.Fatalf("the first notice's timer cleared the second: %q", status())
	}
	for _, m := range run(second) {
		a.Update(m)
	}
	if strings.Contains(status(), "answered") {
		t.Errorf("the notice stayed: %q", status())
	}
}

// TestSidebarMotion: while the sidebar has the focus and its view asks for
// every motion of the pointer (the inbox's open menu, for its hover), the
// workspace asks the terminal for it, and a motion with no button over the
// sidebar reaches it; without the focus, or without the ask, it asks for
// clicks and drags only.
func TestSidebarMotion(t *testing.T) {
	side := &fakeSide{motion: true}
	a := shellApp(t, "sleep 30", side, nil)
	if m := a.View().MouseMode; m != tea.MouseModeCellMotion {
		t.Fatalf("the pane focused: mouse mode %v", m)
	}
	a.Update(lclick(5, 4)) // the sidebar takes the focus
	if m := a.View().MouseMode; m != tea.MouseModeAllMotion {
		t.Fatalf("the sidebar focused, asking: mouse mode %v", m)
	}
	a.Update(tea.MouseMotionMsg{X: 6, Y: 5})
	if l, ok := side.last().(tea.MouseMotionMsg); !ok || l.X != 5 || l.Y != 3 || l.Button != tea.MouseNone {
		t.Errorf("the hover reached the sidebar as %#v", side.last())
	}
	side.motion = false
	if m := a.View().MouseMode; m != tea.MouseModeCellMotion {
		t.Errorf("the sidebar focused, not asking: mouse mode %v", m)
	}
}
