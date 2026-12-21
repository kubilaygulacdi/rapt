package cli

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/integration"
)

func TestPaneArgv(t *testing.T) {
	const exe, settings = "/opt/rapt/bin/rapt", `{"sandbox":{"enabled":true}}`
	mcp := `--mcp-config={"mcpServers":{"rapt":{"command":"/opt/rapt/bin/rapt","args":["mcp","--pane"]}}}`
	if flags, want := claudeFlags(exe, settings), []string{mcp, "--settings=" + wakeSettings(exe, settings)}; !slices.Equal(flags, want) {
		t.Errorf("flags %q, want %q", flags, want)
	}
	if got := claudeFlags(exe, ""); !slices.Equal(got, []string{mcp, "--settings=" + wakeSettings(exe, "")}) {
		t.Errorf("flags without settings %q", got)
	}
	const shim = "/data/shim/1/claude"
	tests := []struct {
		name       string
		args, want []string
	}{
		{"the shell by default", nil, nil},
		{"another command", []string{"bash", "-l"}, []string{"bash", "-l"}},
		{"claude, through the shim", []string{"/usr/local/bin/claude", "--model", "x"}, []string{shim, "--model", "x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := paneArgv(tt.args, shim); !slices.Equal(got, tt.want) {
				t.Errorf("argv %q, want %q", got, tt.want)
			}
		})
	}
	if got := paneArgv([]string{"claude", "-c"}, ""); !slices.Equal(got, []string{"claude", "-c"}) {
		t.Errorf("claude without a shim claude: %q", got)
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
	if s := cfg.MCPServers["rapt"]; len(cfg.MCPServers) != 1 || s.Command != exe || !slices.Equal(s.Args, []string{"mcp", "--pane"}) {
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
		{[]string{"help", "ui"}, exitOK, "RAPT_PANE", ""},
		{[]string{"help", "ui"}, exitOK, "ctrl+p |", ""},
		{[]string{"help", "ui"}, exitOK, "never send", ""},
		{[]string{"help", "ui"}, exitOK, "--notify", ""},
		{[]string{"ui", "--notify=loud"}, exitUsage, "", `--notify is on or off, not "loud"`},
		{[]string{"ui", "--notify=off"}, exitError, "", "needs an interactive terminal"},
	}
	for _, tt := range tests {
		code, stdout, stderr := run(t, nil, tt.args...)
		if code != tt.wantCode || !strings.Contains(stdout, tt.wantStdout) || !strings.Contains(stderr, tt.wantStderr) {
			t.Errorf("rapt %v: code %d, stdout %q, stderr %q", tt.args, code, stdout, stderr)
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
	bin := filepath.Join(dir, "rapt")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/kubilaygulacdi/rapt/cmd/rapt").CombinedOutput(); err != nil {
		t.Fatalf("build rapt: %v\n%s", err, out)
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
	// sh reports rapt's exit status: tmux's #{pane_dead_status} sometimes
	// misses it.
	tmux("new-session", "-d", "-s", "ui", "-x", "100", "-y", "24", "sh", "-c", `"$@"; echo "rapt exited $?"; exec sleep 60`,
		"sh", "env", "PS1=$ ", "HOME="+dir, "RAPT_HOME="+dir, bin, "ui", "--cwd", dir, "--", "bash", "--norc", "--noprofile")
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
	wait("the hint in the sidebar", func(l []string) bool { return strings.Contains(strings.Join(l, "\n"), "│join a hub: rapt hub join") })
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
	wait("rapt exit 0", func(l []string) bool { return slices.Contains(l, "rapt exited 0") })
}

// TestUISettings (integration-003, -004): each Claude pane gets rapt's rules
// with --settings, parsed back here, and starts even where the sandbox
// can't run. The status bar says nothing of the sandbox, only, in one
// line, that rapt's deny rules don't fully hold.
func TestUISettings(t *testing.T) {
	// Use the physical directory so a symlinked TMPDIR (macOS /var)
	// doesn't add a second set of paths to the sandbox rules.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := integration.Claude{Scope: "project", Home: filepath.Join(dir, ".claude"), HomeDir: dir, Root: dir, Cwd: dir, GOOS: "linux",
		Rapt: config.Paths{Config: filepath.Join(dir, "config"), Data: filepath.Join(dir, "data")}, Exe: "/opt/rapt/bin/rapt",
		Look: func(string) error { return nil }, Probe: func() error { return nil }}
	argv := claudeFlags(c.Exe, c.Session())
	i := slices.IndexFunc(argv, func(a string) bool { return strings.HasPrefix(a, "--settings=") })
	var s struct {
		Permissions struct{ Deny []string }
		Sandbox     struct {
			Enabled, AllowUnsandboxedCommands, FailIfUnavailable *bool
			Filesystem                                           struct{ DenyRead, DenyWrite []string }
		}
	}
	if i < 0 || json.Unmarshal([]byte(strings.TrimPrefix(argv[i], "--settings=")), &s) != nil {
		t.Fatalf("argv %q has no --settings JSON", argv)
	}
	sb := s.Sandbox
	if sb.Enabled == nil || !*sb.Enabled || sb.AllowUnsandboxedCommands == nil || *sb.AllowUnsandboxedCommands || sb.FailIfUnavailable != nil ||
		!slices.Contains(s.Permissions.Deny, "Read(/"+c.Rapt.Config+"/**)") || !slices.Contains(s.Permissions.Deny, "Edit(/"+c.Exe+")") ||
		!slices.Equal(sb.Filesystem.DenyRead, []string{c.Rapt.Config, c.Rapt.Data}) || !slices.Contains(sb.Filesystem.DenyWrite, c.Exe) {
		t.Errorf("--settings: %+v", s)
	}
	if w := uiWarning(c); w != "" {
		t.Errorf("a working sandbox warns %q", w)
	}
	c.Probe = func() error { return errors.New("bwrap: setting up uid map: Permission denied") }
	if w := uiWarning(c); w != "" {
		t.Errorf("a failed probe warns %q", w)
	}
	if again := claudeFlags(c.Exe, c.Session()); !slices.Equal(again, argv) {
		t.Errorf("with the sandbox unavailable the pane runs %q, want Claude as before", again)
	}
	win := c
	win.GOOS, win.Exe = "windows", `C:\rapt\rapt.exe`
	win.Rapt = config.Paths{Config: `C:\rapt\config`, Data: `C:\rapt\data`}
	if w := uiWarning(win); w != "" {
		t.Errorf("Windows warns %q", w)
	}
	c.Probe = func() error { return nil }
	writeTestFile(t, filepath.Join(dir, ".claude", "settings.json"), `{"sandbox": {"filesystem": {"allowRead": ["`+c.Rapt.Config+`"]}}}`)
	if w := uiWarning(c); w != "" {
		t.Errorf("settings that weaken the sandbox warn %q", w)
	}
	for _, f := range []string{"{", `{"allowManagedPermissionRulesOnly": true}`} { // rapt can't tell; the rules don't apply
		m := c
		m.Managed = filepath.Join(dir, "managed")
		writeTestFile(t, filepath.Join(m.Managed, "managed-settings.json"), f)
		if w := uiWarning(m); w != "rapt's rules don't fully hold here: reduced protection — see 'rapt integration status'" {
			t.Errorf("managed %s warns %q", f, w)
		}
	}
	bad := c
	bad.Rapt.Data = filepath.Join(dir, "da*ta")
	if w := uiWarning(bad); w != integration.Weakened {
		t.Errorf("a path the rules miss warns %q", w)
	}
}

func writeTestFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestBareRapt: 'rapt' alone opens the workspace only when stdin and stdout
// are both the terminal; otherwise it prints the usage as before.
func TestBareRapt(t *testing.T) {
	yes, no := func() bool { return true }, func() bool { return false }
	tests := []struct {
		name       string
		in, out    func() bool
		wantCode   int
		wantStderr string
	}{
		{"no terminal", nil, nil, exitUsage, "Usage: rapt <command>"},
		{"stdout piped", yes, no, exitUsage, "Usage: rapt <command>"},
		{"stdin piped", no, yes, exitUsage, "Usage: rapt <command>"},
		// ui runs, and finds no real terminal on a test's Stdin.
		{"a terminal", yes, yes, exitError, "rapt ui: needs an interactive terminal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut strings.Builder
			code := Run(t.Context(), nil, Env{Stdout: &out, Stderr: &errOut, Getenv: func(string) string { return "" }, IsTerminal: tt.in, OutIsTerminal: tt.out})
			if code != tt.wantCode || !strings.Contains(errOut.String(), tt.wantStderr) || out.Len() > 0 {
				t.Errorf("code %d, stdout %q, stderr %q", code, out.String(), errOut.String())
			}
		})
	}
}

