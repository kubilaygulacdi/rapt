package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/term"
	"github.com/kubilaygulacdi/rapt/internal/testhome"
	"github.com/kubilaygulacdi/rapt/internal/tui/pane"
)

// With RAPT_TEST_HEXECHO set, the test binary is the child: it prints the
// variable's value (mode switches, then "ready"), then every byte it reads
// as hex.
func TestMain(m *testing.M) {
	if setup, ok := os.LookupEnv("RAPT_TEST_HEXECHO"); ok {
		fmt.Print(setup)
		buf := make([]byte, 1024)
		for {
			n, err := os.Stdin.Read(buf)
			for _, b := range buf[:n] {
				fmt.Printf("%02x ", b)
			}
			if err != nil {
				return
			}
		}
	}
	os.Exit(testhome.Run(m)) // never the real home
}

// newApp opens a 100×30 workspace whose panes run the hex-echo child.
func newApp(t *testing.T, setup string) *App {
	t.Helper()
	return newAppWith(t, setup, nil, 100)
}

// newAppWith is newApp with side in the sidebar slot, cols wide.
func newAppWith(t *testing.T, setup string, side Sidebar, cols int) *App {
	t.Helper()
	a, err := New(Config{
		Argv: []string{"sh", "-c", `stty raw -echo && exec "$0"`, os.Args[0]},
		Env:  append(os.Environ(), "RAPT_TEST_HEXECHO="+setup+"ready\r\n"),
		Dir:  t.TempDir(), Cols: cols, Rows: 30, Sidebar: side,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	received(t, a.tabs[0].focus, "")
	return a
}

// received waits until the pane's child has read exactly want (hex bytes).
func received(t *testing.T, n *node, want string) {
	t.Helper()
	got := ""
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		all := strings.ReplaceAll(ansi.Strip(n.p.m.View().Content), "\n", "")
		if i := strings.Index(all, "ready"); i >= 0 {
			if got = strings.Join(strings.Fields(all[i+len("ready"):]), " "); got == want {
				return
			}
		}
	}
	t.Fatalf("pane read %q, want %q", got, want)
}

func press(a *App, keys ...tea.KeyPressMsg) {
	for _, k := range keys {
		a.Update(k)
	}
}

var (
	ctrlP = tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl}
	left  = tea.KeyPressMsg{Code: tea.KeyLeft}
	dot   = tea.KeyPressMsg{Code: '.', Text: "."}
)

func char(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }

func TestKeyRouting(t *testing.T) {
	a := newApp(t, "")
	l := a.tabs[0].focus
	press(a, ctrlP, char('|'))
	r := a.tabs[0].focus
	if r == l || len(a.tabs[0].root.leaves()) != 2 {
		t.Fatal("ctrl+p | did not split")
	}
	received(t, r, "")
	press(a, char('a'))                          // to the focus only
	press(a, ctrlP, left, char('b'))             // focus moves: the arrow is the shell's
	press(a, ctrlP, ctrlP)                       // ctrl+p for the child
	press(a, ctrlP, char('z'), ctrlP, char('z')) // zoom and back
	press(a, ctrlP, char('x'), char('n'))        // close, answered no
	press(a, ctrlP, char('?'), char('q'), dot)   // help, closed by any key
	press(a, ctrlP, tea.KeyPressMsg{Code: tea.KeyRight}, dot)
	received(t, l, "62 10 2e")
	received(t, r, "61 2e")
	if len(a.tabs[0].root.leaves()) != 2 || a.tabs[0].zoom || a.help {
		t.Error("a prefix command left the workspace changed")
	}
}

// TestCloseLastPane: closing the last pane quits, and nothing that comes
// before the quit lands (a frame, a key, a click, a resize) panics.
func TestCloseLastPane(t *testing.T) {
	a := newApp(t, "")
	press(a, ctrlP, char('x'))
	_, cmd := a.Update(char('y'))
	if len(a.tabs) != 0 || cmd == nil {
		t.Fatalf("after closing the last pane: %d tabs, command %v", len(a.tabs), cmd)
	}
	a.View()
	press(a, char('a'), ctrlP, char('|'))
	a.Update(tea.MouseClickMsg{X: 10, Y: 5, Button: tea.MouseLeft})
	a.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	a.View()
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Error("closing the last pane does not quit")
	}
}

