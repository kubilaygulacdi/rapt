package app

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// launchAll runs cmd and passes each launchMsg it makes, its batches'
// too, to a; it runs nothing a new pane returns.
func launchAll(a *App, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch m := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range m {
			launchAll(a, c)
		}
	case launchMsg:
		a.Update(m)
	}
}

// screen is the workspace drawn, without styles.
func screen(a *App) string { return ansi.Strip(a.View().Content) }

// TestConnected: a pane's title says whether its claude is connected: one
// with rapt's rules whose session waited for rapt since that process
// started stays connected, also between turns and, busy, past lostAfter,
// until it stops or another claude process takes the pane (it starts
// unconnected, whatever an earlier watcher says). One without the rules is
// disconnected at once; one with them that never waited is starting, then
// after connectGrace disconnected, unless rapt opened it.
func TestConnected(t *testing.T) {
	a := newApp(t, "")
	n := a.tabs[0].focus
	s := n.p.s
	title := func() string { return strings.Split(screen(a), "\n")[1] }
	step := func(j job) { a.Update(rulesMsg{s: j}) }

	step(job{})
	if strings.Contains(title(), "Claude") || a.Connected() != nil {
		t.Fatalf("no claude: %q", title())
	}
	step(job{ruled: true, pid: 7, dir: "/w/core-api"})
	if !strings.Contains(title(), "Claude · ◌ Starting") || !slices.Equal(a.Connected(), []Conn{{Pane: n.p.id, Where: "tab 1 · pane 1 of 1 · " + a.tabs[0].name, Dir: "/w/core-api", Starting: true}}) {
		t.Errorf("starting: %q %+v", title(), a.Connected())
	}
	step(job{ruled: true, ready: true, pid: 7, dir: "/w/core-api"})
	if !strings.Contains(title(), "Claude · ● Connected") || !slices.Equal(a.Connected(), []Conn{{Pane: n.p.id, Where: "tab 1 · pane 1 of 1 · " + a.tabs[0].name, Dir: "/w/core-api"}}) {
		t.Errorf("connected: %q %v", title(), a.Connected())
	}
	step(job{ruled: true, pid: 7}) // between turns
	if !strings.Contains(title(), "● Connected") || len(a.Connected()) != 1 {
		t.Errorf("between turns: %q", title())
	}
	n.p.lost = time.Now().Add(-lostAfter) // a long turn rapt woke it for
	step(job{ruled: true, pid: 7})
	if c := a.Connected(); !strings.Contains(title(), "Claude · ◐ Busy") || len(c) != 1 || c[0].Starting {
		t.Errorf("busy: %q %+v", title(), c)
	}
	step(job{ruled: true, ready: true, pid: 7}) // back
	if !strings.Contains(title(), "● Connected") {
		t.Errorf("waiting again: %q", title())
	}
	// Another claude: its own session must wait for rapt (Config.Ready
	// checks a watcher recorded since that process started).
	step(job{ruled: true, pid: 8})
	if c := a.Connected(); strings.Contains(title(), "Connected") || len(c) != 1 || !c[0].Starting {
		t.Errorf("another claude inherited the connection: %q", title())
	}
	n.p.since = time.Now().Add(-connectGrace)
	step(job{ruled: true, pid: 8})
	if !strings.Contains(title(), "○ Disconnected") || a.Connected() != nil {
		t.Errorf("never waited: %q", title())
	}
	n.p.launched = true // opened by rapt: its folder trust prompt may hold it
	step(job{ruled: true, pid: 8})
	if c := a.Connected(); !strings.Contains(title(), "◌ Starting") || len(c) != 1 || !c[0].Starting {
		t.Errorf("opened by rapt, not yet connected: %q", title())
	}
	step(job{bare: true, pid: 9})
	if !strings.Contains(title(), "○ Disconnected") || n.p.dir != "" {
		t.Errorf("without rapt's rules: %q", title())
	}
	step(job{})
	if strings.Contains(title(), "Claude") {
		t.Errorf("stopped: %q", title())
	}
}

