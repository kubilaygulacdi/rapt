package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/hub"
)

// fakeTTY is a terminal in tests: what is typed is read, and what rapt
// writes goes to w.
type fakeTTY struct {
	io.Reader
	io.Writer
}

func (fakeTTY) Close() error { return nil }

// runHome runs rapt as the person whose RAPT_HOME is home, with a plain git
// config and no terminal.
func runHome(t *testing.T, home string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return runTTY(t, home, nil, args...)
}

// runTTY is runHome with stdin a terminal that reads typed, unless nil.
func runTTY(t *testing.T, home string, typed io.Reader, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return runIn(t, home, "", typed, args...)
}

// runIn is runTTY in the working directory wd; "" is none.
// outTerm is whether runIn's stdout is a terminal (a person's), not an
// agent's shell: false unless a test's runTerm sets it for one run.
var outTerm bool

func runIn(t *testing.T, home, wd string, typed io.Reader, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = Run(context.Background(), args, Env{
		Stdout: &out,
		Stderr: &errOut,
		Getenv: func(k string) string { return map[string]string{"RAPT_HOME": home}[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		},
		Stdin:         typed,
		IsTerminal:    func() bool { return typed != nil },
		OutIsTerminal: func() bool { return outTerm },
		TTY: func() (io.ReadWriteCloser, error) {
			if typed == nil {
				return nil, errors.New("this process has no controlling terminal")
			}
			return fakeTTY{typed, &out}, nil
		},
		Getwd: func() (string, error) {
			if wd == "" {
				return "", errors.New("no working directory in this test")
			}
			return wd, nil
		},
	})
	return code, out.String(), errOut.String()
}

func TestHubCommands(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("skipping: the hub commands need git on PATH")
	}
	ada, bora := t.TempDir(), t.TempDir()
	remote := filepath.Join(t.TempDir(), "team.git")

	expect := func(home string, wantCode int, wantOut, wantErr string, args ...string) string {
		t.Helper()
		code, stdout, stderr := runHome(t, home, args...)
		if code != wantCode || !strings.Contains(stdout, wantOut) || !strings.Contains(stderr, wantErr) {
			t.Fatalf("rapt %s: code %d, stdout %q, stderr %q; want code %d, stdout with %q, stderr with %q",
				strings.Join(args, " "), code, stdout, stderr, wantCode, wantOut, wantErr)
		}
		return stdout
	}

	expect(ada, exitError, "", "no identity yet: run 'rapt register user", "hub", "init", remote)
	expect(ada, exitError, "", "no identity yet", "hub", "status")
	expect(ada, exitOK, "", "", "register", "user", "--handle", "ada", "--name", "Ada")
	expect(bora, exitOK, "", "", "register", "user", "--handle", "bora", "--name", "Bora")
	expect(ada, exitError, "", "not in a hub yet: run 'rapt hub init", "hub", "status")
	expect(ada, exitError, "", "not in a hub yet", "hub", "sync")
	expect(ada, exitUsage, "", "want one argument", "hub", "init")

	out := expect(ada, exitOK, "Created the hub.\nurl        "+remote+"\nid ", "", "hub", "init", "--name", "Team", remote)
	for _, want := range []string{"name       Team\n", "admins     ada\n", "repo       " + filepath.Join(ada, "data", "hub.git") + "\n"} {
		check(t, "init stdout", out, want)
	}
	idLine := out[strings.Index(out, "\nid")+1:]
	idLine = idLine[:strings.Index(idLine, "\n")+1]

	fp := out[strings.Index(out, "--admin-fingerprint ")+20:]
	fp = fp[:strings.Index(fp, " ")]
	check(t, "join stdout", expect(bora, exitOK, "Joined the hub.", "", "hub", "join", "--admin-fingerprint", fp, remote), idLine)
	check(t, "status stdout", expect(bora, exitOK, "url ", "", "hub", "status"), idLine)
	expect(bora, exitError, "", "already in a hub at "+remote, "hub", "join", "--admin-fingerprint", fp, remote)

	g, err := hub.Open(hub.Opts{Paths: config.Paths{Config: filepath.Join(ada, "config"), Data: filepath.Join(ada, "data")},
		Handle: "ada", Env: []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Add(context.Background(), map[string][]byte{"people/ada.json": []byte("{}\n")}, "register ada"); err != nil {
		t.Fatal(err)
	}
	expect(bora, exitOK, "Synced: 1 new file, head ", "", "hub", "sync")
	expect(bora, exitOK, "Synced: 0 new files, head ", "", "hub", "sync")

	// A hand-edited config with a token in the URL is shown redacted.
	cfg := filepath.Join(bora, "config", "hub.json")
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte(strings.Replace(string(b), remote, "https://bora:s3cret@example.com/team.git", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := expect(bora, exitOK, "url        https://***@example.com/team.git\n", "", "hub", "status"); strings.Contains(out, "s3cret") {
		t.Errorf("hub status shows the token:\n%s", out)
	}
	carol := t.TempDir()
	expect(carol, exitOK, "", "", "register", "user", "--handle", "carol", "--name", "Carol")
	if _, stderr := expect(carol, exitError, "", "carries a password or token", "hub", "join", "https://carol:s3cret@example.com/team.git"), ""; strings.Contains(stderr, "s3cret") {
		t.Error("the refusal shows the token")
	}
}
