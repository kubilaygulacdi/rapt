package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/integration"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// fakeClaude writes an executable claude into dir that prints its name and
// each argument on a line.
func fakeClaude(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, "claude")
	writeTestFile(t, p, "#!/bin/sh\necho "+name+"\nfor a; do printf '%s\\n' \"$a\"; done\n")
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// locked reports whether a workspace holds the shim dir's lock.
func locked(t *testing.T, dir string) bool {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, ".lock"))
	if err != nil {
		t.Fatalf("open the lock: %v", err)
	}
	defer f.Close()
	return safefs.Lock(f, safefs.LockEx|safefs.LockNB) != nil
}

func TestShim(t *testing.T) {
	tmp := t.TempDir()
	real, decoy := filepath.Join(tmp, "bin"), filepath.Join(tmp, "outer")
	fakeClaude(t, real, "real")
	// A shim of an outer rapt, first on PATH: rapt in a rapt pane.
	writeTestFile(t, filepath.Join(decoy, "claude"), shimMark+"outer\nexec false\n")
	if err := os.Chmod(filepath.Join(decoy, "claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A relative PATH entry with a claude, which would be the pane's cwd.
	t.Chdir(tmp)
	fakeClaude(t, filepath.Join(tmp, "rel"), "relative")
	if got := realOn(t, strings.Join([]string{"rel", decoy, filepath.Join(tmp, "none"), real}, ":")); got != filepath.Join(real, "claude") {
		t.Errorf("realClaude: %s", got)
	}
	data := filepath.Join(tmp, "data")
	flags := []string{`--mcp-config={"a":"it's"}`, "--settings={}"}
	s, err := newShim(runtime.GOOS, data, os.Getuid(), "", filepath.Join(real, "claude"), flags)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(s.dir) != filepath.Join(data, "shim") || filepath.Base(s.dir) != s.token || !tokenRe.MatchString(s.token) || !locked(t, s.dir) {
		t.Errorf("shim dir %s, locked %v", s.dir, locked(t, s.dir))
	}
	for _, p := range []string{filepath.Join(data, "shim"), s.dir, filepath.Join(s.dir, "claude"), filepath.Join(s.dir, "bashrc"), filepath.Join(s.dir, "zsh", ".zshenv")} {
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, want 0700", p, err)
		}
	}
	script, _ := os.ReadFile(filepath.Join(s.dir, "claude"))
	if other, _ := newShim(runtime.GOOS, data, os.Getuid(), "", "", nil); len(s.token) < 20 || other.token == s.token ||
		!strings.Contains(string(script), "\nexport RAPT_SHIM="+shQuote(s.token)+"\nexec ") || s.claude() != filepath.Join(s.dir, "claude") || other.claude() != "" {
		t.Errorf("token %q (another shim's %q), claude %q; script:\n%s", s.token, other.token, s.claude(), script)
	}
	out, err := exec.Command(filepath.Join(s.dir, "claude"), "-p", "two words").CombinedOutput()
	want := strings.Join(append(append([]string{"real"}, flags...), "-p", "two words"), "\n") + "\n"
	if err != nil || string(out) != want {
		t.Errorf("the shim ran %q (%v), want %q", out, err, want)
	}

	s.remove()
	if _, err := os.Stat(s.dir); !os.IsNotExist(err) {
		t.Errorf("after remove: %v", err)
	}
	none, err := newShim(runtime.GOOS, data, os.Getuid(), "", "", flags)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(none.dir, "claude")); !os.IsNotExist(err) {
		t.Errorf("a shim without a real claude has one: %v", err)
	}
}