func TestMouseRelative(t *testing.T) {
	a := newApp(t, "\x1b[?1000h\x1b[?1006h")
	l := a.tabs[0].focus
	press(a, ctrlP, char('|'))
	r := a.tabs[0].focus
	received(t, r, "")
	press(a, ctrlP, left)
	// The right pane's box starts at x 66, y 1 (layout test "side by side"),
	// so its text at 67, 2: a click at 70, 5 is its cell 3, 3 (SGR 4;4).
	a.Update(tea.MouseClickMsg{X: 70, Y: 5, Button: tea.MouseLeft})
	// A release reaches the pane wherever it is, clamped to the pane's
	// cells: on the status bar, below the sidebar, is its cell 1, 26.
	a.Update(tea.MouseReleaseMsg{X: 3, Y: 29, Button: tea.MouseLeft})
	if a.tabs[0].focus != r || a.inbox {
		t.Fatal("a click did not focus the pane under it")
	}
	received(t, r, "1b 5b 3c 30 3b 34 3b 34 4d 1b 5b 3c 30 3b 31 3b 32 36 6d")
	received(t, l, "")
}

func TestStatus(t *testing.T) {
	a := newApp(t, "")
	n := a.tabs[0].focus
	a.Update(pane.DroppedMsg{Session: n.p.s})
	if !strings.Contains(ansi.Strip(a.View().Content), term.ErrInputFull.Error()) {
		t.Error("dropped input shows no warning")
	}
	n.p.s.Close()
	a.Update(pane.ExitMsg{Session: n.p.s, Err: n.p.s.Exit()})
	if v := ansi.Strip(a.View().Content); !strings.Contains(v, "[exited: ") {
		t.Errorf("an exited pane shows no status:\n%s", v)
	}
}