// TestPaneClaude (review L4): the panes' shim runs no claude the agent
// could replace, one in the repo, a temp directory, /dev/shm or
// $XDG_RUNTIME_DIR, and says why; also when rapt ui has no Claude setup,
// and when there is no claude.
func TestPaneClaude(t *testing.T) {
	tmp := t.TempDir()
	repo, temp, home, run := filepath.Join(tmp, "repo"), filepath.Join(tmp, "tmp"), filepath.Join(tmp, "home"), filepath.Join(tmp, "run")
	c := integration.Claude{Root: repo, Cwd: filepath.Join(repo, "web"), Temp: []string{temp}}
	getenv := func(k string) string { return map[string]string{"XDG_RUNTIME_DIR": run}[k] }
	oldTemp := tempDirs
	tempDirs = func() []string { return []string{temp} } // t.TempDir is in the real one
	t.Cleanup(func() { tempDirs = oldTemp })
	tests := []struct {
		name, dir string
		c         integration.Claude
		ok        bool
	}{
		{"installed", filepath.Join(home, ".local", "bin"), c, true},
		{"in the repo", filepath.Join(repo, "node_modules", ".bin"), c, false},
		{"in a temp directory", filepath.Join(temp, "x"), c, false},
		{"in XDG_RUNTIME_DIR", filepath.Join(run, "x"), c, false},
		{"no Claude setup, in the working directory", filepath.Join(repo, "bin"), integration.Claude{}, false},
		{"no Claude setup, installed", filepath.Join(home, "bin"), integration.Claude{}, true},
		{"no Claude setup, in a temp directory", filepath.Join(temp, "y"), integration.Claude{}, false},
	}
	if shm, err := os.MkdirTemp("/dev/shm", "rapt-test-"); err == nil {
		t.Cleanup(func() { _ = os.RemoveAll(shm) })
		tests = append(tests, struct {
			name, dir string
			c         integration.Claude
			ok        bool
		}{"in /dev/shm", shm, c, false})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := fakeClaude(t, tt.dir, "claude")
			real, why := paneClaude("linux", tt.c, repo, tt.dir+":/usr/bin", getenv)
			if tt.ok && (real != p || why != "") || !tt.ok && (real != "" || !strings.Contains(why, p) || !strings.Contains(why, "could replace it")) {
				t.Errorf("paneClaude: %q, %q", real, why)
			}
		})
	}
	// A symlink the agent could swap, on the way to a binary out of its
	// reach: the shim execs the link, so it is refused too.
	bin := fakeClaude(t, filepath.Join(home, ".local", "share", "claude"), "claude")
	for name, link := range map[string]string{
		"a link in the repo":         filepath.Join(repo, ".venv", "bin", "claude"),
		"a link in a temp directory": filepath.Join(temp, "bin", "claude"),
	} {
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(bin, link); err != nil {
			t.Skip("no symlinks here:", err)
		}
		if real, why := paneClaude("linux", c, repo, filepath.Dir(link)+":/usr/bin", getenv); real != "" || !strings.Contains(why, "could replace it") {
			t.Errorf("%s: %q, %q", name, real, why)
		}
	}
	// A link outside, to one in the repo that leads out again.
	inner := filepath.Join(repo, "tools", "claude")
	outer := filepath.Join(home, "bin2", "claude")
	for _, d := range []string{filepath.Dir(inner), filepath.Dir(outer)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if os.Symlink(bin, inner) != nil || os.Symlink(inner, outer) != nil {
		t.Fatal("symlink")
	}
	if real, why := paneClaude("linux", c, repo, filepath.Dir(outer)+":/usr/bin", getenv); real != "" || !strings.Contains(why, inner) {
		t.Errorf("a chain through the repo: %q, %q", real, why)
	}
	// Installed: a link in ~/.local/bin to the versions directory.
	local := filepath.Join(home, "lb", "claude")
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil || os.Symlink(bin, local) != nil {
		t.Fatal("symlink")
	}
	if real, why := paneClaude("linux", c, repo, filepath.Dir(local)+":/usr/bin", getenv); real != local || why != "" {
		t.Errorf("an installed link: %q, %q", real, why)
	}
	// W7: no claude at all says so too, as does npm's claude.cmd on Windows.
	if real, why := paneClaude("linux", c, repo, filepath.Join(tmp, "none"), getenv); real != "" || !strings.HasPrefix(why, "no claude on PATH") {
		t.Errorf("without claude: %q, %q", real, why)
	}
	writeTestFile(t, filepath.Join(home, "npm", "claude.cmd"), "")
	if real, why := paneClaude("windows", c, repo, filepath.Join(home, "npm"), getenv); real != "" || why != integration.NoCmd {
		t.Errorf("npm's claude.cmd on Windows: %q, %q", real, why)
	}
}

