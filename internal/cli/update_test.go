package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/update"
	"github.com/kubilaygulacdi/rapt/internal/update/releasetest"
	"github.com/kubilaygulacdi/rapt/internal/version"
)

// nopTTY is a terminal that is there.
type nopTTY struct{ io.ReadWriter }

func (nopTTY) Close() error { return nil }

// typedTTY is a terminal the person types in, and whose output is kept.
type typedTTY struct {
	io.Reader
	io.Writer
}

func (typedTTY) Close() error { return nil }

// TestUpdate runs 'rapt update' against a fake release server, on a temp
// copy of a binary, never the real one.
func TestUpdate(t *testing.T) {
	s := releasetest.New(t, "v0.1.2", []byte("new rapt"), "linux/amd64")
	oldClient, oldExe, oldOS, oldArch, oldClaude, oldVersion := updateClient, updateExe, updateOS, updateArch, updateClaude, version.Version
	t.Cleanup(func() {
		updateClient, updateExe, updateOS, updateArch, updateClaude, version.Version = oldClient, oldExe, oldOS, oldArch, oldClaude, oldVersion
	})
	updateClient, updateOS, updateArch = s.Client(), "linux", "amd64"

	const install = "curl -fsSL https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.sh | sh"
	tests := []struct {
		name     string
		version  string
		args     []string
		noTTY    bool   // no terminal of the person's
		term     bool   // stdin and stdout are a terminal
		readOnly bool   // the binary's folder can't be written
		at       string // the binary's path below the temp dir
		badSum   bool
		typed    string // on the terminal; "" is yes
		code     int
		out, err string // substrings; out "" means nothing printed
		replaced bool
		claude   bool // the new rapt's Claude Code step ran
	}{
		{name: "up to date", version: "v0.1.2", code: exitOK, out: "rapt v0.1.2 is up to date.\n"},
		{name: "newer than latest", version: "v0.2.0-rc.1", code: exitOK, out: "rapt v0.2.0-rc.1 is newer than the latest release, v0.1.2; nothing was changed.\n"},
		{name: "update off a terminal", version: "v0.1.1", code: exitOK, replaced: true,
			out: "Downloading rapt v0.1.2…\nUpdated rapt v0.1.1 → v0.1.2.\nRun 'rapt setup' in a terminal: it updates rapt in Claude Code if this release changes it there.\n"},
		{name: "update in a terminal", version: "v0.1.1", term: true, code: exitOK, replaced: true, claude: true,
			out: "Downloading rapt v0.1.2…\nUpdated rapt v0.1.1 → v0.1.2.\n"},
		{name: "bad checksum", version: "v0.1.1", badSum: true, code: exitError, out: "Downloading rapt v0.1.2…\n",
			err: "rapt_linux_amd64.tar.gz does not match checksums.txt; nothing was changed"},
		{name: "not writable", version: "v0.1.1", readOnly: true, code: exitError,
			err: "and never uses sudo: install rapt for you alone, in ~/.local/bin, with " + install + ". Nothing was changed"},
		{name: "dev build", version: "dev", code: exitError,
			err: "this rapt is a dev build (dev), built from source: build it again to update it, or replace it with the latest release: rapt update --force. Nothing was changed"},
		{name: "dev build, --force", version: "dev", args: []string{"--force"}, code: exitOK, replaced: true, out: "Updated rapt dev → v0.1.2.\n"},
		{name: "package manager", version: "v0.1.1", at: "Cellar/rapt/0.1.1/bin/rapt", code: exitError, err: "is where Homebrew keeps its files: update rapt with it: brew upgrade rapt, or install rapt for you alone, in ~/.local/bin: " + install},
		{name: "package manager, --force", version: "v0.1.1", at: "Cellar/rapt/0.1.1/bin/rapt", args: []string{"--force"}, code: exitOK, replaced: true, out: "Updated rapt v0.1.1 → v0.1.2.\n"},
		{name: "another server, no terminal", version: "v0.1.1", noTTY: true, code: exitError,
			err: "RAPT_DOWNLOAD_BASE is set, so rapt update runs only in your own terminal, and there is none: run it yourself, not through an agent. Nothing was changed"},
		{name: "another server, not confirmed", version: "v0.1.1", typed: "y\n", code: exitError, err: "you did not type yes: nothing was changed"},
		{name: "--check, newer", version: "v0.1.1", args: []string{"--check"}, readOnly: true, code: exitOK, out: "rapt v0.1.2 is out (this is v0.1.1): run 'rapt update'.\n"},
		{name: "--check, up to date", version: "v0.1.2", args: []string{"--check"}, code: exitOK, out: "rapt v0.1.2 is up to date.\n"},
		{name: "--check, dev", version: "dev", args: []string{"--check"}, code: exitOK, out: "This rapt is a dev build (dev); the latest release is v0.1.2.\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.readOnly && (runtime.GOOS == "windows" || os.Getuid() == 0) {
				t.Skip("needs a folder this user can't write to")
			}
			version.Version = tt.version
			good := s.Files["rapt_linux_amd64.tar.gz"]
			if tt.badSum {
				s.Files["rapt_linux_amd64.tar.gz"] = releasetest.TarGz(t, map[string][]byte{"rapt": []byte("evil")})
				t.Cleanup(func() { s.Files["rapt_linux_amd64.tar.gz"] = good })
			}
			exe := filepath.Join(t.TempDir(), filepath.FromSlash(tt.at))
			if tt.at == "" {
				exe = filepath.Join(filepath.Dir(exe), "rapt")
			}
			if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(exe, []byte("old rapt"), 0o755); err != nil {
				t.Fatal(err)
			}
			if tt.readOnly {
				os.Chmod(filepath.Dir(exe), 0o555)
				t.Cleanup(func() { os.Chmod(filepath.Dir(exe), 0o755) })
			}
			updateExe = func() (string, error) { return exe, nil }
			ran := ""
			var shown bytes.Buffer
			typed := tt.typed
			if typed == "" {
				typed = "yes\n"
			}
			updateClaude = func(_ context.Context, _ Env, exe string) error { ran = exe; return nil }

			var out, errOut bytes.Buffer
			env := Env{
				Stdout: &out, Stderr: &errOut,
				Getenv:  func(k string) string { return map[string]string{"RAPT_DOWNLOAD_BASE": s.URL}[k] },
				Environ: func() []string { return nil },
				TTY:     func() (io.ReadWriteCloser, error) { return typedTTY{strings.NewReader(typed), &shown}, nil },
			}
			if tt.noTTY {
				env.TTY = nil
			}
			if tt.term {
				env.IsTerminal, env.OutIsTerminal = func() bool { return true }, func() bool { return true }
			}
			code := Run(context.Background(), append([]string{"update"}, tt.args...), env)
			if code != tt.code {
				t.Errorf("exit %d, want %d; stderr %q", code, tt.code, errOut.String())
			}
			if tt.out == "" && out.Len() > 0 || !strings.Contains(out.String(), tt.out) {
				t.Errorf("stdout %q, want %q", out.String(), tt.out)
			}
			if tt.err == "" && errOut.Len() > 0 || !strings.Contains(errOut.String(), tt.err) {
				t.Errorf("stderr %q, want %q", errOut.String(), tt.err)
			}
			prompt := "RAPT_DOWNLOAD_BASE is set: rapt v0.1.2 comes from " + s.URL + ", not from rapt's releases on GitHub.\nType yes to replace this rapt with it, anything else to stop: "
			if asked := shown.String() == prompt; asked != (tt.replaced || tt.typed != "" || tt.badSum) {
				t.Errorf("the terminal shows %q", shown.String())
			}
			b, _ := os.ReadFile(exe)
			if want := map[bool]string{true: "new rapt", false: "old rapt"}[tt.replaced]; string(b) != want {
				t.Errorf("the binary holds %q, want %q", b, want)
			}
			if (ran != "") != tt.claude || tt.claude && ran != exe {
				t.Errorf("Claude Code step ran with %q, want it run: %v", ran, tt.claude)
			}
		})
	}
}

