package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// TestShimLockWindows (W21): the shim renames its lock file while it holds
// it locked, remove deletes the whole shim, and the next start sweeps a
// crashed workspace's.
func TestShimLockWindows(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	s, err := newShim(runtime.GOOS, data, os.Getuid(), "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, ".lock.new")); !os.IsNotExist(err) || !locked(t, s.dir) {
		t.Errorf(".lock.new: %v; .lock locked: %v", err, locked(t, s.dir))
	}
	s.remove()
	if _, err := os.Stat(s.dir); !os.IsNotExist(err) {
		t.Errorf("after remove: %v", err)
	}
	crashed, err := newShim(runtime.GOOS, data, os.Getuid(), "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	crashed.lock.Close()
	live, err := newShim(runtime.GOOS, data, os.Getuid(), "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer live.remove()
	if _, err := os.Stat(crashed.dir); !os.IsNotExist(err) {
		t.Errorf("the crashed shim is still there: %v", err)
	}
	f, err := os.Open(filepath.Join(live.dir, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if safefs.Lock(f, safefs.LockEx|safefs.LockNB) == nil {
		t.Error("the live shim's lock is free")
	}
}

// TestShimExeWindows: the shim's claude.exe is the rapt binary (here the
// test binary, TestMain), hard-linked; run as claude, it starts the real
// claude (the test binary again, as RAPT_FAKE_ECHO's echo) with rapt's
// flags, then the person's arguments, and RAPT_SHIM, and exits with its
// code.
func TestShimExeWindows(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	flags := []string{`--mcp-config={"mcpServers":{"rapt":{"command":"C:\\x y\\rapt.exe","args":["mcp"]}}}`, `--settings={"a":"b c\n"}`}
	s, err := newShim(runtime.GOOS, filepath.Join(t.TempDir(), "data"), os.Getuid(), exe, exe, flags)
	if err != nil {
		t.Fatal(err)
	}
	defer s.remove()
	a, _ := os.Stat(exe)
	if b, err := os.Stat(s.claude()); err != nil || !os.SameFile(a, b) {
		t.Errorf("claude.exe is no hard link of rapt's binary: %v", err)
	}
	cmd := exec.Command(s.claude(), "-p", "two words", `a"b`)
	cmd.Env = append(os.Environ(), "RAPT_FAKE_ECHO=1")
	out, err := cmd.Output()
	want := strings.Join(append(flags, "-p", "two words", `a"b`, "RAPT_SHIM="+s.token), "\n") + "\n"
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 3 || string(out) != want {
		t.Errorf("claude.exe: %q (%v), want %q and exit 3", out, err, want)
	}
}

// TestShimShellsWindows: cmd, PowerShell and Git Bash, as a pane starts
// them, put a shim dir full of their special characters first on PATH
// again after their own startup: it shows twice.
func TestShimShellsWindows(t *testing.T) {
	tmp := t.TempDir()
	s, err := newShim(runtime.GOOS, filepath.Join(tmp, "data a&b (c)'d^e"), os.Getuid(), "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.remove()
	twice := s.dir + ";" + s.dir + ";"
	run := func(argv, env []string, stdin string) string {
		t.Helper()
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Env, cmd.Dir, cmd.Stdin = env, tmp, strings.NewReader(stdin)
		out, err := cmd.Output()
		if err != nil {
			t.Errorf("%q: %v", argv, err)
		}
		return string(out)
	}
	argv, env := s.start(nil, paneShell("windows", func(k string) string { return map[string]string{"ComSpec": os.Getenv("ComSpec")}[k] }), os.Environ())
	if out := run(argv, env, "echo [%PATH%]\r\nexit\r\n"); !strings.Contains(out, "["+twice) {
		t.Errorf("cmd: %q", out)
	}
	if ps, err := exec.LookPath("powershell.exe"); err == nil {
		argv, env := s.start(nil, ps, os.Environ())
		argv[1] = "-NoProfile" // for -NoExit, and the command ends with the PATH
		argv[3] += "; [Console]::Out.Write('[' + $env:PATH + ']')"
		if out := run(argv, env, ""); !strings.HasPrefix(out, "["+twice) {
			t.Errorf("PowerShell: %q", out)
		}
	}
	git, err := exec.LookPath("git.exe")
	bash := filepath.Join(filepath.Dir(filepath.Dir(git)), "bin", "bash.exe")
	if _, serr := os.Stat(bash); err != nil || serr != nil {
		t.Skip("Git Bash is not installed")
	}
	writeTestFile(t, filepath.Join(tmp, ".bashrc"), `export PATH="/c/decoy:$PATH"`+"\n")
	argv, env = s.start(nil, bash, append(os.Environ(), "HOME="+tmp, "TERM=dumb"))
	out := run(append(argv, "-i"), env, `printf '<%s>' "$(cygpath -w "${PATH%%:*}")"`+"\nexit\n")
	if !strings.Contains(out, "<"+s.dir+">") {
		t.Errorf("Git Bash's first PATH entry: %q, want %q", out, s.dir)
	}
}