// TestShimQuoting (review): directories and flags full of shell
// metacharacters reach the real claude as they are, and nothing runs.
func TestShimQuoting(t *testing.T) {
	tmp := t.TempDir()
	weird := "a'b\"$(touch PWNED)`touch PWNED2`$HOME\n e\\f"
	realDir := filepath.Join(tmp, "bin"+weird)
	fakeClaude(t, realDir, "real")
	flags := []string{`--mcp-config={"x":"` + weird + `"}`, "--settings=" + weird}
	t.Chdir(tmp)
	s, err := newShim(runtime.GOOS, filepath.Join(tmp, "data"+weird), os.Getuid(), "", realOn(t, realDir), flags)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(filepath.Join(s.dir, "claude"), "x").CombinedOutput()
	if want := strings.Join(append(append([]string{"real"}, flags...), "x"), "\n") + "\n"; err != nil || string(out) != want {
		t.Errorf("shim claude: %q (%v), want %q", out, err, want)
	}
	argv, env := s.start(nil, "/bin/bash", []string{"HOME=" + tmp, "PATH=/usr/bin:/bin", "TERM=dumb"})
	cmd := exec.Command(argv[0], append(argv[1:], "-i")...)
	cmd.Env, cmd.Dir, cmd.Stdin = env, tmp, strings.NewReader(`printf '<%s>' "$PATH"`+"\nexit\n")
	got, _ := cmd.Output()
	if !strings.Contains(string(got), "<"+s.dir+":") || !strings.HasSuffix(strings.TrimSpace(string(got)), ":/usr/bin:/bin>") {
		t.Errorf("bash's PATH: %q", got)
	}
	for _, f := range []string{"PWNED", "PWNED2"} {
		if _, err := os.Stat(filepath.Join(tmp, f)); err == nil {
			t.Errorf("%s was created", f)
		}
	}
}

// TestShimBase (review): the shim's base must be a private directory of
// the person's, not a symlink, under a data directory others can't write.
func TestShimBase(t *testing.T) {
	uid := os.Getuid()
	tmp := t.TempDir()
	mkdir := func(p string, mode os.FileMode) string {
		t.Helper()
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	victim := mkdir(filepath.Join(tmp, "victim"), 0o700)
	for _, n := range []string{"4194999.backup", "4195000", "keep"} {
		writeTestFile(t, filepath.Join(victim, n, ".lock"), "")
	}
	linked := mkdir(filepath.Join(tmp, "linked"), 0o700)
	if err := os.Symlink(victim, filepath.Join(linked, "shim")); err != nil {
		t.Fatal(err)
	}
	open := mkdir(filepath.Join(tmp, "open"), 0o700)
	mkdir(filepath.Join(open, "shim"), 0o777)
	shared := mkdir(filepath.Join(tmp, "shared"), 0o770)
	if err := os.Symlink(mkdir(filepath.Join(tmp, "real-data"), 0o700), filepath.Join(tmp, "data-link")); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, data string
		uid        int
		ok         bool
	}{
		{"a symlinked base", linked, uid, false},
		{"a base others can write", open, uid, false},
		{"a data directory others can write", shared, uid, false},
		{"another person's", mkdir(filepath.Join(tmp, "theirs"), 0o700), uid + 1, false},
		{"a symlinked data directory", filepath.Join(tmp, "data-link"), uid, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if s, err := newShim(runtime.GOOS, tt.data, tt.uid, "", "", nil); (err == nil) != tt.ok {
				t.Errorf("newShim: %v", err)
			} else if s != nil {
				s.remove()
			}
		})
	}
	if ents, _ := os.ReadDir(victim); len(ents) != 3 {
		t.Errorf("the symlink's target lost entries: %v", ents)
	}
}

// TestShimSweep: a start removes the shims of crashed workspaces (lock
// free) and nothing else: not one in use, whatever its name (another host
// or PID namespace), nor one without a lock file, another person's or a
// symlink.
func TestShimSweep(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	live, err := newShim(runtime.GOOS, data, os.Getuid(), "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(data, "shim", "4194000.123") // a pid not visible here
	if err := os.Rename(live.dir, foreign); err != nil {
		t.Fatal(err)
	}
	crashed, err := newShim(runtime.GOOS, data, os.Getuid(), "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	crashed.lock.Close() // its process died
	unlocked, old := filepath.Join(data, "shim", "starting"), filepath.Join(data, "shim", "old")
	for _, d := range []string{unlocked, old} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	day := time.Now().Add(-unlockedFor - time.Hour) // an old shim without a lock
	if err := os.Chtimes(old, day, day); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(foreign, filepath.Join(data, "shim", "link")); err != nil {
		t.Fatal(err)
	}
	sweep(filepath.Join(data, "shim"), os.Getuid()+1)
	if _, err := os.Stat(crashed.dir); err != nil {
		t.Errorf("sweep removed another person's shim: %v", err)
	}
	if _, err := newShim(runtime.GOOS, data, os.Getuid(), "", "", nil); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{crashed.dir, old} {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", d, err)
		}
	}
	for _, p := range []string{foreign, unlocked, filepath.Join(data, "shim", "link")} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("sweep removed %s: %v", p, err)
		}
	}
	if !locked(t, foreign) {
		t.Error("the live shim lost its lock")
	}
	runtime.KeepAlive(live) // its open lock file is the lock: unreachable, it could be closed
}

