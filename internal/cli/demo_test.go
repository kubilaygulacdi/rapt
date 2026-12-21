package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestDemoNoTerminal(t *testing.T) {
	if code, _, stderr := run(t, nil, "demo"); code != exitError || !strings.Contains(stderr, "interactive terminal") {
		t.Fatalf("demo without terminal: %d %s", code, stderr)
	}
	if code, _, _ := run(t, nil, "demo", "unexpected"); code != exitUsage {
		t.Fatalf("demo arguments: %d", code)
	}
}

func TestDemoExchange(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	original := filepath.Join(root, "existing")
	parent := Env{Getenv: func(k string) string {
		switch k {
		case "RAPT_HOME", "HOME", "GIT_DIR":
			return original
		case "GIT_CONFIG_GLOBAL":
			return filepath.Join(original, "gitconfig")
		}
		return os.Getenv(k)
	}}
	alex, emma, err := demoTeam(ctx, parent, filepath.Join(root, "demo team"))
	if err != nil {
		t.Fatal(err)
	}
	tm := &team{t: t, homes: map[string]string{"alex": alex.Getenv("RAPT_HOME"), "emma": emma.Getenv("RAPT_HOME")}}
	for name, user := range map[string]Env{"alex": alex, "emma": emma} {
		dir, _ := user.Getwd()
		if _, err := os.Stat(filepath.Join(dir, "refunds.ts")); err != nil {
			t.Fatal(err)
		}
		if user.Getenv("GIT_DIR") != "" || user.Getenv("GIT_ALLOW_PROTOCOL") != "file" || !strings.HasPrefix(tm.homes[name], root+string(os.PathSeparator)) {
			t.Fatalf("demo leaked environment for %s", name)
		}
	}
	thread, err := demoDraft(ctx, alex, "")
	if err != nil {
		t.Fatal(err)
	}
	check := func(u *tui, step int, want bool) {
		t.Helper()
		s := demoScreen{fullScreen: fullScreen{u.m}, thread: thread, step: step, width: 160, height: 402}
		s.Update(nil)
		if s.next != want || !strings.Contains(s.View().Content, "LOCAL DEMO") {
			t.Fatalf("step %d advanced=%v, want %v", step, s.next, want)
		}
	}
	// hint is the bottom line of step's screen 80 columns wide: whole, never cut.
	hint := func(u *tui, step int, want ...string) {
		t.Helper()
		s := demoScreen{fullScreen: fullScreen{u.m}, thread: thread, step: step, width: 80, height: 402}
		lines := strings.Split(ansi.Strip(s.View().Content), "\n")
		last := lines[len(lines)-1]
		if strings.Contains(last, "…") || ansi.StringWidth(last) > 80 {
			t.Fatalf("step %d hint cut at 80 columns: %q", step, last)
		}
		for _, w := range want {
			if !strings.Contains(last, w) {
				t.Fatalf("step %d hint %q, want %q", step, last, w)
			}
		}
	}
	a := newTUI(t, tm, "alex")
	check(a, 0, false)
	hint(a, 0, "Refund events", "NEEDS YOU", "Enter")
	a.keys("enter")
	hint(a, 0, "m > Approve", "click Yes", "WAITING")
	a.keys("esc")
	a.menu(1)
	a.want("Send this to Emma (payments-api)?")
	a.click("[ No ]", false)
	check(a, 0, false)
	a.keys("esc")
	a.menu(1)
	a.click("[ Yes ]", false)
	check(a, 0, true)
	a.m.Close()

	e := newTUI(t, tm, "emma")
	check(e, 1, false)
	hint(e, 1, "Refund events", "NEEDS YOU", "Enter")
	e.keys("enter")
	hint(e, 1, "m > Give to agent", "under WAITING", "None runs")
	e.menu(1)
	check(e, 1, true)
	e.m.Close()
	if reply, err := demoDraft(ctx, emma, thread); err != nil || reply != thread {
		t.Fatalf("reply %q: %v", reply, err)
	}
	e = newTUI(t, tm, "emma")
	check(e, 2, false)
	hint(e, 2, "sample reply", "NEEDS YOU", "Enter")
	e.menu(1)
	e.want("Send this to Alex (merchant-ui)?")
	e.click("[ Yes ]", false)
	check(e, 2, true)
	e.m.Close()
	a = newTUI(t, tm, "alex")
	hint(a, 3, "Emma replied", "NEEDS YOU", "Enter")
	a.keys("enter")
	a.want("Emma replied", "refund.updated", "paid or failed")
	check(a, 3, false)
	hint(a, 3, "No Claude session", "stays under NEEDS YOU", "q to finish")
	a.m.Close()
	if _, err := os.Stat(original); !os.IsNotExist(err) {
		t.Fatalf("touched original home: %v", err)
	}
}
