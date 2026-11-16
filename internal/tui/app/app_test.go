package app

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/term"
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
	os.Exit(m.Run())
}

// newApp opens a 100×30 workspace whose panes run the hex-echo child.
func newApp(t *testing.T, setup string) *App {
	t.Helper()
	a, err := New(Config{
		Argv: []string{"sh", "-c", `stty raw -echo && exec "$0"`, os.Args[0]},
		Env:  append(os.Environ(), "RAPT_TEST_HEXECHO="+setup+"ready\r\n"),
		Dir:  t.TempDir(), Cols: 100, Rows: 30,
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
	a.Update(tea.MouseClickMsg{X: 3, Y: 5, Button: tea.MouseLeft}) // the sidebar
	a.Update(tea.MouseReleaseMsg{X: 3, Y: 5, Button: tea.MouseLeft})
	if a.tabs[0].focus != r {
		t.Fatal("a click did not focus the pane under it")
	}
	received(t, r, "1b 5b 3c 30 3b 34 3b 34 4d 1b 5b 3c 30 3b 31 3b 34 6d")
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
// marked title, and the status bar says so once, until that changes.
func TestNoRules(t *testing.T) {
	bare := false
	var seen [][]string
	a, err := New(Config{
		Argv: []string{"sleep", "30"}, Env: os.Environ(), Dir: t.TempDir(), Cols: 100, Rows: 30,
		NoRules: func(fg [][]string) bool { seen = fg; return bare },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	n := a.tabs[0].focus
	check := func() {
		t.Helper()
		_, cmd := a.Update(pollMsg{})
		if _, next := a.Update(cmd()); next == nil {
			t.Fatal("no next check")
		}
	}
	view := func() (title, status string) {
		rows := strings.Split(a.View().Content, "\n")
		return rows[1], ansi.Strip(rows[len(rows)-1])
	}
	marked := func() bool { // the title, in the alert style
		title, _ := view()
		return strings.Contains(title, alertStyle.Render(" sleep · claude without rapt's rules "))
	}
	check()
	if _, status := view(); n.p.bare || marked() || strings.Contains(status, "without rapt's rules") || !slices.ContainsFunc(seen, func(a []string) bool { return slices.Equal(a, []string{"sleep", "30"}) }) {
		t.Fatalf("a pane with rules is marked, or the check saw %q", seen)
	}
	bare = true
	check()
	if _, status := view(); !marked() || !strings.HasPrefix(status, " "+noRules[:40]) {
		t.Errorf("not marked: %q", status)
	}
	press(a, char('x'))
	check()
	if _, status := view(); !marked() || strings.Contains(status, "without rapt's rules") {
		t.Errorf("the line came back while nothing changed: %q", status)
	}
	bare = false
	check()
	bare = true
	check()
	if _, status := view(); !strings.Contains(status, "without rapt's rules") {
		t.Errorf("no line after it changed again: %q", status)
	}
}
