package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/poke/internal/version"
)

// run runs poke with args and a fake environment.
func run(t *testing.T, env map[string]string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = Run(context.Background(), args, Env{
		Stdout: &out,
		Stderr: &errOut,
		Getenv: func(k string) string { return env[k] },
	})
	return code, out.String(), errOut.String()
}

func TestVersion(t *testing.T) {
	oldVersion, oldCommit, oldDate := version.Version, version.Commit, version.Date
	t.Cleanup(func() { version.Version, version.Commit, version.Date = oldVersion, oldCommit, oldDate })
	version.Version, version.Commit, version.Date = "v0.1.0", "4d5e6f7", "2026-11-11T10:00:00Z"

	code, stdout, stderr := run(t, nil, "version")
	if code != exitOK || stderr != "" {
		t.Fatalf("poke version: code %d, stderr %q", code, stderr)
	}
	if want := "poke v0.1.0 (commit 4d5e6f7, built 2026-11-11T10:00:00Z)\n"; stdout != want {
		t.Errorf("poke version printed %q, want %q", stdout, want)
	}
}

func TestPaths(t *testing.T) {
	code, stdout, stderr := run(t, map[string]string{"POKE_HOME": "/tmp/poke-ada"}, "paths")
	if code != exitOK || stderr != "" {
		t.Fatalf("poke paths: code %d, stderr %q", code, stderr)
	}
	if want := "config  /tmp/poke-ada/config\ndata    /tmp/poke-ada/data\n"; stdout != want {
		t.Errorf("poke paths printed %q, want %q", stdout, want)
	}
}

func TestDispatch(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		env        map[string]string
		wantCode   int
		wantStdout string // substring; "" means stdout must be empty
		wantStderr string // substring; "" means stderr must be empty
	}{
		{name: "no args", args: nil, wantCode: exitUsage, wantStderr: "Usage: poke <command>"},
		{name: "help", args: []string{"help"}, wantCode: exitOK, wantStdout: "paths        Print the config and data directories"},
		{name: "--help", args: []string{"--help"}, wantCode: exitOK, wantStdout: "Usage: poke <command>"},
		{name: "-h", args: []string{"-h"}, wantCode: exitOK, wantStdout: "Usage: poke <command>"},
		{name: "help paths", args: []string{"help", "paths"}, wantCode: exitOK, wantStdout: "Usage: poke paths\n"},
		{name: "paths --help", args: []string{"paths", "--help"}, wantCode: exitOK, wantStdout: "POKE_HOME"},
		{name: "help unknown", args: []string{"help", "nope"}, wantCode: exitUsage, wantStderr: `unknown command "nope"`},
		{name: "unknown command", args: []string{"nope"}, wantCode: exitUsage, wantStderr: "poke: unknown command \"nope\"\nRun 'poke help' for usage.\n"},
		{name: "unknown flag", args: []string{"--nope"}, wantCode: exitUsage, wantStderr: "flag provided but not defined: -nope"},
		{name: "extra argument", args: []string{"version", "extra"}, wantCode: exitUsage, wantStderr: "Run 'poke help version' for usage."},
		{name: "responder run without --repo", args: []string{"responder", "run", "--request", "r.md"}, wantCode: exitUsage, wantStderr: "--repo and --request are required"},
		{name: "responder run without --request", args: []string{"responder", "run", "--repo", "."}, wantCode: exitUsage, wantStderr: "--repo and --request are required"},
		{name: "responder run, bad budget", args: []string{"responder", "run", "--repo", ".", "--request", "r.md", "--budget", "x"}, wantCode: exitUsage, wantStderr: "invalid value"},
		{name: "responder run, no request file", args: []string{"responder", "run", "--repo", ".", "--request", "/nonexistent/r.md"}, env: map[string]string{"POKE_HOME": "/tmp/poke-ada"}, wantCode: exitError, wantStderr: "read request: open /nonexistent/r.md"},
		{name: "help responder run", args: []string{"help", "responder", "run"}, wantCode: exitOK, wantStdout: "-budget USD"},
		{name: "paths error", args: []string{"paths"}, env: map[string]string{"POKE_HOME": "relative"}, wantCode: exitError, wantStderr: "poke paths: resolve paths: POKE_HOME must be an absolute path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := run(t, tt.env, tt.args...)
			if code != tt.wantCode {
				t.Errorf("exit code %d, want %d (stderr %q)", code, tt.wantCode, stderr)
			}
			check(t, "stdout", stdout, tt.wantStdout)
			check(t, "stderr", stderr, tt.wantStderr)
		})
	}
}

func check(t *testing.T, name, got, want string) {
	t.Helper()
	if want == "" && got != "" {
		t.Errorf("%s = %q, want empty", name, got)
	}
	if !strings.Contains(got, want) {
		t.Errorf("%s = %q, want it to contain %q", name, got, want)
	}
}
