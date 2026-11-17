package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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
	if got := realClaude(strings.Join([]string{"rel", decoy, filepath.Join(tmp, "none"), real}, ":")); got != filepath.Join(real, "claude") {
		t.Errorf("realClaude: %s", got)
	}
	data := filepath.Join(tmp, "data")
	flags := []string{`--mcp-config={"a":"it's"}`, "--settings={}"}
	s, err := newShim(data, os.Getuid(), filepath.Join(real, "claude"), flags)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(s.dir) != filepath.Join(data, "shim") || !locked(t, s.dir) {
		t.Errorf("shim dir %s, locked %v", s.dir, locked(t, s.dir))
	}
	for _, p := range []string{filepath.Join(data, "shim"), s.dir, filepath.Join(s.dir, "claude"), filepath.Join(s.dir, "bashrc"), filepath.Join(s.dir, "zsh", ".zshenv")} {
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, want 0700", p, err)
		}
	}
	script, _ := os.ReadFile(filepath.Join(s.dir, "claude"))
	if other, _ := newShim(data, os.Getuid(), "", nil); len(s.token) < 20 || other.token == s.token ||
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
	none, err := newShim(data, os.Getuid(), "", flags)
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
	s, err := newShim(filepath.Join(tmp, "data"+weird), os.Getuid(), realClaude(realDir), flags)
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
			if s, err := newShim(tt.data, tt.uid, "", nil); (err == nil) != tt.ok {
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
	live, err := newShim(data, os.Getuid(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(data, "shim", "4194000.123") // a pid not visible here
	if err := os.Rename(live.dir, foreign); err != nil {
		t.Fatal(err)
	}
	crashed, err := newShim(data, os.Getuid(), "", nil)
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
	if _, err := newShim(data, os.Getuid(), "", nil); err != nil {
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
			s, err := newShim(filepath.Join(home, "data"), os.Getuid(), realClaude(path), []string{"--settings={}"})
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
