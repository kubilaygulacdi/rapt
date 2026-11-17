package term

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestForegroundWindows: Foreground is the pane's process tree, its
// grandchildren too, each with its executable, argv, parent and creation
// time, and nothing outside the pane; nil once the pane is closed.
func TestForegroundWindows(t *testing.T) {
	s := start(t, Config{Argv: cmd("cmd /c ping -n 600 127.0.0.1"), Env: os.Environ()})
	named := func(fg []Proc, exe string) []Proc {
		return slices.DeleteFunc(slices.Clone(fg), func(p Proc) bool { return !strings.EqualFold(filepath.Base(p.Exe), exe) })
	}
	var fg []Proc
	for deadline := time.Now().Add(10 * time.Second); len(named(fg, "ping.exe")) == 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no ping in the pane's tree: %+v", fg)
		}
		fg = s.Foreground()
	}
	byPID := map[int]Proc{}
	for _, p := range fg {
		byPID[p.PID] = p
	}
	root, ping := fg[0], named(fg, "ping.exe")[0]
	inner := byPID[ping.Parent]
	switch {
	case root.PID != int(s.p.(*conPTY).pid) || !strings.EqualFold(filepath.Base(root.Exe), "cmd.exe"):
		t.Errorf("the root is %+v, want the pane's cmd", root)
	case !strings.EqualFold(filepath.Base(inner.Exe), "cmd.exe") || inner.Parent != root.PID:
		t.Errorf("ping's parent is %+v, want the inner cmd, the root's child", inner)
	case len(ping.Argv) != 4 || !slices.Equal(ping.Argv[1:], []string{"-n", "600", "127.0.0.1"}):
		t.Errorf("ping's argv: %q", ping.Argv)
	case root.Started.IsZero() || inner.Started.Before(root.Started) || ping.Started.Before(inner.Started):
		t.Errorf("creation times: root %v, inner %v, ping %v", root.Started, inner.Started, ping.Started)
	case len(fg) != 3:
		t.Errorf("the tree holds %d processes, want 3: %+v", len(fg), fg)
	}
	if slices.ContainsFunc(fg, func(p Proc) bool { return p.PID == os.Getpid() || p.Env != nil }) {
		t.Errorf("the test process, or an environment, in the pane's tree: %+v", fg)
	}
	s.Close()
	if fg := s.Foreground(); fg != nil {
		t.Errorf("after Close: %+v", fg)
	}
}
