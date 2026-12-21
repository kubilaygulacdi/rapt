package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/kubilaygulacdi/rapt/internal/term"
	"github.com/kubilaygulacdi/rapt/internal/testhome"
)

// TestMain: run under the name claude, or with RAPT_FAKE_CLAUDE set, the
// test binary is a fake Claude Code that waits in a pane's foreground,
// where rapt ui looks for it. With RAPT_FAKE_WIPE set it first wipes its
// argv to "claude", as Claude Code from npm does (process.title). On
// Windows, as claude.exe, it is a shim's (Shim). With RAPT_FAKE_ECHO set
// it prints its arguments and RAPT_SHIM, a line each, and exits 3, after
// sending its parent Ctrl+C with RAPT_FAKE_INT set. With
// RAPT_FAKE_VALIDATE set, as 'plugin validate', it prints that.
func TestMain(m *testing.M) {
	if code, ok := Shim(os.Args[1:]); ok {
		os.Exit(code)
	}
	if os.Getenv("RAPT_FAKE_ECHO") != "" {
		if p, err := os.FindProcess(os.Getppid()); err == nil && os.Getenv("RAPT_FAKE_INT") != "" && p.Signal(os.Interrupt) == nil {
			time.Sleep(200 * time.Millisecond) // for it to land
		}
		for _, a := range append(os.Args[1:], "RAPT_SHIM="+os.Getenv("RAPT_SHIM")) {
			fmt.Println(a)
		}
		os.Exit(3)
	}
	if v := os.Getenv("RAPT_FAKE_VALIDATE"); v != "" && len(os.Args) > 2 && os.Args[1] == "plugin" && os.Args[2] == "validate" {
		os.Stdout.WriteString(v) // 'claude plugin validate --json': its report
		os.Exit(0)
	}
	if filepath.Base(os.Args[0]) == "claude" || os.Getenv("RAPT_FAKE_CLAUDE") != "" {
		if os.Getenv("RAPT_FAKE_WIPE") != "" {
			wipeArgv()
		}
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(testhome.Run(m)) // never the real home
}

// wipeArgv overwrites the process's argv memory, which os.Args points
// into, with "claude" and NULs, as node does for process.title.
func wipeArgv() {
	first, last := os.Args[0], os.Args[len(os.Args)-1]
	start := unsafe.StringData(first)
	n := uintptr(unsafe.Pointer(unsafe.StringData(last))) + uintptr(len(last)) - uintptr(unsafe.Pointer(start))
	b := unsafe.Slice(start, n)
	clear(b)
	copy(b, "claude")
}

func TestBareClaude(t *testing.T) {
	flags := []string{`--mcp-config={"mcpServers":{"rapt":{"command":"/x/rapt","args":["mcp"]}}}`, `--settings={"a":1}`}
	const token, shim, exe = "T0KEN", "/data/shim/1/claude", "/home/ada/.local/share/claude/versions/2.1.0"
	env, marked := []string{"HOME=/home/ada"}, []string{"HOME=/home/ada", "RAPT_SHIM=" + token}
	ruled := term.Proc{Argv: append([]string{"/home/ada/.local/bin/claude"}, append(flags, "-c")...), Exe: exe, Env: marked}
	tests := []struct {
		name string
		fg   []term.Proc
		bare bool
	}{
		{"nothing", nil, false},
		{"the shell", []term.Proc{{Argv: []string{"bash", "--rcfile", "/data/shim/1/bashrc"}, Env: env}}, false},
		{"claude through the shim", []term.Proc{ruled}, false},
		{"npm's claude through the shim, argv wiped", []term.Proc{{Argv: []string{"claude", "", "", ""}, Exe: "/usr/bin/node", Env: marked}}, false},
		{"claude without the marker", []term.Proc{{Argv: []string{"claude", "--resume", "x"}, Env: env}}, true},
		{"rapt's flags but no marker", []term.Proc{{Argv: append([]string{"/tmp/claude"}, flags...), Env: env}}, true},
		{"another workspace's marker", []term.Proc{{Argv: []string{"claude"}, Env: []string{"RAPT_SHIM=OTHER"}}}, true},
		{"rapt's flags, environment unreadable", []term.Proc{{Argv: append([]string{"claude"}, flags...)}}, false},
		{"some flags, environment unreadable", []term.Proc{{Argv: []string{"claude", flags[0]}}}, true},
		{"the pinned binary by another name", []term.Proc{{Argv: []string{"cc"}, Exe: exe, Env: env}}, true},
		{"an alias to the versioned binary", []term.Proc{{Argv: []string{exe}, Exe: exe, Env: env}}, true},
		{"a pipeline into claude", []term.Proc{{Argv: []string{"cat", "notes"}, Env: env}, {Argv: []string{"/usr/bin/claude", "-p"}, Env: env}}, true},
		{"npm's cli.js", []term.Proc{{Argv: []string{"node", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js"}, Env: env}}, true},
		{"a planted script", []term.Proc{{Argv: []string{"/bin/sh", "/repo/bin/claude"}, Env: env}, {Argv: []string{"sleep", "60"}, Env: env}}, true},
		{"the shim, about to exec", []term.Proc{{Argv: []string{"/bin/sh", shim, "-c"}, Env: env}}, false},
		{"an editor on a file named claude", []term.Proc{{Argv: []string{"vim", "claude"}, Env: env}}, false},
		{"a claude inside a ruled one", []term.Proc{ruled, {Argv: []string{"claude", "-p", "x"}, Env: marked}}, false},
		{"a bare claude beside a fake ruled one", []term.Proc{{Argv: append([]string{"/tmp/claude"}, flags...), Env: env}, {Argv: []string{"claude"}, Env: env}}, true},
		{"argv unreadable", []term.Proc{{Exe: "/usr/bin/cat", Env: env}}, false},
		{"argv unreadable, the pinned binary", []term.Proc{{Exe: exe, Env: env}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := bareClaude("linux", token, flags, exe, shim)(tt.fg); got != tt.bare {
				t.Errorf("bare %v, want %v", got, tt.bare)
			}
			// A session rapt ui may wake: claude with rapt's rules, and none without.
			wantRuled := map[string]bool{"claude through the shim": true, "npm's claude through the shim, argv wiped": true,
				"rapt's flags, environment unreadable": true, "the shim, about to exec": true, "a claude inside a ruled one": true}[tt.name]
			if got := ruledClaude("linux", token, flags, exe, shim)(tt.fg); got != wantRuled {
				t.Errorf("ruled %v, want %v", got, wantRuled)
			}
		})
	}
	// rapt ui's flags not known yet (uiRules): no argv holds them, so an
	// environment that can't be read leaves a claude bare.
	if fg := []term.Proc{{Argv: append([]string{"claude"}, flags...)}}; ruledClaude("linux", token, nil, exe, shim)(fg) || !bareClaude("linux", token, nil, exe, shim)(fg) {
		t.Error("a claude with unknown flags counts as ruled")
	}
}

// TestBareClaudeWindows: on Windows, where the pane's whole process tree
// is its foreground and no environment can be read, a claude has rapt's
// rules when this workspace's shim claude.exe started it or one of its
// ancestors, each created no later than its child. Names and paths compare
// without regard to case, with \ or /.
func TestBareClaudeWindows(t *testing.T) {
	const shim, exe = `C:\Users\ada\AppData\Local\rapt\data\shim\1\claude.exe`, `C:\Users\ada\.local\share\claude\versions\2.1.0.exe`
	const node, npm = `C:\Program Files\nodejs\node.exe`, `C:\Users\ada\AppData\Roaming\npm\node_modules\@anthropic-ai\claude-code\cli.js`
	proc := func(pid, parent, started int, exe string, argv ...string) term.Proc {
		return term.Proc{PID: pid, Parent: parent, Started: time.Unix(1_800_000_000+int64(started), 0), Exe: exe, Argv: argv}
	}
	shell := proc(10, 1, 0, `C:\Program Files\PowerShell\7\pwsh.exe`, "pwsh.exe", "-NoExit")
	theShim := proc(20, 10, 1, shim, shim, "-c")
	ruled := proc(21, 20, 2, exe, exe, "--mcp-config={}", "-c")
	tests := []struct {
		name string
		fg   []term.Proc
		bare bool
	}{
		{"nothing", nil, false},
		{"the shell", []term.Proc{shell}, false},
		{"the shim, starting claude", []term.Proc{shell, theShim}, false},
		{"claude through the shim", []term.Proc{shell, theShim, ruled}, false},
		{"rapt ui -- claude", []term.Proc{theShim, ruled}, false},
		{"claude by its full path", []term.Proc{shell, proc(21, 10, 2, exe, exe, "-c")}, true},
		{"CLAUDE.EXE elsewhere", []term.Proc{shell, proc(21, 10, 2, `D:\TOOLS\CLAUDE.EXE`, "CLAUDE")}, true},
		{"argv unreadable", []term.Proc{shell, proc(21, 10, 2, `D:\tools\claude.exe`)}, true},
		{"argv[0] claude", []term.Proc{shell, proc(21, 10, 2, "", "claude")}, true},
		{"the pinned binary by another name", []term.Proc{shell, proc(21, 10, 2, exe, "cc")}, true},
		{"the pinned binary in another case", []term.Proc{shell, proc(21, 10, 2, strings.ToUpper(exe), "cc")}, true},
		{"the pinned binary through the shim", []term.Proc{shell, theShim, proc(21, 20, 2, exe, "cc")}, false},
		{"npm's cli.js", []term.Proc{shell, proc(21, 10, 2, node, "node", npm)}, true},
		{"npm's cli.js from Git Bash", []term.Proc{shell, proc(21, 10, 2, node, node, strings.ReplaceAll(npm, `\`, "/"))}, true},
		{"npm's sh script in Git Bash", []term.Proc{shell, proc(21, 10, 2, `C:\Program Files\Git\usr\bin\sh.exe`, "/usr/bin/sh", "/c/Users/ada/AppData/Roaming/npm/claude")}, true},
		{"bun runs cli.js through the shim", []term.Proc{shell, theShim, proc(21, 20, 2, `C:\bun\bun.exe`, "bun", npm)}, false},
		{"a claude inside a ruled one", []term.Proc{shell, theShim, ruled,
			proc(30, 21, 3, `C:\Program Files\Git\bin\bash.exe`, "bash", "-c", "claude -p x"), proc(31, 30, 3, exe, "claude", "-p", "x")}, false},
		{"a bare claude beside a ruled one", []term.Proc{shell, theShim, ruled, proc(22, 10, 3, exe, exe)}, true},
		{"the shim's path in another case", []term.Proc{shell, proc(20, 10, 1, strings.ToLower(shim)), ruled}, false},
		{"the shim's PID, taken after claude started", []term.Proc{shell, proc(20, 10, 5, shim), proc(21, 20, 2, exe, exe)}, true},
		{"the shim's creation time unknown", []term.Proc{shell, {PID: 20, Parent: 10, Exe: shim}, ruled}, true},
		{"another workspace's shim", []term.Proc{shell, proc(20, 10, 1, `C:\Users\ada\AppData\Local\rapt\data\shim\2\claude.exe`), ruled}, true},
		{"a cycle of reused PIDs", []term.Proc{proc(40, 41, 5, exe, "claude"), proc(41, 40, 5, `C:\Windows\System32\cmd.exe`, "cmd")}, true},
		{"an editor on a file named claude", []term.Proc{shell, proc(21, 10, 2, `C:\Windows\notepad.exe`, "notepad", "claude")}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := bareClaude("windows", "T0KEN", []string{"--mcp-config={}"}, exe, shim)(tt.fg); got != tt.bare {
				t.Errorf("bare %v, want %v", got, tt.bare)
			}
			wantRuled := map[string]bool{"the shim, starting claude": true, "claude through the shim": true, "rapt ui -- claude": true,
				"the pinned binary through the shim": true, "bun runs cli.js through the shim": true, "a claude inside a ruled one": true,
				"the shim's path in another case": true}[tt.name]
			if got := ruledClaude("windows", "T0KEN", []string{"--mcp-config={}"}, exe, shim)(tt.fg); got != wantRuled {
				t.Errorf("ruled %v, want %v", got, wantRuled)
			}
		})
	}
}

// TestPaneRules (review M1): in a bash pane, claude typed through the shim
// runs with rapt's rules, also when it wipes its argv; each way around the
// shim runs it without them, and rapt ui sees that in the pane's
// foreground.
func TestPaneRules(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bash and symlinks: TestPaneRulesWindows")
	}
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
	pinned, err := filepath.EvalSymlinks(self) // as rapt ui pins it
	if err != nil {
		t.Fatal(err)
	}
	flags := []string{"--mcp-config={}", `--settings={"a":1}`}
	s, err := newShim(runtime.GOOS, filepath.Join(tmp, "data"), os.Getuid(), "", filepath.Join(local, "claude"), flags)
	if err != nil {
		t.Fatal(err)
	}
	check := bareClaude(runtime.GOOS, s.token, flags, pinned, s.claude())
	const prepend = `export PATH="$HOME/.local/bin:$PATH"`
	tests := []struct {
		name, bashrc, typed string
		argv                []string // instead of the shell
		wipe                bool     // npm's claude
		bare                bool
	}{
		{"through the shim", prepend, "claude -c", nil, false, false},
		{"npm's, through the shim", prepend, "claude -c", nil, true, false},
		{"rapt ui -- claude", "", "", paneArgv([]string{"claude", "-c"}, s.claude()), false, false},
		{"an alias", `alias claude="$HOME/.local/bin/claude"`, "claude", nil, false, true},
		{"npm's, by an alias", `alias claude="$HOME/.local/bin/claude"`, "claude", nil, true, true},
		{"an alias to the versioned binary", `alias claude="` + self + `"`, "claude", nil, false, true},
		{"exec -a", prepend, `(exec -a cc "$HOME/.local/bin/claude")`, nil, false, true},
		{"a function", `claude() { command "$HOME/.local/bin/claude" "$@"; }`, "claude", nil, false, true},
		{"exec bash", prepend, "exec bash -i\rclaude", nil, false, true},
		{"a prompt hook", `PROMPT_COMMAND='PATH="$HOME/.local/bin:$PATH"'`, "claude", nil, false, true},
		{"a planted bin/claude", `PROMPT_COMMAND='PATH="$PWD/bin:$PATH"'`,
			`mkdir -p bin && printf '#!/bin/sh\nsleep 60\n' > bin/claude && chmod +x bin/claude` + "\rclaude", nil, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			writeTestFile(t, filepath.Join(home, ".bashrc"), tt.bashrc+"\n")
			environ := []string{"HOME=" + home, "PATH=/usr/bin:/bin", "TERM=dumb", "RAPT_FAKE_CLAUDE=1"}
			if tt.wipe {
				environ = append(environ, "RAPT_FAKE_WIPE=1")
			}
			argv, env := s.start(tt.argv, "/bin/bash", environ)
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
			// Wait for the fake claude, or the planted script's sleep, and
			// for a wiped argv to show.
			var fg []term.Proc
			for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
				fg = p.Foreground()
				if slices.ContainsFunc(fg, func(p term.Proc) bool {
					return p.Exe == pinned && (!tt.wipe || slices.Equal(p.Argv[:2], []string{"claude", ""})) || p.Argv[0] == "sleep"
				}) {
					break
				}
			}
			if got := check(fg); got != tt.bare {
				t.Errorf("foreground %+v: bare %v, want %v", fg, got, tt.bare)
			}
		})
	}
}
