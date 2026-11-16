// Package pane is a Bubble Tea v2 component that shows a term.Session in a
// box and, while focused, passes keys, mouse and paste through to it.
//
// The parent owns layout and the prefix keys: it calls SetSize when the box
// changes, routes messages to Update, translates mouse coordinates so they
// are relative to the box, and places View's content and cursor.
package pane

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/term"
)

// wheelLines is how far one wheel notch scrolls.
const wheelLines = 3

// Model is one pane.
type Model struct {
	s       *term.Session
	w, h    int
	focused bool
	scroll  int // lines scrolled back into history; 0 is the live screen
}

// ExitMsg reports that the pane's child exited; Err is how (nil: status 0).
type ExitMsg struct {
	Session *term.Session
	Err     error
}

// DroppedMsg reports that input to the pane's child was dropped because the
// child has stopped reading it (term.ErrInputFull).
type DroppedMsg struct{ Session *term.Session }

type outputMsg struct{ s *term.Session }

// New returns a focused pane showing s at the session's current size.
func New(s *term.Session) *Model {
	w, h := s.Emulator().Size()
	return &Model{s: s, w: w, h: h, focused: true}
}

// Init starts listening for the session's output and exit.
func (m *Model) Init() tea.Cmd { return m.wait() }

func (m *Model) wait() tea.Cmd {
	s := m.s
	return func() tea.Msg {
		select {
		case <-s.Updates():
			return outputMsg{s}
		case <-s.Done():
			return ExitMsg{s, s.Exit()}
		}
	}
}

// Focus routes input to the child; Blur stops it.
func (m *Model) Focus() { m.focused = true }
func (m *Model) Blur()  { m.focused = false }

// SetSize resizes the pane, its emulator and the child's PTY.
func (m *Model) SetSize(w, h int) {
	m.w, m.h = w, h
	m.s.Resize(w, h)
	m.scrollBy(0)
}

func (m *Model) scrollBy(n int) {
	m.scroll = min(max(m.scroll+n, 0), m.s.Emulator().ScrollbackLen())
}

// send queues input without blocking the UI; dropped input becomes a
// DroppedMsg.
func (m *Model) send(p []byte) tea.Cmd {
	if len(p) == 0 || !errors.Is(m.s.TryWrite(p), term.ErrInputFull) {
		return nil
	}
	s := m.s
	return func() tea.Msg { return DroppedMsg{s} }
}

// Update handles the session's messages and, while focused, input.
func (m *Model) Update(msg tea.Msg) tea.Cmd {
	if o, ok := msg.(outputMsg); ok {
		if o.s == m.s {
			return m.wait()
		}
		return nil
	}
	if !m.focused {
		return nil
	}
	modes := m.s.Emulator().Modes()
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch msg.String() {
		case "shift+pgup":
			m.scrollBy(m.h / 2)
		case "shift+pgdown":
			m.scrollBy(-m.h / 2)
		default:
			m.scroll = 0
			return m.send(term.EncodeKey(tea.Key(msg), modes))
		}
	case tea.PasteMsg:
		m.scroll = 0
		return m.send(term.EncodePaste(msg.Content, modes))
	case tea.MouseWheelMsg:
		up := msg.Button == tea.MouseWheelUp
		switch {
		case modes.Mouse != term.MouseOff && m.scroll == 0:
			return m.send(term.EncodeMouse(msg, modes))
		case !up && msg.Button != tea.MouseWheelDown:
		case modes.AltScreen: // xterm's alternate scroll: arrows, for less and man
			key := tea.Key{Code: tea.KeyDown}
			if up {
				key.Code = tea.KeyUp
			}
			return m.send(bytes.Repeat(term.EncodeKey(key, modes), wheelLines))
		case up:
			m.scrollBy(wheelLines)
		default:
			m.scrollBy(-wheelLines)
		}
	case tea.MouseMsg:
		return m.send(term.EncodeMouse(msg, modes))
	}
	return nil
}

// View renders the pane: the screen, or the scrollback when scrolled, with
// the cursor relative to the box. MouseMode is what the outer terminal must
// report: always clicks and the wheel (for scrollback), all motion if the
// child asked for it.
func (m *Model) View() tea.View {
	emu := m.s.Emulator()
	if err := emu.Err(); err != nil {
		return tea.NewView(fmt.Sprintf("This pane's view crashed: %v\nThe command is still running; restart the view to see it again.", err))
	}
	var b strings.Builder
	for row := range m.h {
		if row > 0 {
			b.WriteByte('\n')
		}
		writeLine(&b, emu.Line(row-m.scroll), m.w)
	}
	v := tea.NewView(b.String())
	v.MouseMode = tea.MouseModeCellMotion
	modes := emu.Modes()
	if modes.Mouse == term.MouseAny {
		v.MouseMode = tea.MouseModeAllMotion
	}
	if c := emu.Cursor(); m.focused && m.scroll == 0 && c.Visible {
		v.Cursor = tea.NewCursor(c.X, c.Y)
	}
	return v
}

// writeLine writes cells as exactly w columns of styled text.
func writeLine(b *strings.Builder, cells []term.Cell, w int) {
	var cur term.Cell
	x := 0
	for _, c := range cells {
		if c.Width == 0 {
			continue // the right half of a wide cell
		}
		if x+c.Width > w {
			break
		}
		if c.Fg != cur.Fg || c.Bg != cur.Bg || c.Attrs != cur.Attrs {
			b.WriteString(ansi.ResetStyle)
			b.WriteString(sgr(c))
			cur = c
		}
		if c.Content == "" {
			c.Content = " "
		}
		b.WriteString(c.Content)
		x += c.Width
	}
	if cur.Fg != nil || cur.Bg != nil || cur.Attrs != 0 {
		b.WriteString(ansi.ResetStyle)
	}
	b.WriteString(strings.Repeat(" ", w-x))
}

// sgrCodes are the SGR codes of term's attributes, in their bit order.
var sgrCodes = [...]string{"1", "2", "3", "4", "5", "7", "8", "9"}

func sgr(c term.Cell) string {
	var s ansi.Style
	for i, code := range sgrCodes {
		if c.Attrs&(1<<i) != 0 {
			s = append(s, code)
		}
	}
	if c.Fg != nil {
		s = s.ForegroundColor(c.Fg)
	}
	if c.Bg != nil {
		s = s.BackgroundColor(c.Bg)
	}
	if len(s) == 0 {
		return ""
	}
	return s.String()
}