// TestClipboard: the first clipboard tool on PATH that takes the text gets
// it on stdin; one that fails passes it on; none at all is fine.
func TestClipboard(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses its clipboard API: TestClipboardWindows")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	for name, body := range map[string]string{"wl-copy": "exit 1", "xclip": `{ echo "$0 $*"; /bin/cat; } > ` + out, "pbcopy": "echo pbcopy > " + out} {
		writeTestFile(t, filepath.Join(dir, "bin", name), "#!/bin/sh\n"+body+"\n")
		if err := os.Chmod(filepath.Join(dir, "bin", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := func(path string) Env {
		return Env{Getenv: func(k string) string { return map[string]string{"PATH": path}[k] }, Environ: func() []string { return []string{"PATH=" + path} }}
	}
	clipboard(env(filepath.Join(dir, "bin")))("two\nlines")
	if b, err := os.ReadFile(out); err != nil || string(b) != filepath.Join(dir, "bin", "xclip")+" -selection clipboard\ntwo\nlines" {
		t.Errorf("the tool got %q (%v)", b, err)
	}
	clipboard(env(filepath.Join(dir, "none")))("text")
}

// TestClaudeGuard: a pane's agent may write no .claude where rapt ui
// starts: the start directories' (created first on Linux, where the
// sandbox denies only what exists), each one below the repo's top, and any
// below it not there yet.
func TestClaudeGuard(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		root := t.TempDir()
		web := filepath.Join(root, "web")
		writeTestFile(t, filepath.Join(root, "docs", ".claude", "skills", "x", "SKILL.md"), "")
		writeTestFile(t, filepath.Join(web, "main.go"), "")
		got := claudeGuard(goos, root, []string{root, web})
		want := []string{filepath.Join(root, ".claude"), filepath.Join(web, ".claude"), filepath.Join(root, "**", ".claude"), filepath.Join(root, "docs", ".claude")}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", goos, got, want)
		}
		_, err := os.Stat(filepath.Join(web, ".claude"))
		if made := err == nil; made != (goos == "linux") {
			t.Errorf("%s: web/.claude made %v", goos, made)
		}
	}
}

