package app

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// fullSide is a sidebar that asks for the whole area, as the inbox's
// reading screen does in full screen, until it loses the focus.
type fullSide struct {
	fakeSide
	full bool
}

func (s *fullSide) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if k, ok := msg.(tea.KeyPressMsg); ok {
		s.full = k.String() == "z"
	}
	_, cmd := s.fakeSide.Update(msg)
	return s, cmd
}
func (s *fullSide) Full() bool { return s.full }
func (s *fullSide) Focus(on bool) {
	s.full = s.full && on
	s.fakeSide.Focus(on)
}

// TestFull: a sidebar that asks for it (Full) gets the whole area while it
// has the focus, and a gate screen it opens there too; the pane keeps its
// size and is back once it stops asking, or once something needs a pane in
// view: a split or a new tab then gets a size of its own.
func TestFull(t *testing.T) {
	side := &fullSide{fakeSide: fakeSide{text: "PANEL", wide: true}}
	a := newAppWith(t, "", side, 120)
	p := a.tabs[0].focus
	a.Update(lclick(10, 5)) // the sidebar's
	full := func(want bool) {
		t.Helper()
		f := a.layout(a.tabs[a.cur])
		if (f.sidebar == rect{0, 1, 120, 28}) != want || (len(f.panes) == 0) != want || side.full != want {
			t.Fatalf("full %v, want %v: sidebar %v, panes %v", side.full, want, f.sidebar, f.panes)
		}
		if v := ansi.Strip(a.View().Content); !strings.Contains(v, "│PANEL") {
			t.Fatalf("the sidebar is not in view:\n%s", v)
		}
	}
	full(false)
	w := p.p.m.View().Content
	press(a, char('z'))
	full(true)
	side.take = true // a gate screen
	a.relayout()
	full(true)
	side.take = false
	a.relayout()
	if p.p.m.View().Content != w {
		t.Fatal("the pane out of view changed size")
	}
	press(a, tea.KeyPressMsg{Code: tea.KeyEscape})
	full(false)
	if !a.inbox || !slices.Equal(side.keys, []string{"z", "esc"}) {
		t.Fatalf("the sidebar focused %v, its keys %q", a.inbox, side.keys)
	}

	for _, k := range []rune{'|', 'c', '?'} {
		press(a, char('z'))
		full(true)
		press(a, ctrlP, char(k))
		full(false)
		a.help = false
	}
	if len(a.tabs) != 2 || len(a.tabs[0].root.leaves()) != 2 {
		t.Fatalf("%d tabs, %d panes in the first", len(a.tabs), len(a.tabs[0].root.leaves()))
	}
	a.inbox = true
	a.relayout()
	press(a, char('z'))
	full(true)
	if _, err := a.newTab(t.TempDir()); err != nil { // as the inbox's Give to agent opens Claude
		t.Fatal(err)
	}
	full(false)
	a.inbox = true
	a.relayout()
	press(a, char('z'))
	full(true)
	if _, err := a.newTabArgv(t.TempDir(), []string{"/nonexistent/claude"}); err == nil {
		t.Fatal("a program that is not there started")
	}
	full(false)
	if a.wantsFull() != a.full || !side.focused {
		t.Fatal("a pane that did not start left the sidebar without its focus")
	}
	press(a, char('z'), ctrlP, ctrlP)
	full(false)
	if !side.focused {
		t.Fatal("ctrl+p ctrl+p left the sidebar without its focus")
	}
	press(a, char('z'))
	a.focusPane(p.p.id)
	full(false)
}
