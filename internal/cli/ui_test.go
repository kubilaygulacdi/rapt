package cli

import (
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestPaneArgv(t *testing.T) {
	const exe = "/opt/poke/bin/poke"
	onPath := func(string) (string, error) { return "/usr/bin/claude", nil }
	missing := func(string) (string, error) { return "", errors.New("not found") }
	shell := func(k string) string { return map[string]string{"SHELL": "/bin/zsh"}[k] }
	none := func(string) string { return "" }
	mcp := `--mcp-config={"mcpServers":{"poke":{"command":"/opt/poke/bin/poke","args":["mcp"]}}}`
	tests := []struct {
		name     string
		args     []string
		getenv   func(string) string
		lookPath func(string) (string, error)
		want     []string
	}{
		{"claude by default", nil, shell, onPath, []string{"claude", mcp}},
		{"shell without claude", nil, shell, missing, []string{"/bin/zsh"}},
		{"sh without SHELL", nil, none, missing, []string{"/bin/sh"}},
		{"another command", []string{"bash", "-l"}, shell, onPath, []string{"bash", "-l"}},
		{"claude with args", []string{"/usr/local/bin/claude", "--model", "x", "hi"}, shell, onPath,
			[]string{"/usr/local/bin/claude", mcp, "--model", "x", "hi"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := paneArgv(tt.args, tt.getenv, tt.lookPath, exe); !slices.Equal(got, tt.want) {
				t.Errorf("argv %q, want %q", got, tt.want)
			}
		})
	}
	var cfg struct {
		MCPServers map[string]struct {
			Command string
			Args    []string
		}
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(mcp, "--mcp-config=")), &cfg); err != nil {
		t.Fatal(err)
	}
	if s := cfg.MCPServers["poke"]; len(cfg.MCPServers) != 1 || s.Command != exe || !slices.Equal(s.Args, []string{"mcp"}) {
		t.Errorf("the MCP config is %+v", cfg)
	}
}

func TestUIArgs(t *testing.T) {
	tests := []struct {
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{[]string{"ui"}, exitError, "", "needs an interactive terminal"},
		{[]string{"help", "ui"}, exitOK, "ctrl+p |", ""},
		{[]string{"help", "ui"}, exitOK, "never send", ""},
	}
	for _, tt := range tests {
		code, stdout, stderr := run(t, nil, tt.args...)
		if code != tt.wantCode || !strings.Contains(stdout, tt.wantStdout) || !strings.Contains(stderr, tt.wantStderr) {
			t.Errorf("poke %v: code %d, stdout %q, stderr %q", tt.args, code, stdout, stderr)
		}
	}
}

// TestUISmoke drives the real binary in tmux: split, type in each pane,
// resize, quit.
func TestUISmoke(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not on PATH")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "poke")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/kubilaygulacdi/poke/cmd/poke").CombinedOutput(); err != nil {
		t.Fatalf("build poke: %v\n%s", err, out)
	}
	if code, _, stderr := runHome(t, dir, "register", "user", "--handle", "ada", "--name", "Ada"); code != exitOK {
		t.Fatalf("register: %s", stderr)
	}
	sock := filepath.Join(dir, "tmux")
	tmux := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("tmux", append([]string{"-S", sock, "-f", "/dev/null"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "-S", sock, "kill-server").Run() })
	// sh reports poke's exit status: tmux's #{pane_dead_status} sometimes
	// misses it.
	tmux("new-session", "-d", "-s", "ui", "-x", "100", "-y", "24", "sh", "-c", `"$@"; echo "poke exited $?"; exec sleep 60`,
		"sh", "env", "PS1=$ ", "HOME="+dir, "POKE_HOME="+dir, bin, "ui", "--cwd", dir, "--", "bash", "--norc", "--noprofile")
	keys := func(k ...string) { tmux(append([]string{"send-keys", "-t", "ui"}, k...)...) }
	// wait polls the screen until ok, and returns it.
	wait := func(what string, ok func(lines []string) bool) []string {
		t.Helper()
		var lines []string
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if lines = strings.Split(strings.TrimRight(tmux("capture-pane", "-p", "-t", "ui"), "\n"), "\n"); ok(lines) {
				return lines
			}
		}
		t.Fatalf("never saw %s:\n%s", what, strings.Join(lines, "\n"))
		return nil
	}
	// row finds the row showing text and reports whether it is in the left
	// one of two panes.
	row := func(lines []string, text string) (found, isLeft bool) {
		for _, l := range lines {
			if i := strings.Index(l, "│"+text+" "); i >= 0 {
				return true, i < strings.LastIndex(l, "││")
			}
		}
		return false, false
	}
	shown := func(text string, left bool) func([]string) bool {
		return func(lines []string) bool { f, l := row(lines, text); return f && l == left }
	}

	wait("a prompt", func(l []string) bool { return strings.Contains(strings.Join(l, "\n"), "│$ ") })
	wait("the sandbox warning", func(l []string) bool {
		return strings.Contains(l[len(l)-1], "Claude Code's sandbox is off: your agent could read poke's key.")
	})
	wait("the hint in the sidebar", func(l []string) bool { return strings.Contains(strings.Join(l, "\n"), "│join a hub: poke hub join") })
	keys("C-p", "|")
	wait("two panes", func(l []string) bool { return strings.Count(l[1], "╭─ bash") == 2 })
	keys("echo one", "Enter")
	wait("one on the right", shown("one", false))
	keys("C-p", "Left", "echo two", "Enter")
	wait("two on the left", shown("two", true))

	tmux("resize-window", "-t", "ui", "-x", "70", "-y", "16")
	wait("the frame at 70×16", func(l []string) bool {
		return len(l) == 16 && utf8.RuneCountInString(l[1]) == 70 && strings.Count(l[1], "╭─ bash") == 2 && strings.HasPrefix(l[14], "╰") &&
			strings.Contains(l[15], "ctrl+p prefix")
	})

	keys("C-p", "q")
	wait("the quit question", func(l []string) bool { return strings.Contains(l[len(l)-1], "quit and stop 2") })
	keys("y")
	wait("poke exit 0", func(l []string) bool { return slices.Contains(l, "poke exited 0") })
}