// countWalks counts the guard's walks (claudeGuard's nestedClaude) for the
// test: each root walked, in turn.
func countWalks(t *testing.T) *[]string {
	t.Helper()
	var walks []string
	var mu sync.Mutex
	old := nestedClaude
	nestedClaude = func(root string) ([]string, bool) {
		mu.Lock()
		walks = append(walks, root)
		mu.Unlock()
		return old(root)
	}
	t.Cleanup(func() { nestedClaude = old })
	return &walks
}

// TestUIRules: rapt ui walks for the guard on .claude only where its
// shim runs a claude, and, on Linux and macOS, not before its first frame:
// the flags come later, with the guard. Refused (a claude the agent in the
// home folder could replace), without rapt's rules, or on Windows, nothing
// walks and nothing is made.
func TestUIRules(t *testing.T) {
	tmp := realTempDir(t)
	home, repo, temp := filepath.Join(tmp, "home"), filepath.Join(tmp, "src", "core-api"), filepath.Join(tmp, "tmp")
	oldTemp := tempDirs
	tempDirs = func() []string { return []string{temp} } // t.TempDir is in the real one
	t.Cleanup(func() { tempDirs = oldTemp })
	bin := filepath.Join(home, ".local", "bin")
	real := fakeClaude(t, bin, "real")
	writeTestFile(t, filepath.Join(bin, "claude.exe"), "")
	writeTestFile(t, filepath.Join(repo, "docs", ".claude", "settings.json"), "{}")
	getenv := func(k string) string { return map[string]string{"PATH": bin, "PATHEXT": ".EXE"}[k] }
	const exe = "/opt/rapt/rapt"
	at := func(goos, dir string) integration.Claude {
		return integration.Claude{Scope: "project", GOOS: goos, Root: dir, Cwd: dir, Temp: []string{temp}, Exe: exe,
			Rapt: config.Paths{Config: filepath.Join(home, ".config", "rapt"), Data: filepath.Join(home, ".local", "share", "rapt")}}
	}
	plain := claudeFlags(exe, "")
	// The cases for Linux and macOS find the fake claude by its exec bits,
	// which a Windows host doesn't keep; Windows' claude.exe needs none.
	unix := runtime.GOOS != "windows"
	for _, tt := range []struct {
		name, goos, cwd string
		c               integration.Claude
		cerr            error
		real            string
		ruled           bool // flags with rapt's rules (Session), at once
	}{
		{"refused in the home folder", "linux", home, at("linux", home), nil, "", false},
		{"refused on macOS", "darwin", home, at("darwin", home), nil, "", false},
		{"without rapt's rules", "linux", repo, integration.Claude{}, errors.New("no home"), real, false},
		{"Windows, without rapt's rules", "windows", repo, integration.Claude{}, errors.New("no home"), filepath.Join(bin, "claude.exe"), false},
		{"Windows, no sandbox for a guard", "windows", repo, at("windows", repo), nil, filepath.Join(bin, "claude.exe"), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.goos != "windows" && !unix {
				t.Skip("no exec bits for the fake claude on a Windows host")
			}
			walks := countWalks(t)
			got, why, flags, later := uiRules(tt.goos, tt.c, tt.cerr, tt.cwd, exe, getenv)
			want := plain
			if tt.ruled {
				want = claudeFlags(exe, tt.c.Session())
			}
			if got != tt.real || (got == "") != (why != "") || later != nil || !slices.Equal(flags, want) {
				t.Errorf("real %q (%s), later %v, flags %q", got, why, later != nil, flags)
			}
			if _, err := os.Stat(filepath.Join(tt.cwd, ".claude")); len(*walks) != 0 || !os.IsNotExist(err) {
				t.Errorf("walked %q, .claude made (%v)", *walks, err)
			}
		})
	}
	if !unix {
		return // the accepted cases below need the fake claude's exec bits
	}
	sleep := filepath.Join(tmp, "system", "sleep") // the host's may be missing (NixOS)
	writeTestFile(t, sleep, "#!/bin/sh\n")
	if err := os.Chmod(sleep, 0o755); err != nil {
		t.Fatal(err)
	}
	withSleep(t, sleep)
	for _, goos := range []string{"linux", "darwin"} {
		walks := countWalks(t)
		got, why, flags, later := uiRules(goos, at(goos, repo), nil, repo, exe, getenv)
		if got != real || why != "" || flags != nil || later == nil || len(*walks) != 0 {
			t.Fatalf("%s: real %q (%s), flags %q, later %v, walked %q before the first frame", goos, got, why, flags, later != nil, *walks)
		}
		flags = later()
		if !slices.Equal(*walks, []string{repo}) || len(flags) != 2 {
			t.Fatalf("%s: walked %q, flags %q", goos, *walks, flags)
		}
		c := at(goos, repo)
		c.Guard = claudeGuard(goos, repo, []string{repo})
		if !slices.Equal(flags, claudeFlags(exe, c.Session())) || !strings.Contains(flags[1], jsonText(filepath.Join(repo, "docs", ".claude"))) ||
			!strings.Contains(flags[1], jsonText(filepath.Join(repo, "**", ".claude"))) {
			t.Errorf("%s: flags without the guard: %q", goos, flags[1])
		}
		_ = os.Remove(filepath.Join(repo, ".claude")) // Linux's, for darwin's run
	}
	// No system sleep, nor one only others could have planted (writable by
	// group or other): nothing the waiting claude could wait with, so the
	// flags come at once, with the guard, walked before the first frame.
	if err := os.Chmod(sleep, 0o777); err != nil {
		t.Fatal(err)
	}
	for _, paths := range [][]string{{filepath.Join(tmp, "none")}, {sleep}} {
		withSleep(t, paths...)
		walks := countWalks(t)
		got, why, flags, later := uiRules("linux", at("linux", repo), nil, repo, exe, getenv)
		c := at("linux", repo)
		c.Guard = claudeGuard("linux", repo, []string{repo})
		if got != real || why != "" || later != nil || !slices.Equal(*walks, []string{repo, repo}) || !slices.Equal(flags, claudeFlags(exe, c.Session())) {
			t.Errorf("sleep %q: real %q (%s), later %v, walked %q, flags %q", paths, got, why, later != nil, *walks, flags)
		}
	}
}

// withSleep makes paths where the test's shims look for the system's
// sleep (sleepPaths).
func withSleep(t *testing.T, paths ...string) {
	t.Helper()
	old := sleepPaths
	sleepPaths = paths
	t.Cleanup(func() { sleepPaths = old })
}

// jsonText is s as a JSON string holds it, without the quotes.
func jsonText(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}
