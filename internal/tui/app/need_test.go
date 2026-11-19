package app

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// needSide is a sidebar that counts n rows that need me.
type needSide struct {
	fakeSide
	n int
}

func (s *needSide) Needs() int { return s.n }

type alert string

func (a alert) Alert() string { return string(a) }

// TestNeedYou: while rows of the sidebar need me, the status bar ends in
// a yellow "● N need you", after a notice too, and the window's title is
// "rapt (N!)"; else it is "rapt" and the bar has none.
func TestNeedYou(t *testing.T) {
	side := &needSide{}
	a := newAppWith(t, "", side, 100)
	for _, c := range []struct {
		n             int
		notice, title string
		badge         string
	}{
		{0, "", "rapt", ""},
		{2, "", "rapt (2!)", " ● 2 need you "},
		{1, "Bora answered: Refund webhook", "rapt (1!)", " ● 1 need you "},
	} {
		side.n = c.n
		if c.notice != "" {
			a.Update(notice(c.notice))
		}
		v := a.View()
		bar := strings.Split(v.Content, "\n")[29]
		if v.WindowTitle != c.title {
			t.Errorf("%d: title %q, want %q", c.n, v.WindowTitle, c.title)
		}
		if plain := ansi.Strip(bar); ansi.StringWidth(plain) != 100 || !strings.HasPrefix(plain, " "+c.notice) {
			t.Errorf("%d: status bar %q", c.n, plain)
		}
		switch {
		case c.badge == "" && strings.Contains(bar, "need you"):
			t.Errorf("%d: a badge: %q", c.n, ansi.Strip(bar))
		case c.badge != "" && !strings.HasSuffix(bar, needStyle.Render(c.badge)):
			t.Errorf("%d: status bar %q lacks the yellow %q at its end", c.n, bar, c.badge)
		}
	}
}

// TestAlerter: an Alerter's text is written to the terminal through
// Config.Notify; with none (--notify=off), nothing is.
func TestAlerter(t *testing.T) {
	a := newApp(t, "")
	if _, cmd := a.Update(alert("core-api: needs your OK")); cmd != nil {
		t.Errorf("without Notify, a command: %v", run(cmd))
	}
	a.cfg.Notify = func(s string) string { return "\a<" + s + ">" }
	_, cmd := a.Update(alert("core-api: needs your OK"))
	if got := run(cmd); len(got) != 1 || got[0] != (tea.RawMsg{Msg: "\a<core-api: needs your OK>"}) {
		t.Errorf("wrote %v", got)
	}
}