func TestShimStart(t *testing.T) {
	s := &shim{dir: "/data/shim/1.2", token: "T0KEN"}
	environ := []string{"HOME=/home/ada", "PATH=/usr/bin:/bin", "ZDOTDIR=/home/ada/.config/zsh"}
	path := []string{"PATH=/data/shim/1.2:/usr/bin:/bin"}
	zsh := []string{"RAPT_ZDOTDIR=/home/ada/.config/zsh", "ZDOTDIR=/data/shim/1.2/zsh", "PATH=/data/shim/1.2:/usr/bin:/bin"}
	tests := []struct {
		name    string
		args    []string
		sh      string
		environ []string
		argv    []string
		add     []string
	}{
		{"bash", nil, "/bin/bash", environ, []string{"/bin/bash", "--rcfile", "/data/shim/1.2/bashrc"}, path},
		{"zsh", nil, "/usr/bin/zsh", environ, []string{"/usr/bin/zsh"}, zsh},
		{"fish", nil, "/usr/bin/fish", environ, []string{"/usr/bin/fish", "--init-command", "set -gx PATH '/data/shim/1.2' $PATH"}, path},
		{"another shell", nil, "/bin/sh", environ, []string{"/bin/sh"}, path},
		{"a command", []string{"zsh", "-f"}, "/bin/bash", environ, []string{"zsh", "-f"}, path},
		{"just a shell", []string{"/usr/bin/zsh"}, "/bin/bash", environ, []string{"/usr/bin/zsh"}, zsh},
		{"just bash", []string{"bash"}, "/bin/sh", environ, []string{"bash", "--rcfile", "/data/shim/1.2/bashrc"}, path},
		{"just another command", []string{"/bin/sh"}, "/bin/bash", environ, []string{"/bin/sh"}, path},
		{"no PATH", nil, "/bin/sh", []string{"HOME=/home/ada"}, []string{"/bin/sh"}, []string{"PATH=/data/shim/1.2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			argv, env := s.start(tt.args, tt.sh, tt.environ)
			if slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "RAPT_SHIM=") }) {
				t.Errorf("the pane's own environment has the shim's marker: %q", env)
			}
			want := slices.DeleteFunc(slices.Clone(tt.environ), func(kv string) bool { // one entry per name
				return slices.ContainsFunc(tt.add, func(a string) bool { return strings.HasPrefix(kv, a[:strings.Index(a, "=")+1]) })
			})
			if !slices.Equal(argv, tt.argv) || !slices.Equal(env, append(want, tt.add...)) {
				t.Errorf("start: %q %q, want %q and %q set", argv, env, tt.argv, tt.add)
			}
		})
	}
	if q := fishQuote(`/a b/it's\x`); q != `'/a b/it\'s\\x'` {
		t.Errorf("fishQuote: %s", q)
	}
}

