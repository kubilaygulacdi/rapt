package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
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
	data := filepath.Join(tmp, "data")
	flags := []string{`--mcp-config={"a":"it's"}`, "--settings={}"}
	s, err := newShim(data, strings.Join([]string{"rel", decoy, filepath.Join(tmp, "none"), real}, ":"), flags)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(s.dir, filepath.Join(data, "shim", strconv.Itoa(os.Getpid())+".")) {
		t.Errorf("shim dir %s", s.dir)
	}
	for _, p := range []string{filepath.Join(data, "shim"), s.dir, filepath.Join(s.dir, "claude"), filepath.Join(s.dir, "bashrc"), filepath.Join(s.dir, "zsh", ".zshrc")} {
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, mode %v, want 0700", p, err, st.Mode().Perm())
		}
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
	none, err := newShim(data, decoy, flags)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(none.dir, "claude")); !os.IsNotExist(err) {
		t.Errorf("a shim without a real claude has one: %v", err)
	}
}

func TestShimSweep(t *testing.T) {
	data := t.TempDir()
	base := filepath.Join(data, "shim")
	gone, alive, other := filepath.Join(base, "999999999.1"), filepath.Join(base, strconv.Itoa(os.Getpid())+".2"), filepath.Join(base, "notes")
	for _, d := range []string{gone, alive, other} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := newShim(data, "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Errorf("the shim of a gone process is still there: %v", err)
	}
	for _, d := range []string{alive, other} {
		if _, err := os.Stat(d); err != nil {
			t.Errorf("sweep removed %s: %v", d, err)
		}
	}
}

func TestShimStart(t *testing.T) {
	s := &shim{dir: "/data/shim/1.2"}
	environ := []string{"HOME=/home/ada", "PATH=/usr/bin:/bin", "ZDOTDIR=/home/ada/.config/zsh"}
	tests := []struct {
		name    string
		args    []string
		sh      string
		environ []string
		argv    []string
		add     []string
	}{
		{"bash", nil, "/bin/bash", environ, []string{"/bin/bash", "--rcfile", "/data/shim/1.2/bashrc"}, []string{"PATH=/data/shim/1.2:/usr/bin:/bin"}},
		{"zsh", nil, "/usr/bin/zsh", environ, []string{"/usr/bin/zsh"},
			[]string{"RAPT_ZDOTDIR=/home/ada/.config/zsh", "ZDOTDIR=/data/shim/1.2/zsh", "PATH=/data/shim/1.2:/usr/bin:/bin"}},
		{"fish", nil, "/usr/bin/fish", environ, []string{"/usr/bin/fish", "--init-command", "set -gx PATH '/data/shim/1.2' $PATH"}, []string{"PATH=/data/shim/1.2:/usr/bin:/bin"}},
		{"another shell", nil, "/bin/sh", environ, []string{"/bin/sh"}, []string{"PATH=/data/shim/1.2:/usr/bin:/bin"}},
		{"a command", []string{"zsh", "-f"}, "/bin/bash", environ, []string{"zsh", "-f"}, []string{"PATH=/data/shim/1.2:/usr/bin:/bin"}},
		{"no PATH", nil, "/bin/sh", []string{"HOME=/home/ada"}, []string{"/bin/sh"}, []string{"PATH=/data/shim/1.2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			argv, env := s.start(tt.args, tt.sh, tt.environ)
			if !slices.Equal(argv, tt.argv) || !slices.Equal(env, append(slices.Clone(tt.environ), tt.add...)) {
				t.Errorf("start: %q %q, want %q and %q added", argv, env, tt.argv, tt.add)
			}
		})
	}
	if q := fishQuote(`/a b/it's\x`); q != `'/a b/it\'s\\x'` {
		t.Errorf("fishQuote: %s", q)
	}
}

// TestShimShells starts each shell installed here as a pane does, with a
// HOME whose startup files put another claude first on PATH, and checks
// that claude is the shim's and runs the real one with rapt's flags, and
// that zsh's own startup files ran with their ZDOTDIR, restored after.
func TestShimShells(t *testing.T) {
	const prepend = `export PATH="$HOME/.local/bin:$PATH"` + "\n"
	const zdot = `; print -r -- "zdotdir=${ZDOTDIR#$HOME} rapt=${RAPT_ZDOTDIR-unset} env=$ZSHENV"`
	tests := []struct {
		name, sh string
		files    map[string]string
		env      string // in HOME
		cmd      string // after the claude checks
		want     string // its last line
	}{
		{"bash", "bash", map[string]string{".bashrc": prepend}, "", "", ""},
		{"zsh", "zsh", map[string]string{".zshenv": "ZSHENV=1\n", ".zshrc": prepend}, "", zdot, "zdotdir= rapt=unset env=1"},
		{"zsh, .zshenv sets ZDOTDIR", "zsh", map[string]string{".zshenv": "ZDOTDIR=$HOME/.config/zsh\n", ".config/zsh/.zshrc": "ZSHENV=rc\n" + prepend}, "", zdot,
			"zdotdir=/.config/zsh rapt=unset env=rc"},
		{"zsh, ZDOTDIR set", "zsh", map[string]string{"z/.zshenv": "ZSHENV=z\n", "z/.zshrc": prepend}, "z", zdot, "zdotdir=/z rapt=unset env=z"},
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
			s, err := newShim(filepath.Join(home, "data"), path, []string{"--settings={}"})
			if err != nil {
				t.Fatal(err)
			}
			environ := []string{"HOME=" + home, "PATH=" + path, "TERM=dumb"}
			if tt.env != "" {
				environ = append(environ, "ZDOTDIR="+filepath.Join(home, tt.env))
			}
			argv, env := s.start(nil, sh, environ)
			argv = append(argv, "-i", "-c", "command -v claude; claude x"+tt.cmd)
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Env, cmd.Dir = env, home
			out, err := cmd.Output()
			want := filepath.Join(s.dir, "claude") + "\nreal\n--settings={}\nx\n"
			if tt.want != "" {
				want += tt.want + "\n"
			}
			if err != nil || !strings.HasSuffix(string(out), want) {
				t.Errorf("%q (%v), want it to end in %q", out, err, want)
			}
		})
	}
}
