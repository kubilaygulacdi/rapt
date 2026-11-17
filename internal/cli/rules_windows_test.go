package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/kubilaygulacdi/rapt/internal/term"
)

// TestPaneRulesWindows: in a cmd pane, claude typed through the shim, or
// run by rapt ui -- claude, has rapt's rules: the shim's claude.exe is its
// parent. The same claude typed by its full path has not, and the pane is
// marked. The real claude is the test binary (TestMain's fake, which
// waits), told by the path the shim pinned.
func TestPaneRulesWindows(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	flags := []string{"--mcp-config={}", `--settings={"a":1}`}
	s, err := newShim(runtime.GOOS, filepath.Join(t.TempDir(), "data"), os.Getuid(), self, self, flags)
	if err != nil {
		t.Fatal(err)
	}
	defer s.remove()
	check := bareClaude(runtime.GOOS, s.token, flags, self, s.claude())
	tests := []struct {
		name  string
		argv  []string // instead of cmd
		typed string
		bare  bool
	}{
		{"through the shim", nil, "claude -c", false},
		{"rapt ui -- claude", paneArgv([]string{"claude", "-c"}, s.claude()), "", false},
		{"by its full path", nil, `"` + self + `" -c`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			argv, env := s.start(tt.argv, os.Getenv("ComSpec"), append(os.Environ(), "RAPT_FAKE_CLAUDE=1"))
			p, err := term.Start(term.Config{Argv: argv, Env: env, Dir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			if tt.typed != "" {
				if _, err := p.Write([]byte(tt.typed + "\r")); err != nil {
					t.Fatal(err)
				}
			}
			var fg []term.Proc
			for deadline := time.Now().Add(10 * time.Second); !slices.ContainsFunc(fg, func(p term.Proc) bool { return strings.EqualFold(p.Exe, self) }); time.Sleep(50 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("no claude in the pane's tree: %+v", fg)
				}
				fg = p.Foreground()
			}
			if got := check(fg); got != tt.bare {
				t.Errorf("tree %+v: bare %v, want %v", fg, got, tt.bare)
			}
		})
	}
}

// TestClipboardWindows: rapt ui's copy puts the text on the Windows
// clipboard, each line ended with CRLF. The text there before comes back.
func TestClipboardWindows(t *testing.T) {
	if old, ok := clipboardText(t); ok {
		t.Cleanup(func() { _ = setClipboard(old) })
	}
	clipboard(Env{})("two\nlines, ünï ✓\r\nend")
	if got, ok := clipboardText(t); !ok || got != "two\r\nlines, ünï ✓\r\nend" {
		t.Errorf("the clipboard holds %q (text: %v)", got, ok)
	}
}

// clipboardText is the clipboard's text; ok is false if it holds none.
func clipboardText(t *testing.T) (text string, ok bool) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := openClip(); err != nil {
		t.Fatal(err)
	}
	defer closeClipboard.Call()
	h, _, _ := user32.NewProc("GetClipboardData").Call(cfUnicodeText)
	if h == 0 {
		return "", false
	}
	p, _, err := globalLock.Call(h)
	if p == 0 {
		t.Fatal("lock the clipboard's text:", err)
	}
	defer globalUnlock.Call(h)
	n, _, _ := kernel32.NewProc("lstrlenW").Call(p)
	buf := make([]uint16, n+1)
	moveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), p, n*2)
	return windows.UTF16ToString(buf), true
}