// TestShimShells starts each shell installed here as a pane does, with a
// HOME whose startup files put another claude first on PATH, types into it,
// and checks that claude is the shim's and runs the real one with rapt's
// flags, and that zsh ran the person's own files with their ZDOTDIR.
func TestShimShells(t *testing.T) {
	const prepend = `export PATH="$HOME/.local/bin:$PATH"` + "\n"
	const zdot = `print -r -- "zdotdir=${ZDOTDIR#$HOME} rc=$RC rapt=${RAPT_ZDOTDIR-unset} env=$ZSHENV"`
	tests := []struct {
		name, sh string
		files    map[string]string
		env      string // ZDOTDIR, in HOME
		cmd      string // after the claude checks
		want     string // its line
	}{
		{"bash", "bash", map[string]string{".bashrc": prepend}, "", "", ""},
		{"zsh", "zsh", map[string]string{".zshenv": "ZSHENV=1\n", ".zshrc": "RC=$ZDOTDIR\n" + prepend}, "", zdot, "zdotdir= rc= rapt=unset env=1"},
		{"zsh, .zshenv sets ZDOTDIR", "zsh", map[string]string{".zshenv": "ZDOTDIR=$HOME/.config/zsh\n", ".config/zsh/.zshrc": "RC=${ZDOTDIR#$HOME}\n" + prepend}, "", zdot,
			"zdotdir=/.config/zsh rc=/.config/zsh rapt=unset env="},
		{"zsh, ZDOTDIR set", "zsh", map[string]string{"z/.zshenv": "ZSHENV=z\n", "z/.zshrc": "RC=${ZDOTDIR#$HOME}\n" + prepend}, "z", zdot, "zdotdir=/z rc=/z rapt=unset env=z"},
		{"fish", "fish", map[string]string{".config/fish/config.fish": "set -gx PATH $HOME/.local/bin $PATH\n"}, "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sh, err := exec.LookPath(tt.sh)
			if err != nil {
				t.Skipf("%s is not installed", tt.sh)
			}
			home := t.TempDir()
			fakeClaude(t, filepath.Join(home, ".local", "bin"), "decoy")
			for name, text := range tt.files {
				writeTestFile(t, filepath.Join(home, name), text)
			}
			fakeClaude(t, filepath.Join(home, "real"), "real")
			path := filepath.Join(home, "real") + ":/usr/bin:/bin"
			s, err := newShim(runtime.GOOS, filepath.Join(home, "data"), os.Getuid(), "", realOn(t, path), []string{"--settings={}"})
			if err != nil {
				t.Fatal(err)
			}
			environ := []string{"HOME=" + home, "PATH=" + path, "TERM=dumb"}
			if tt.env != "" {
				environ = append(environ, "ZDOTDIR="+filepath.Join(home, tt.env))
			}
			argv, env := s.start(nil, sh, environ)
			// Typed at the prompt, as in a pane: zsh puts the shim first
			// before its first prompt.
			script := "command -v claude; claude x\n" + tt.cmd + "\nexit\n"
			argv = append(argv, "-i")
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Env, cmd.Dir, cmd.Stdin = env, home, strings.NewReader(script)
			if tt.sh == "fish" { // fish reads no commands from a pipe in -i
				cmd.Args, cmd.Stdin = append(cmd.Args, "-c", script), nil
			}
			out, err := cmd.Output()
			want := filepath.Join(s.dir, "claude") + "\nreal\n--settings={}\nx\n"
			if tt.want != "" {
				want += tt.want + "\n"
			}
			if err != nil || !strings.Contains(string(out), want) {
				t.Errorf("%q (%v), want it to hold %q", out, err, want)
			}
		})
	}
}