// TestConnectPopup: a click on a disconnected pane's title, or ctrl+p a,
// opens the connection popup, short enough for 80×24 with a long path:
// Reconnect opens claude with its conversation picker, Open new session a
// fresh one, each in a new tab in the folder the claude runs in, the pane
// staying. Where Claude can't run connected there, it offers the
// registered projects.
func TestConnectPopup(t *testing.T) {
	long := filepath.Join(t.TempDir(), "an-unusually-long-folder-name", "and", "deeper", "still", "core-api")
	if err := os.MkdirAll(long, 0o700); err != nil {
		t.Fatal(err)
	}
	type launched struct {
		dir    string
		resume bool
	}
	var got []launched
	refuse := map[string]bool{}
	a, err := New(Config{
		Argv: []string{"sleep", "30"}, Env: os.Environ(), Dir: t.TempDir(), Cols: 80, Rows: 24,
		Launch: func(dir string, resume bool) ([]string, error) {
			got = append(got, launched{dir, resume})
			if refuse[dir] {
				return nil, errors.New("claude there could be replaced")
			}
			return []string{"sleep", "30"}, nil
		},
		Projects: func() []Place { return []Place{{"core-api", t.TempDir()}} },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	s := a.tabs[0].focus.p.s
	a.Update(rulesMsg{s: {bare: true, dir: long}})

	// the click, on the title in the top border
	f := a.layout(a.tabs[0])
	r := f.panes[a.tabs[0].focus]
	a.Update(tea.MouseClickMsg{X: r.x + 4, Y: r.y, Button: tea.MouseLeft})
	if a.dlg == nil {
		t.Fatal("no popup after a click on the title")
	}
	view := screen(a)
	for _, want := range []string{"Claude · ○ Disconnected", "Reconnect · choose a conversation", "Open new session · " + long[:10], "…", long[len(long)-10:], "this one stays"} {
		if !strings.Contains(view, want) {
			t.Errorf("the popup lacks %q:\n%s", want, view)
		}
	}
	for _, l := range strings.Split(view, "\n") {
		if ansi.StringWidth(l) > 80 {
			t.Errorf("a line wider than 80: %q", l)
		}
	}
	// keys: down, enter = Open new session
	press(a, tea.KeyPressMsg{Code: tea.KeyDown})
	_, cmd := a.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if a.dlg != nil {
		t.Fatal("still open after enter")
	}
	launchAll(a, cmd)
	if len(got) != 1 || got[0] != (launched{long, false}) || len(a.tabs) != 2 || a.cur != 1 {
		t.Fatalf("Open new session: %v, %d tabs, tab %d", got, len(a.tabs), a.cur)
	}

	// ctrl+p a on that first pane, then 1: Reconnect
	a.cur = 0
	a.relayout()
	press(a, ctrlP)
	a.Update(char('a'))
	if a.dlg == nil {
		t.Fatal("no popup after ctrl+p a")
	}
	_, cmd = a.Update(char('1'))
	launchAll(a, cmd)
	if len(got) != 2 || got[1] != (launched{long, true}) || len(a.tabs) != 3 {
		t.Fatalf("Reconnect: %v, %d tabs", got, len(a.tabs))
	}

	// refused there: the projects instead
	refuse[long] = true
	a.cur = 0
	a.relayout()
	press(a, ctrlP)
	a.Update(char('a'))
	_, cmd = a.Update(char('2'))
	launchAll(a, cmd)
	if a.dlg == nil || !strings.Contains(screen(a), "Open Claude in a project") || len(a.tabs) != 3 {
		t.Fatalf("no projects offered:\n%s", screen(a))
	}
	_, cmd = a.Update(char('1'))
	launchAll(a, cmd)
	if len(a.tabs) != 4 || got[len(got)-1].resume {
		t.Errorf("a project's new session: %v, %d tabs", got, len(a.tabs))
	}

	// a pane without claude: a note, no popup
	a.Update(rulesMsg{})
	a.cur = 0
	a.relayout()
	press(a, ctrlP)
	a.Update(char('a'))
	if a.dlg != nil || !strings.Contains(screen(a), "no Claude runs in this pane") {
		t.Errorf("no claude: popup %v", a.dlg != nil)
	}
}

// TestPick: a Pick from Config.Picks shows as a popup that takes the keys
// and clicks, one at a time; the same Key twice shows once; Esc cancels;
// one past its Until cancels by itself; choosing an item naming a pane
// focuses that pane; an inbox screen keeps it waiting. An Opener for "-"
// opens nothing.
func TestPick(t *testing.T) {
	noFence(t)
	picks := make(chan Pick, 4)
	var opened []string
	a, err := New(Config{
		Argv: []string{"sleep", "30"}, Env: os.Environ(), Dir: t.TempDir(), Cols: 100, Rows: 30, Picks: picks,
		Launch: func(dir string, bool2 bool) ([]string, error) {
			opened = append(opened, dir)
			return []string{"sleep", "30"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	first := a.tabs[0].focus
	if _, err := a.newTab(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	var chose []int
	done := func(i int) { chose = append(chose, i) }
	a.Update(pickMsg{Key: "k1", Title: "Give to agent · choose a Claude", Text: "Which one?", Done: done,
		Items: []Choice{{Label: "Claude in core-api · tab 1", Pane: first.p.id}, {Label: "Cancel"}}})
	a.Update(pickMsg{Key: "k1", Title: "again", Done: done})
	a.Update(pickMsg{Key: "k2", Title: "second", Done: done, Items: []Choice{{Label: "x"}}})
	if !strings.Contains(screen(a), "Which one?") || len(a.dlgs) != 1 {
		t.Fatalf("the popup: %d waiting\n%s", len(a.dlgs), screen(a))
	}
	// a click on the first item
	r, lines, first0 := a.dialogBox(a.between())
	_ = lines
	a.Update(tea.MouseClickMsg{X: r.x + 4, Y: r.y + 2 + first0, Button: tea.MouseLeft})
	if !slices.Equal(chose, []int{0}) || a.cur != 0 || a.tabs[0].focus != first || a.inbox {
		t.Fatalf("after the click: chose %v, tab %d", chose, a.cur)
	}
	if a.dlg == nil || a.dlg.title != "second" {
		t.Fatal("the next popup did not show")
	}
	press(a, tea.KeyPressMsg{Code: tea.KeyEscape})
	if !slices.Equal(chose, []int{0, -1}) || a.dlg != nil {
		t.Fatalf("after esc: %v", chose)
	}
	// expired
	a.Update(pickMsg{Key: "k3", Title: "late", Until: time.Now().Add(-time.Second), Done: done}) // its Done runs at once; the Cmd waits for the next Pick
	if !slices.Equal(chose, []int{0, -1, -1}) || a.dlg != nil {
		t.Errorf("expired: %v", chose)
	}
	d := &dialog{title: "t", until: time.Now().Add(time.Hour), done: func(i int) tea.Cmd { chose = append(chose, i+10); return nil }}
	a.show(d)
	a.Update(expireMsg{d})
	if a.dlg != nil || chose[len(chose)-1] != 9 {
		t.Errorf("its Until: %v", chose)
	}
	// "-": nothing opens
	if _, cmd := a.Update(openIn("-")); cmd != nil || len(opened) != 0 {
		t.Errorf("an Opener for -: opened %v", opened)
	}
	if _, cmd := a.Update(openIn("/w")); cmd == nil {
		t.Error("an Opener for a folder: nothing")
	} else if cmd(); !slices.Equal(opened, []string{"/w"}) {
		t.Errorf("opened %v", opened)
	}
}

type openIn string

func (o openIn) ClaudeIn() string { return string(o) }

// TestDialogScroll: a popup with more lines than fit scrolls to keep the
// selected item in view, and a click maps to the item it shows. Help over
// a popup closes first with a key; a paste reaches nothing behind a popup;
// control characters in labels show as ?.
func TestDialogScroll(t *testing.T) {
	noFence(t)
	a, err := New(Config{Argv: []string{"sleep", "30"}, Env: os.Environ(), Dir: t.TempDir(), Cols: 80, Rows: 12})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	var chose []int
	var items []Choice
	for i := range 9 {
		items = append(items, Choice{Label: "choice " + string(rune('A'+i))})
	}
	items[0].Label = "evil \x1b[31mred\x07 \u202eetat"
	a.Update(pickMsg{Title: "pick", Text: "a line of text", Items: items, Done: func(i int) { chose = append(chose, i) }})
	for range 7 {
		press(a, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	view := screen(a)
	if !strings.Contains(view, "› 8 choice H") {
		t.Fatalf("the selected item is out of view:\n%s", view)
	}
	r, lines, first := a.dialogBox(a.between())
	if r.h > 10 || first >= 0 && first+7 >= len(lines) {
		t.Fatalf("box %+v, %d lines, first %d", r, len(lines), first)
	}
	// help over it: a key closes the help, the popup stays
	a.help = true
	press(a, char('x'))
	if a.help || a.dlg == nil || len(chose) != 0 {
		t.Fatalf("help over the popup: help %v, popup %v, chose %v", a.help, a.dlg != nil, chose)
	}
	// a paste goes nowhere
	if _, cmd := a.Update(tea.PasteMsg{Content: "rm -rf ~\r"}); cmd != nil {
		t.Error("a paste behind the popup went somewhere")
	}
	// the click on the line that shows choice C
	for row, l := range lines {
		if strings.Contains(ansi.Strip(l), "choice C") {
			a.Update(tea.MouseClickMsg{X: r.x + 4, Y: r.y + 2 + row, Button: tea.MouseLeft})
		}
	}
	if !slices.Equal(chose, []int{2}) {
		t.Fatalf("the click chose %v, want [2]", chose)
	}
	// control characters
	a.Update(pickMsg{Title: "t\x1b]0;x\x07", Text: "e\x1b[2J", Items: items[:1], Done: func(int) {}})
	view = screen(a)
	if raw := a.View().Content; strings.Contains(raw, "\x1b[31mred") || strings.Contains(raw, "\x07") || strings.Contains(raw, "\x1b[2J") ||
		!strings.Contains(view, "evil ?[31mred? ?etat") || !strings.Contains(view, "e?[2J") {
		t.Errorf("control characters shown:\n%q", view)
	}
}

// TestConnWhere: two connected Claudes in one tab are told apart by their
// place among its panes.
func TestConnWhere(t *testing.T) {
	a := newApp(t, "")
	press(a, ctrlP, char('|'))
	s1, s2 := a.panes()[0].p.s, a.panes()[1].p.s
	a.Update(rulesMsg{s1: {ruled: true, ready: true, pid: 1}, s2: {ruled: true, ready: true, pid: 2}})
	c := a.Connected()
	if len(c) != 2 || !strings.HasPrefix(c[0].Where, "tab 1 · pane 1 of 2 · ") || !strings.HasPrefix(c[1].Where, "tab 1 · pane 2 of 2 · ") {
		t.Errorf("Connected %+v", c)
	}
}

// noFence lets a Pick's popup take input at once.
func noFence(t *testing.T) {
	old := pickFence
	pickFence = 0
	t.Cleanup(func() { pickFence = old })
}

// TestPickFence: a Pick's popup drops keys and clicks for pickFence once
// it shows, as one may come while the person types in a pane; the
// connection popup the person opened takes them at once.
func TestPickFence(t *testing.T) {
	a := newApp(t, "")
	var chose []int
	a.Update(pickMsg{Title: "late", Items: []Choice{{Label: "one"}}, Done: func(i int) { chose = append(chose, i) }})
	press(a, tea.KeyPressMsg{Code: tea.KeyEnter}, char('1'), tea.KeyPressMsg{Code: tea.KeyEscape})
	r, _, first := a.dialogBox(a.between())
	a.Update(tea.MouseClickMsg{X: r.x + 4, Y: r.y + 2 + first, Button: tea.MouseLeft})
	if a.dlg == nil || len(chose) != 0 {
		t.Fatalf("input within the fence chose %v", chose)
	}
	a.dlg.fence = time.Now()
	press(a, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !slices.Equal(chose, []int{0}) {
		t.Errorf("after the fence: %v", chose)
	}
	a.Update(rulesMsg{a.tabs[0].focus.p.s: {bare: true}})
	press(a, ctrlP, char('a'))
	if a.dlg == nil || !a.dlg.fence.IsZero() {
		t.Error("the connection popup is fenced")
	}
}

// takeover is a sidebar whose Takeover the test sets, as an inbox screen.
type takeover struct {
	placeholder
	on bool
}

func (s *takeover) Update(tea.Msg) (tea.Model, tea.Cmd) { return s, nil }
func (s *takeover) Takeover() bool                      { return s.on }

// TestPickRefence: a Pick's popup hidden past its fence by an inbox screen
// or the help drops input again once it shows: the Enter or click meant
// for the screen that closed chooses nothing.
func TestPickRefence(t *testing.T) {
	sb := &takeover{on: true}
	a := newAppWith(t, "", sb, 100)
	a.relayout()
	var chose []int
	a.Update(pickMsg{Title: "late", Items: []Choice{{Label: "one"}}, Done: func(i int) { chose = append(chose, i) }})
	a.dlg.fence = time.Now().Add(-time.Second) // past while hidden
	sb.on = false
	a.relayout()
	press(a, tea.KeyPressMsg{Code: tea.KeyEnter})
	r, _, first := a.dialogBox(a.between())
	a.Update(tea.MouseClickMsg{X: r.x + 4, Y: r.y + 2 + first, Button: tea.MouseLeft})
	if len(chose) != 0 || a.dlg == nil {
		t.Fatalf("after the inbox screen closed: chose %v", chose)
	}
	// the help over it
	a.dlg.fence = time.Now().Add(-time.Second)
	a.help = true
	press(a, char('x'), tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(chose) != 0 || a.dlg == nil || a.help {
		t.Fatalf("after the help closed: chose %v", chose)
	}
	a.dlg.fence = time.Now()
	press(a, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !slices.Equal(chose, []int{0}) {
		t.Errorf("once the fence passed: %v", chose)
	}
}
