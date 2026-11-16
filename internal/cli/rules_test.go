package cli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/term"
)

// TestMain: run under the name claude, the test binary is a fake Claude
// Code that waits in a pane's foreground, where rapt ui looks for it.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "claude" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestBareClaude(t *testing.T) {
	flags := []string{"--mcp-config={}", `--settings={"a":1}`}
	const shim = "/data/shim/1/claude"
	ruled := append([]string{"/home/ada/.local/bin/claude"}, append(flags, "-c")...)
	tests := []struct {
		name string
		fg   [][]string
		bare bool
	}{
		{"nothing", nil, false},
		{"the shell", [][]string{{"bash", "--rcfile", "/data/shim/1/bashrc"}}, false},
		{"claude with rapt's flags", [][]string{ruled}, false},
		{"claude without", [][]string{{"claude", "--resume", "x"}}, true},
		{"claude with only some", [][]string{{"claude", flags[0]}}, true},
		{"a pipeline into claude", [][]string{{"cat", "notes"}, {"/usr/bin/claude", "-p"}}, true},
		{"npm's cli.js", [][]string{{"node", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js"}}, true},
		{"npm's claude with the flags", [][]string{append([]string{"node", "/home/ada/.npm/bin/claude"}, flags...)}, false},
		{"a planted script", [][]string{{"/bin/sh", "/repo/bin/claude"}, {"sleep", "60"}}, true},
		{"the shim, about to exec", [][]string{{"/bin/sh", shim, "-c"}}, false},
		{"an editor on a file named claude", [][]string{{"vim", "claude"}}, false},
		{"a claude inside a ruled one", [][]string{ruled, {"claude", "-p", "x"}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := bareClaude(flags, shim)(tt.fg); got != tt.bare {
				t.Errorf("bare %v, want %v", got, tt.bare)
			}
		})
	}
}

// TestPaneRules (review M1): in a bash pane, claude typed through the shim
// runs with rapt's rules; each way around the shim runs it without them,
// and rapt ui sees that in the pane's foreground.
func TestPaneRules(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	local := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(local, 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(local, "claude")); err != nil {
		t.Fatal(err)
	}
	flags := []string{"--mcp-config={}", `--settings={"a":1}`}
	s, err := newShim(filepath.Join(tmp, "data"), os.Getuid(), filepath.Join(local, "claude"), flags)
	if err != nil {
		t.Fatal(err)
	}
	check := bareClaude(flags, filepath.Join(s.dir, "claude"))
	const prepend = `export PATH="$HOME/.local/bin:$PATH"`
	tests := []struct {
		name, bashrc, typed string
		bare                bool
	}{
		{"through the shim", prepend, "claude -c", false},
		{"an alias", `alias claude="$HOME/.local/bin/claude"`, "claude", true},
		{"a function", `claude() { command "$HOME/.local/bin/claude" "$@"; }`, "claude", true},
		{"exec bash", prepend, "exec bash -i\rclaude", true},
		{"a prompt hook", `PROMPT_COMMAND='PATH="$HOME/.local/bin:$PATH"'`, "claude", true},
		{"a planted bin/claude", `PROMPT_COMMAND='PATH="$PWD/bin:$PATH"'`,
			`mkdir -p bin && printf '#!/bin/sh\nsleep 60\n' > bin/claude && chmod +x bin/claude` + "\rclaude", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			writeTestFile(t, filepath.Join(home, ".bashrc"), tt.bashrc+"\n")
			argv, env := s.start(nil, "/bin/bash", []string{"HOME=" + home, "PATH=/usr/bin:/bin", "TERM=dumb"})
			p, err := term.Start(term.Config{Argv: argv, Env: env, Dir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			if _, err := p.Write([]byte(tt.typed + "\r")); err != nil {
				t.Fatal(err)
			}
			// Wait for a claude past the shim, which execs the real one.
			past := func(a []string) bool {
				return filepath.Base(a[0]) == "claude" || len(a) > 1 && filepath.Base(a[1]) == "claude" && a[1] != filepath.Join(s.dir, "claude")
			}
			var fg [][]string
			for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
				if fg = p.Foreground(); slices.ContainsFunc(fg, past) {
					break
				}
			}
			if got := check(fg); got != tt.bare {
				t.Errorf("foreground %q: bare %v, want %v", fg, got, tt.bare)
			}
		})
	}
}