// realOn is realClaude on this OS, which must not refuse what it finds.
func realOn(t *testing.T, path string) string {
	t.Helper()
	p, err := realClaude(runtime.GOOS, path, "")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestShimStartGOOS: on Windows Git Bash, PowerShell and cmd, named in any
// case, with or without .exe, start through the shim's startup code, each
// with the shim dir quoted for it; PATH is set once (Windows spells it
// Path), with ; between. Linux keeps its shells: pwsh runs as it is.
func TestShimStartGOOS(t *testing.T) {
	const dir = `C:\Users\Ada O'Hara (work)\AppData\Local\rapt\data\shim\1&2^3`
	win := &shim{dir: dir, goos: "windows"}
	environ := []string{`Path=C:\Windows\system32`, `USERPROFILE=C:\Users\ada`}
	ps := []string{"-NoExit", "-Command", `$env:PATH = 'C:\Users\Ada O''Hara (work)\AppData\Local\rapt\data\shim\1&2^3;' + $env:PATH`}
	cmd := []string{"/K", `set PATH=C:\Users\Ada O'Hara ^(work^)\AppData\Local\rapt\data\shim\1^&2^^3;%PATH%`}
	tests := []struct {
		name string
		s    *shim
		args []string
		sh   string
		want []string // after the shell
	}{
		{"pwsh", win, nil, `C:\Program Files\PowerShell\7\pwsh.exe`, ps},
		{"Windows PowerShell, in capitals", win, nil, `C:\WINDOWS\System32\WindowsPowerShell\v1.0\POWERSHELL.EXE`, ps},
		{"cmd", win, nil, `C:\WINDOWS\system32\cmd.exe`, cmd},
		{"just cmd", win, []string{"cmd"}, `C:\Program Files\PowerShell\7\pwsh.exe`, cmd},
		{"Git Bash", win, nil, `C:\Program Files\Git\bin\bash.exe`, []string{"--rcfile", filepath.ToSlash(filepath.Join(dir, "bashrc"))}},
		{"zsh on Windows", win, nil, `C:\msys64\usr\bin\zsh.exe`, nil},
		{"a cmd dir with %", &shim{dir: `C:\100%\shim\1`, goos: "windows"}, nil, "cmd.exe", nil},
		{"pwsh on Linux", &shim{dir: "/data/shim/1", goos: "linux"}, nil, "/usr/bin/pwsh", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			environ, path := environ, `PATH=`+tt.s.dir+`;C:\Windows\system32`
			if tt.s.goos == "linux" {
				environ, path = []string{`PATH=/usr/bin`}, `PATH=/data/shim/1:/usr/bin`
			}
			argv, env := tt.s.start(tt.args, tt.sh, environ)
			sh := tt.sh
			if tt.args != nil {
				sh = tt.args[0]
			}
			if want := append([]string{sh}, tt.want...); !slices.Equal(argv, want) {
				t.Errorf("argv\n%q, want\n%q", argv, want)
			}
			if !slices.Contains(env, path) || len(env) != len(environ) {
				t.Errorf("env %q, want one %s", env, path)
			}
		})
	}
	if q := psQuote("a'b\u2018c\u2019d\u201ae\u201bf\"$g`"); q != "'a''b\u2018\u2018c\u2019\u2019d\u201a\u201ae\u201b\u201bf\"$g`'" {
		t.Errorf("psQuote: %s", q)
	}
}