// TestUpdateNotice: 'rapt setup”s notice, from the daily check in rapt's
// data directory, and none for a dev build or with RAPT_NO_UPDATE_CHECK=1.
func TestUpdateNotice(t *testing.T) {
	s := releasetest.New(t, "v0.1.2", []byte("x"), "linux/amd64")
	oldVersion := version.Version
	t.Cleanup(func() { version.Version = oldVersion })
	home := t.TempDir()
	vars := map[string]string{"RAPT_HOME": home, "RAPT_DOWNLOAD_BASE": s.URL}
	env := Env{Getenv: func(k string) string { return vars[k] }}

	version.Version = "dev"
	if updateNotice(env) != nil {
		t.Error("a dev build checks")
	}
	version.Version = "v0.1.1"
	vars["RAPT_NO_UPDATE_CHECK"] = "1"
	if updateNotice(env) != nil {
		t.Error("RAPT_NO_UPDATE_CHECK=1 checks")
	}
	delete(vars, "RAPT_NO_UPDATE_CHECK")
	// The cache answers, so the test's server needs no trusted client.
	c := update.NewCheck(env.Getenv, filepath.Join(home, "data"), "v0.1.1")
	c.Client = s.Client()
	if got := c.Notice(context.Background()); got != "rapt v0.1.2 is out: run 'rapt update'" {
		t.Fatalf("Notice = %q", got)
	}
	f := updateNotice(env)
	if f == nil {
		t.Fatal("no notice")
	}
	if got := f(context.Background()); got != "rapt v0.1.2 is out: run 'rapt update'" || s.Hits.Load() != 1 {
		t.Errorf("the notice = %q, %d requests; want it from the cache", got, s.Hits.Load())
	}
}

// TestSetupClaudeHidden: 'rapt setup claude' is not in setup's help, and
// needs the person's terminal.
func TestSetupClaudeHidden(t *testing.T) {
	code, out, _ := run(t, nil, "help", "setup")
	if code != exitOK || strings.Contains(out, "claude ") && strings.Contains(out, "Update rapt in Claude Code") {
		t.Errorf("help setup lists the hidden command: %q", out)
	}
	t.Setenv("PATH", t.TempDir()) // no claude: nothing due, nothing shown
	code, out, errOut := run(t, map[string]string{"RAPT_HOME": t.TempDir()}, "setup", "claude")
	if code != exitOK || out != "" || errOut != "" {
		t.Errorf("setup claude with nothing due: %d %q %q", code, out, errOut)
	}
	err := confirmBase(context.Background(), Env{TTY: func() (io.ReadWriteCloser, error) { return nil, errors.New("not the foreground job") }}, "https://mirror.example.com", "v0.1.2")
	if err == nil || !strings.Contains(err.Error(), "and not the foreground job: run it yourself") {
		t.Errorf("confirmBase with no terminal: %v", err)
	}
	// A test mirror on this machine needs the terminal, not a typed yes.
	if err := confirmBase(context.Background(), Env{TTY: func() (io.ReadWriteCloser, error) { return nopTTY{&bytes.Buffer{}}, nil }}, "http://127.0.0.1:8000", "v0.1.2"); err != nil {
		t.Errorf("confirmBase, a local mirror: %v", err)
	}
}