// TestWarnOnce (integration-004): Config.Warn, rapt ui's one line about the
// sandbox, shows in the status bar at start; the first key clears it, and
// nothing brings it back for the session.
func TestWarnOnce(t *testing.T) {
	const warn = "sandbox unavailable on this system: reduced protection — see 'rapt integration status'"
	a, err := New(Config{
		Argv: []string{"sh", "-c", `stty raw -echo && exec "$0"`, os.Args[0]},
		Env:  append(os.Environ(), "RAPT_TEST_HEXECHO=ready\r\n"),
		Dir:  t.TempDir(), Cols: 140, Rows: 30, Warn: warn,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	received(t, a.tabs[0].focus, "")
	if !strings.Contains(ansi.Strip(a.View().Content), warn) {
		t.Fatalf("no warning at start:\n%s", ansi.Strip(a.View().Content))
	}
	press(a, char('a'))
	a.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	press(a, ctrlP, char('z'), ctrlP, char('z'))
	if v := ansi.Strip(a.View().Content); strings.Contains(v, "sandbox unavailable") {
		t.Errorf("the warning came back:\n%s", v)
	}
}

// TestRaptPane: each pane's RAPT_PANE is "<tab>:<pane>", unique in the
// workspace, over one the workspace itself was started with.
func TestRaptPane(t *testing.T) {
	a, err := New(Config{
		Argv: []string{"sh", "-c", `echo "pane=$RAPT_PANE."; exec sleep 30`},
		Env:  append(os.Environ(), "RAPT_PANE=9:9"),
		Dir:  t.TempDir(), Cols: 100, Rows: 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	press(a, ctrlP, char('|'), ctrlP, char('c'))
	want := []string{"1:2", "1:3", "4:5"}
	var got []string
	for _, n := range a.panes() {
		got = append(got, n.p.id)
		shows(t, n, "pane="+n.p.id+".")
	}
	if !slices.Equal(got, want) {
		t.Errorf("ids %q, want %q", got, want)
	}
}

// shows waits until the pane shows text.
func shows(t *testing.T, n *node, text string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if strings.Contains(ansi.Strip(n.p.m.View().Content), text) {
			return
		}
	}
	t.Fatalf("the pane never showed %q:\n%s", text, ansi.Strip(n.p.m.View().Content))
}

// TestNoRules (review M1): the panes' foreground is checked with
// Config.NoRules; a pane whose claude runs without rapt's rules gets a
// marked title, and the status bar says so once, until that changes. A
// start-up warning it covers comes back once no pane is marked.
func TestNoRules(t *testing.T) {
	const startup = "sandbox unavailable on this system"
	bare := false
	var seen []term.Proc
	a, err := New(Config{
		Argv: []string{"sleep", "30"}, Env: os.Environ(), Dir: t.TempDir(), Cols: 100, Rows: 30, Warn: startup,
		NoRules: func(fg []term.Proc) bool { seen = fg; return bare },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	check := func() {
		t.Helper()
		_, cmd := a.Update(pollMsg{})
		if _, next := a.Update(cmd()); next == nil {
			t.Fatal("no next check")
		}
	}
	status := func() string {
		rows := strings.Split(ansi.Strip(a.View().Content), "\n")
		return rows[len(rows)-1]
	}
	marked := func() bool { // the title, in the alert style
		return strings.Contains(strings.Split(a.View().Content, "\n")[1], alertStyle.Render(" sleep · Claude · ○ Disconnected "))
	}
	check()
	if a.tabs[0].focus.p.bare || marked() || !strings.Contains(status(), startup) ||
		!slices.ContainsFunc(seen, func(p term.Proc) bool { return slices.Equal(p.Argv, []string{"sleep", "30"}) }) {
		t.Fatalf("a pane with rules is marked, the start-up line is gone (%q), or the check saw %+v", status(), seen)
	}
	steps := []struct {
		bare   bool
		key    bool   // a key first
		status string // what the status bar holds
		mark   bool
	}{
		{true, false, noRules[:40], true},      // covers the start-up line
		{true, false, noRules[:40], true},      // unchanged
		{false, false, startup, false},         // the start-up line again
		{true, true, noRules[:40], true},       // the key cleared the start-up line
		{true, true, "ctrl+p prefix", true},    // and this one, which stays away
		{false, false, "ctrl+p prefix", false}, // nothing held
		{true, false, noRules[:40], true},      // a change: the line again
	}
	for i, st := range steps {
		if st.key {
			press(a, char('x'))
		}
		bare = st.bare
		check()
		if !strings.HasPrefix(status(), " "+st.status) || marked() != st.mark {
			t.Errorf("step %d: status %q, marked %v", i, status(), marked())
		}
	}
	// Two panes marked one after the other: the start-up line the first
	// covered is the one that comes back.
	press(a, ctrlP, char('|'))
	s1, s2 := a.panes()[0].p.s, a.panes()[1].p.s
	a.Update(rulesMsg{s1: {}, s2: {}})
	a.warn = startup
	for _, m := range []rulesMsg{{s1: {bare: true}, s2: {}}, {s1: {bare: true}, s2: {bare: true}}, {s1: {}, s2: {}}} {
		a.Update(m)
	}
	if !strings.HasPrefix(status(), " "+startup) {
		t.Errorf("after two panes' marks: %q", status())
	}

	// Claudes: the panes whose foreground runs claude with rapt's rules,
	// in the layout's order, as of the last check.
	id1, id2 := a.panes()[0].p.id, a.panes()[1].p.id
	for _, c := range []struct {
		m    rulesMsg
		want []string
	}{
		{rulesMsg{s1: {ruled: true}, s2: {}}, []string{id1}},
		{rulesMsg{s1: {ruled: true}, s2: {ruled: true}}, []string{id1, id2}},
		{rulesMsg{s1: {bare: true}, s2: {ruled: true}}, []string{id2}},
		{rulesMsg{s1: {}, s2: {}}, nil},
	} {
		a.Update(c.m)
		if got := a.Claudes(); !slices.Equal(got, c.want) {
			t.Errorf("Claudes after %v = %q, want %q", c.m, got, c.want)
		}
	}
}

// slowSidebar takes d to close, as the inbox does while its agents stop.
type slowSidebar struct {
	placeholder
	d      time.Duration
	closed chan struct{}
}

func (s *slowSidebar) Update(tea.Msg) (tea.Model, tea.Cmd) { return s, nil }
func (s *slowSidebar) Close()                              { time.Sleep(s.d); close(s.closed) }

// TestCloseAtOnce: Close stops the panes and closes the sidebar at once,
// not one after another: Windows gives rapt about 5 s once its console
// window closes. Each pane here ignores the hangup, so it stops only when
// killed after the 2 s grace; the sidebar takes 1.5 s.
func TestCloseAtOnce(t *testing.T) {
	sb := &slowSidebar{d: 1500 * time.Millisecond, closed: make(chan struct{})}
	a, err := New(Config{Argv: []string{"sh", "-c", `trap "" HUP; echo ready; while :; do sleep 1; done`}, Dir: t.TempDir(), Cols: 100, Rows: 30, Sidebar: sb})
	if err != nil {
		t.Fatal(err)
	}
	a.command("|", tea.KeyPressMsg{})
	for _, n := range a.panes() {
		for deadline := time.Now().Add(10 * time.Second); !strings.Contains(n.p.m.View().Content, "ready"); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("a pane never got ready:\n%s", n.p.m.View().Content)
			}
		}
	}
	if n := len(a.panes()); n != 2 {
		t.Fatalf("%d panes, want 2", n)
	}
	start := time.Now()
	a.Close()
	took := time.Since(start)
	select {
	case <-sb.closed:
	default:
		t.Fatal("Close did not close the sidebar")
	}
	if took < 2*time.Second || took > 3*time.Second {
		t.Fatalf("Close took %v, want the 2 s grace once: everything at once", took)
	}
}

// TestPanel: a sidebar that shows a panel (Wide) gets a wider slot beside
// the panes, which stay in view and keep their keys; Esc in the sidebar is
// then the sidebar's, to close the panel. One that takes over (a gate
// screen) keeps every key and paste, a click on a pane neither focuses it
// nor reaches it, and ctrl+p offers only q, while the pane stays in view.
func TestPanel(t *testing.T) {
	side := &fakeSide{text: "PANEL"}
	a := newAppWith(t, "", side, 120)
	p := a.tabs[0].focus
	at := func(sidebar, pane rect) {
		t.Helper()
		if f := a.layout(a.tabs[0]); f.sidebar != sidebar || f.panes[p] != pane {
			t.Fatalf("sidebar %v, pane %v; want %v, %v", f.sidebar, f.panes[p], sidebar, pane)
		}
		if v := ansi.Strip(a.View().Content); !strings.Contains(v, "│PANEL") || !strings.Contains(v, "│ready") {
			t.Fatalf("want the sidebar and the pane in view:\n%s", v)
		}
	}
	at(rect{0, 1, 32, 28}, rect{32, 1, 88, 28})
	side.take = true // a gate, though the sidebar never had the focus
	a.relayout()
	press(a, char('x'))
	a.Update(tea.PasteMsg{Content: "y"})
	if v := a.View(); v.Cursor != nil || strings.Count(v.Content, focusStyle.Render("╭─")) != 1 || !slices.Equal(side.keys, []string{"x", "paste y"}) {
		t.Fatalf("under a gate the pane looks focused (cursor %v) or the sidebar got %q", v.Cursor, side.keys)
	}
	side.take, side.wide, side.keys = false, true, nil
	a.relayout()
	at(rect{0, 1, 75, 28}, rect{75, 1, 45, 28})
	press(a, char('a')) // the pane has the focus
	received(t, p, "61")
	a.Update(lclick(10, 5)) // the sidebar's
	press(a, tea.KeyPressMsg{Code: tea.KeyEscape})
	if !a.inbox || !slices.Equal(side.keys, []string{"esc"}) {
		t.Fatalf("esc with a panel open: the sidebar has the focus %v and got %q", a.inbox, side.keys)
	}

	side.take = true
	a.relayout()
	at(rect{0, 1, 75, 28}, rect{75, 1, 45, 28})
	a.Update(lclick(90, 10)) // on the pane
	press(a, char('b'), ctrlP, char('|'))
	a.Update(tea.PasteMsg{Content: "zz"})
	if got := side.keys[1:]; !slices.Equal(got, []string{"b", "paste zz"}) || len(a.tabs[0].root.leaves()) != 1 || !a.inbox || side.last() != lclick(89, 8) {
		t.Fatalf("under a gate the sidebar got %q and %v, %d panes, the sidebar focused %v", got, side.last(), len(a.tabs[0].root.leaves()), a.inbox)
	}
	received(t, p, "61")

	side.take, side.wide = false, false
	a.relayout()
	at(rect{0, 1, 32, 28}, rect{32, 1, 88, 28})
}

// TestStatusNotice: a newer rapt's notice sits at the status bar's end,
// kept whole while the keys are cut on a narrow window.
func TestStatusNotice(t *testing.T) {
	const n = "rapt v0.1.2 is out: run 'rapt update'"
	a := &App{tabs: []*tab{{}}}
	if s := ansi.Strip(a.status(false, 120)); strings.Contains(s, "is out") {
		t.Errorf("a notice before any: %q", s)
	}
	a.Update(noticeMsg(n))
	for _, w := range []int{120, 70} {
		s := ansi.Strip(a.status(false, w))
		if !strings.HasSuffix(s, n+" ") || ansi.StringWidth(s) != w || !strings.HasPrefix(s, " ctrl+p prefix") {
			t.Errorf("width %d: %q", w, s)
		}
	}
	if s := ansi.Strip(a.status(true, 140)); !strings.HasSuffix(s, n+" sidebar hidden: window too narrow ") {
		t.Errorf("narrow: %q", s)
	}
}

// TestNoticeAgain: the notice is asked for again after each one, and the
// last one shows.
func TestNoticeAgain(t *testing.T) {
	lines := make(chan string, 2)
	lines <- "rapt v0.1.2 is out: run 'rapt update'"
	lines <- "rapt was updated: quit and open it again for v0.1.2"
	a := &App{tabs: []*tab{{}}, cfg: Config{Notice: func() string { return <-lines }}}
	cmd := a.waitNotice()
	for range 2 {
		_, cmd = a.Update(cmd())
	}
	if s := ansi.Strip(a.status(false, 120)); cmd == nil || !strings.HasSuffix(s, " rapt was updated: quit and open it again for v0.1.2 ") || strings.Contains(s, "is out") {
		t.Errorf("status %q", s)
	}
	if s := ansi.Strip(a.status(true, 44)); !strings.HasPrefix(strings.TrimSpace(s), "rapt was updated: quit and open it again") {
		t.Errorf("narrow: %q", s)
	}
}

// runMsg is a Runner: its program, and the errors its Done got.
type runMsg struct {
	argv []string
	done *[]error
}

func (r runMsg) Run() ([]string, string, string) { return r.argv, os.TempDir(), "edit T-1" }
func (r runMsg) Done(err error) tea.Msg          { *r.done = append(*r.done, err); return nil }

// runAll runs cmd and, for a batch, each of its commands.
func runAll(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	if b, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range b {
			runAll(c)
		}
	}
}

// TestRunner: a sidebar's Runner opens a pane beside the focused one,
// titled as it says, with the focus. When its program exits the pane
// closes, the sidebar gets the focus back and Done how it exited; a pane
// closed by hand (ctrl+p x) reports that. A program that can't start
// reports at once, and no pane opens.
func TestRunner(t *testing.T) {
	a := newApp(t, "")
	var done []error
	a.Update(runMsg{[]string{"sh", "-c", "exit 3"}, &done})
	tb := a.tabs[a.cur]
	n := tb.focus
	if len(tb.root.leaves()) != 2 || n.p.name != "edit T-1" || a.inbox {
		t.Fatalf("%d panes, focus %q, inbox focused %v", len(tb.root.leaves()), n.p.name, a.inbox)
	}
	select {
	case <-n.p.s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the program never exited")
	}
	_, cmd := a.Update(pane.ExitMsg{Session: n.p.s, Err: errors.New("exit status 3")})
	runAll(cmd)
	if len(tb.root.leaves()) != 1 || !a.inbox || len(done) != 1 || done[0] == nil || done[0].Error() != "exit status 3" {
		t.Fatalf("after the exit: %d panes, inbox focused %v, done %v", len(tb.root.leaves()), a.inbox, done)
	}

	a.Update(runMsg{[]string{"sh", "-c", "sleep 30"}, &done})
	press(a, tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl}, char('x'))
	_, cmd = a.Update(char('y'))
	runAll(cmd)
	if len(tb.root.leaves()) != 1 || len(done) != 2 || done[1] == nil || !strings.Contains(done[1].Error(), "closed") {
		t.Fatalf("closed by hand: %d panes, done %v", len(tb.root.leaves()), done)
	}

	_, cmd = a.Update(runMsg{[]string{filepath.Join(t.TempDir(), "no-such-editor")}, &done})
	runAll(cmd)
	if len(tb.root.leaves()) != 1 || len(done) != 3 || done[2] == nil || !a.inbox {
		t.Fatalf("a program that can't start: %d panes, done %v", len(tb.root.leaves()), done)
	}
}

// focusTo is a sidebar's Focuser.
type focusTo string

func (f focusTo) FocusPane() string { return string(f) }

// TestFocuser: a sidebar's Focuser gives the focus to the pane it names,
// in its tab, out of the sidebar; one that names no pane changes nothing.
func TestFocuser(t *testing.T) {
	a := newApp(t, "")
	first := a.tabs[0].focus
	if _, err := a.newTab(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	a.inbox = true
	a.Update(focusTo("1:999"))
	if a.cur != 1 || !a.inbox {
		t.Fatalf("a pane that is none moved the focus: tab %d, sidebar %v", a.cur, a.inbox)
	}
	a.Update(focusTo(first.p.id))
	if a.cur != 0 || a.tabs[0].focus != first || a.inbox {
		t.Errorf("after FocusPane(%s): tab %d, sidebar %v", first.p.id, a.cur, a.inbox)
	}
}