// TestPaneShell: Linux and macOS take $SHELL, else /bin/sh, as before.
// Windows takes $SHELL only if it names a file, else pwsh, else Windows
// PowerShell, else %ComSpec%.
func TestPaneShell(t *testing.T) {
	tmp := t.TempDir()
	bash, pwsh, ps := filepath.Join(tmp, "git", "bash.exe"), filepath.Join(tmp, "pwsh", "pwsh.exe"), filepath.Join(tmp, "ps", "powershell.exe")
	for _, p := range []string{bash, pwsh, ps} {
		writeTestFile(t, p, "") // no exec bits: Windows keeps none
	}
	both := filepath.Dir(ps) + string(filepath.ListSeparator) + filepath.Dir(pwsh)
	tests := []struct {
		name, goos, shell, path, comspec, want string
	}{
		{"Linux", "linux", "/usr/bin/zsh", "", "", "/usr/bin/zsh"},
		{"Linux, no SHELL", "linux", "", both, "", "/bin/sh"},
		{"Linux, a missing SHELL", "linux", filepath.Join(tmp, "none"), both, "", filepath.Join(tmp, "none")},
		{"Git Bash", "windows", bash, both, `C:\Windows\system32\cmd.exe`, bash},
		{"pwsh before Windows PowerShell, later on PATH", "windows", "", both, "", pwsh},
		{"a SHELL that is no file", "windows", filepath.Join(tmp, "none"), both, "", pwsh},
		{"Windows PowerShell", "windows", "", filepath.Dir(ps), "", ps},
		{"cmd", "windows", "", filepath.Join(tmp, "git"), `C:\Windows\system32\cmd.exe`, `C:\Windows\system32\cmd.exe`},
		{"no ComSpec", "windows", "", "", "", "cmd.exe"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vars := map[string]string{"SHELL": tt.shell, "PATH": tt.path, "ComSpec": tt.comspec}
			if got := paneShell(tt.goos, func(k string) string { return vars[k] }); got != tt.want {
				t.Errorf("paneShell = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestRealClaudeWindows: on Windows claude is found by PATHEXT, in its
// order within a directory, without exec bits; another workspace's shim
// is skipped; npm's claude.cmd, or a .bat, is refused.
func TestRealClaudeWindows(t *testing.T) {
	tmp := t.TempDir()
	dir := func(name string, files ...string) string {
		d := filepath.Join(tmp, name)
		for _, f := range files {
			writeTestFile(t, filepath.Join(d, f), "")
		}
		return d
	}
	native, npm, bat := dir("native", "claude.exe", "claude.cmd"), dir("npm", "claude", "claude.cmd", "claude.ps1"), dir("bat", "claude.bat")
	outer, both := dir("outer", "claude.exe", shimConf), dir("both", "claude.com", "claude.exe")
	list := func(dirs ...string) string { return strings.Join(dirs, string(filepath.ListSeparator)) }
	tests := []struct {
		name, path, pathext, want string
		refused                   bool
	}{
		{"the native claude.exe", list(outer, native, npm), "", filepath.Join(native, "claude.exe"), false},
		{"npm's claude.cmd first", list(npm, native), "", "", true},
		{"a .bat", list(bat, native), "", "", true},
		{"PATHEXT's order", list(both, native), ".EXE;.COM", filepath.Join(both, "claude.exe"), false},
		{"the default PATHEXT", list(both, native), "", filepath.Join(both, "claude.com"), false},
		{"none", list(outer, filepath.Join(tmp, "none")), "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := realClaude("windows", tt.path, tt.pathext)
			if got != tt.want || (err != nil) != tt.refused || err != nil && err.Error() != integration.NoCmd {
				t.Errorf("realClaude = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
	if got, err := realClaude("linux", native, ""); got != "" || err != nil { // no exec bits
		t.Errorf("on Linux: %q, %v", got, err)
	}
}

// TestShimWindowsFiles: a Windows shim's claude.exe is rapt's binary (a
// hard link), beside rapt-shim.json with the real claude, rapt's flags and
// the token, and no script; its bashrc puts the shim first in Git Bash's
// /c/… form, never as an empty PATH entry.
func TestShimWindowsFiles(t *testing.T) {
	tmp := t.TempDir()
	exe := filepath.Join(tmp, "rapt.exe")
	writeTestFile(t, exe, "rapt")
	flags := []string{`--mcp-config={"a":"b c"}`, "--settings={}"}
	s, err := newShim("windows", filepath.Join(tmp, "data"), os.Getuid(), exe, `C:\Users\ada\.local\bin\claude.exe`, flags)
	if err != nil {
		t.Fatal(err)
	}
	defer s.remove()
	st, _ := os.Stat(exe)
	link, err := os.Stat(s.claude())
	if s.claude() != filepath.Join(s.dir, "claude.exe") || err != nil || !os.SameFile(st, link) {
		t.Errorf("claude.exe %q (%v) is not rapt's binary", s.claude(), err)
	}
	var r shimRun
	b, _ := os.ReadFile(filepath.Join(s.dir, shimConf))
	if err := json.Unmarshal(b, &r); err != nil || r.Claude != `C:\Users\ada\.local\bin\claude.exe` || !slices.Equal(r.Flags, flags) || r.Token != s.token {
		t.Errorf("%s: %s (%v)", shimConf, b, err)
	}
	rc, _ := os.ReadFile(filepath.Join(s.dir, "bashrc"))
	if _, err := os.Stat(filepath.Join(s.dir, "claude")); err == nil || !strings.Contains(string(rc), "if _rapt=$(cygpath -u "+shQuote(s.dir)+") && [ -n \"$_rapt\" ]; then PATH=$_rapt:$PATH; fi") {
		t.Errorf("a script claude (%v), or bashrc:\n%s", err, rc)
	}
	none, err := newShim("windows", filepath.Join(tmp, "data"), os.Getuid(), exe, "", flags)
	if err != nil || none.claude() != "" {
		t.Errorf("a shim without a real claude: %q, %v", none.claude(), err)
	}
}

// TestRunShim: a Windows shim's claude.exe starts the real claude with
// rapt's flags, then the person's arguments, and RAPT_SHIM set; it exits
// with claude's code and outlives a Ctrl+C, which is claude's to handle.
func TestRunShim(t *testing.T) {
	exe, err := os.Executable() // TestMain: RAPT_FAKE_ECHO
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	flags := []string{`--mcp-config={"mcpServers":{"rapt":{"command":"C:\\x y\\rapt.exe"}}}`, "--settings={\"a\":\"b\\nc\"}"}
	b, _ := json.Marshal(shimRun{exe, flags, "T0KEN"})
	writeTestFile(t, filepath.Join(dir, shimConf), string(b))
	environ := append(os.Environ(), "RAPT_FAKE_ECHO=1", "RAPT_SHIM=outer")
	if runtime.GOOS != "windows" {
		environ = append(environ, "RAPT_FAKE_INT=1")
	}
	var out, errOut strings.Builder
	code := runShim(dir, []string{"-p", "two words", `a"b`}, strings.NewReader(""), &out, &errOut, environ)
	want := strings.Join(append(flags, "-p", "two words", `a"b`, "RAPT_SHIM=T0KEN"), "\n") + "\n"
	if code != 3 || out.String() != want {
		t.Errorf("runShim = %d, %q (stderr %q); want 3, %q", code, out.String(), errOut.String(), want)
	}
	out.Reset()
	if code := runShim(t.TempDir(), nil, nil, &out, &out, environ); code != 1 || !strings.Contains(out.String(), shimConf) {
		t.Errorf("without %s: %d, %q", shimConf, code, out.String())
	}
}

// TestLinkOrCopy: a hard link where it can, else a copy (here: a file
// another user owns, with protected_hardlinks).
func TestLinkOrCopy(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "rapt")
	writeTestFile(t, src, "rapt")
	if err := linkOrCopy(src, filepath.Join(tmp, "link")); err != nil {
		t.Fatal(err)
	}
	a, _ := os.Stat(src)
	if b, err := os.Stat(filepath.Join(tmp, "link")); err != nil || !os.SameFile(a, b) {
		t.Errorf("not a hard link: %v", err)
	}
	other := "/bin/sh"
	if b, _ := os.ReadFile("/proc/sys/fs/protected_hardlinks"); string(b) != "1\n" || os.Getuid() == 0 {
		t.Skip("hard links to others' files work here")
	}
	if err := linkOrCopy(other, filepath.Join(tmp, "copy")); err != nil {
		t.Fatal(err)
	}
	want, _ := os.ReadFile(other)
	got, _ := os.ReadFile(filepath.Join(tmp, "copy"))
	if st, err := os.Stat(filepath.Join(tmp, "copy")); err != nil || st.Mode().Perm() != 0o700 || string(got) != string(want) {
		t.Errorf("the copy: %v, %d of %d bytes", err, len(got), len(want))
	}
}

// TestShimWaits: a shim made before rapt's rules are known (nil flags)
// has a claude that waits for them, runs nothing meanwhile, and once
// finish wrote them runs the real claude with them; it gives up once the
// shim is gone, and finish writes nothing then.
func TestShimWaits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("rapt ui finishes no shim there: no guard to wait for")
	}
	if sleepBin() == "" {
		t.Skip("no system sleep here (NixOS): rapt ui makes its rules before it draws (TestUIRules), and a waiting claude gives up (TestShimNoSleep)")
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "bin")
	real := fakeClaude(t, bin, "real")
	data := filepath.Join(tmp, "data")
	s, err := newShim(runtime.GOOS, data, os.Getuid(), "", real, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.remove)
	if got := realOn(t, s.dir+":"+bin); got != real || s.claude() != s.path() {
		t.Errorf("realClaude took %q, the shim's claude %q", got, s.claude())
	}
	// A project's directory first on PATH, with commands of the agent's:
	// what waits runs none of them.
	planted := filepath.Join(tmp, "repo", "bin")
	ran := filepath.Join(tmp, "PLANTED")
	for _, name := range []string{"sleep", "[", "test", "echo"} {
		writeTestFile(t, filepath.Join(planted, name), "#!/bin/sh\ntouch "+shQuote(ran)+"\n")
		if err := os.Chmod(filepath.Join(planted, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := func() (*exec.Cmd, *strings.Builder, chan error) {
		var out strings.Builder
		cmd := exec.CommandContext(ctx, s.path(), "-p", "two words")
		cmd.Stdout, cmd.Stderr = &out, &out
		cmd.Env = []string{"PATH=" + planted + ":/usr/bin:/bin", "HOME=" + tmp}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		return cmd, &out, done
	}
	_, out, done := run()
	select {
	case err := <-done:
		t.Fatalf("claude ran before rapt's rules: %q, %v", out, err)
	case <-time.After(300 * time.Millisecond):
	}
	flags := []string{`--mcp-config={"a":"it's"}`, "--settings={}"}
	// Setup that fails leaves it waiting: closed, the real claude not run.
	if os.Getuid() != 0 { // root writes anyway
		if err := os.Chmod(s.dir, 0o500); err != nil {
			t.Fatal(err)
		}
		err := s.finish("", real, flags)
		_ = os.Chmod(s.dir, 0o700)
		if err == nil {
			t.Error("finish wrote an unwritable shim")
		}
		select {
		case err := <-done:
			t.Fatalf("claude ran after a failed finish: %q, %v", out, err)
		case <-time.After(300 * time.Millisecond):
		}
		if script, _ := os.ReadFile(s.path()); !strings.Contains(string(script), readyFile) {
			t.Errorf("a failed finish left:\n%s", script)
		}
	}
	if err := s.finish("", real, flags); err != nil {
		t.Fatal(err)
	}
	want := strings.Join(append(append([]string{"real"}, flags...), "-p", "two words"), "\n") + "\n"
	if err := <-done; err != nil || out.String() != want {
		t.Errorf("the waiting claude ran %q (%v), want %q", out, err, want)
	}
	script, _ := os.ReadFile(s.path())
	if !strings.Contains(string(script), "\nexport RAPT_SHIM="+shQuote(s.token)+"\nexec ") {
		t.Errorf("the shim's claude after finish:\n%s", script)
	}
	if _, out, done := run(); <-done != nil || out.String() != want {
		t.Errorf("then claude ran %q, want %q", out, want)
	}

	gone, err := newShim(runtime.GOOS, data, os.Getuid(), "", real, nil)
	if err != nil {
		t.Fatal(err)
	}
	s = gone
	_, out, done = run()
	time.Sleep(200 * time.Millisecond)
	gone.remove()
	if err := <-done; err == nil || strings.Contains(out.String(), "real") || !strings.Contains(out.String(), "not ready") {
		t.Errorf("claude of a removed shim: %q, %v", out, err)
	}
	if err := gone.finish("", real, flags); err == nil {
		t.Error("finish wrote a removed shim")
	}
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Errorf("the shim's claude ran a command of the project's: %v", err)
	}
	if _, err := os.Stat(gone.dir); !os.IsNotExist(err) {
		t.Errorf("the removed shim: %v", err)
	}
}

// TestShimNoSleep: with no system sleep to wait with, a claude that waits
// (which rapt ui then doesn't make: TestUIRules) gives up at once and runs
// nothing, not a sleep from PATH either.
func TestShimNoSleep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("rapt ui finishes no shim there: no guard to wait for")
	}
	tmp := t.TempDir()
	real := fakeClaude(t, filepath.Join(tmp, "bin"), "real")
	planted, ran := filepath.Join(tmp, "repo", "bin"), filepath.Join(tmp, "PLANTED")
	writeTestFile(t, filepath.Join(planted, "sleep"), "#!/bin/sh\ntouch "+shQuote(ran)+"\n")
	if err := os.Chmod(filepath.Join(planted, "sleep"), 0o755); err != nil {
		t.Fatal(err)
	}
	withSleep(t, filepath.Join(tmp, "none"))
	s, err := newShim(runtime.GOOS, filepath.Join(tmp, "data"), os.Getuid(), "", real, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.remove)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.path(), "-p")
	cmd.Env = []string{"PATH=" + planted + ":/usr/bin:/bin", "HOME=" + tmp}
	start := time.Now()
	out, err := cmd.CombinedOutput()
	if err == nil || strings.Contains(string(out), "real") || !strings.Contains(string(out), "try claude again in a moment") || time.Since(start) > 5*time.Second {
		t.Errorf("claude without a sleep: %q, %v, after %v", out, err, time.Since(start))
	}
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Errorf("it ran PATH's sleep: %v", err)
	}
}
