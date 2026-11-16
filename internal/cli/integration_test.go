package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestIntegration runs 'poke integration' on a temp HOME, with a claude,
// bwrap and socat on PATH that only record what they are asked, and a poke
// binary in no temp directory: install shows the diff, writes only once yes
// is typed on a terminal, and changes nothing a second time; status
// reports; uninstall gives the settings back. Flags go before or after
// claude.
func TestIntegration(t *testing.T) {
	bin, home, repo := t.TempDir(), t.TempDir(), t.TempDir()
	exe := filepath.Join(home, "bin", "poke")
	if err := os.MkdirAll(filepath.Dir(exe), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	oldExe, oldTemp := executable, tempDirs
	executable, tempDirs = func() (string, error) { return exe, nil }, func() []string { return nil }
	t.Cleanup(func() { executable, tempDirs = oldExe, oldTemp })
	for name, script := range map[string]string{
		"claude": `echo "$*" >> "$HOME/claude.log"
case "$2" in
add) printf '{"mcpServers":{"poke":{"type":"stdio","command":"%s","args":["mcp"]}}}' "$7" > "$HOME/.claude.json" ;;
remove) printf '{"mcpServers":{}}' > "$HOME/.claude.json" ;;
esac`,
		"bwrap": "", "socat": "",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	settings := filepath.Join(home, ".claude", "settings.json")
	const theirs = "{\n  \"theme\": \"dark\"\n}\n"
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(theirs), 0o644); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{"HOME": home, "POKE_HOME": filepath.Join(home, "poke")}
	poke := func(typed string, wantCode int, wantOut, wantErr string, args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		code := Run(context.Background(), append([]string{"integration"}, args...), Env{
			Stdout: &out, Stderr: &errOut, Stdin: strings.NewReader(typed),
			Getenv:  func(k string) string { return vars[k] },
			Environ: func() []string { return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home} },
			Getwd:   func() (string, error) { return repo, nil },
			TTY: func() (io.ReadWriteCloser, error) {
				if typed == "" {
					return nil, errors.New("this process has no controlling terminal")
				}
				return fakeTTY{strings.NewReader(typed), &out}, nil
			},
		})
		if code != wantCode || !strings.Contains(out.String(), wantOut) || !strings.Contains(errOut.String(), wantErr) {
			t.Fatalf("poke integration %s: code %d\nstdout:\n%s\nstderr: %s\nwant code %d, stdout with %q, stderr with %q", strings.Join(args, " "), code, out.String(), errOut.String(), wantCode, wantOut, wantErr)
		}
		return out.String()
	}
	unchanged := func() {
		t.Helper()
		b, _ := os.ReadFile(settings)
		log, _ := os.ReadFile(filepath.Join(home, "claude.log"))
		if _, err := os.Stat(filepath.Join(home, ".claude", "skills")); string(b) != theirs || len(log) > 0 || err == nil {
			t.Fatalf("something changed: settings %q, claude ran %q, skills: %v", b, log, err)
		}
	}

	out := poke("", exitOK, "poke's install for Claude Code, user scope would change:\n"+settings+" (a backup goes to "+filepath.Join(home, "poke", "config", "backups", "settings.json-"), "",
		"install", "--dry-run", "claude")
	if !strings.Contains(out, "\n  {\n-   \"theme\": \"dark\"\n+   \"theme\": \"dark\",\n+   \"permissions\": {\n") {
		t.Errorf("the dry run shows no diff")
	}
	poke("", exitOK, "This was a dry run: nothing was changed.", "", "install", "claude", "--dry-run")
	poke("", exitOK, "This was a dry run: nothing was changed.", "", "install", "--scope", "user", "claude", "--dry-run", "--replace")
	poke("", exitUsage, "", "flag provided but not defined: -nope", "install", "claude", "--nope")
	t.Logf("poke integration install --dry-run claude\n%s", out)
	for _, want := range []string{"Register poke's MCP server: claude mcp add --scope user poke -- ", "This was a dry run: nothing was changed.\nClaude Code, user scope:\n  no  MCP server  poke is not registered at user scope\n", "What these rules do not enforce:\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("the dry run does not say %q", want)
		}
	}
	unchanged()
	poke("", exitError, "", "integration install shows the changes and reads your confirmation only on the terminal it runs in the foreground of, and this process has no controlling terminal: run 'poke integration install --scope user claude' yourself in a terminal, not through an agent or a '!' shell. Nothing was changed", "install", "claude")
	poke("yes please\n", exitError, "Type yes to make these changes, anything else to stop: ", "you did not type yes: nothing was changed", "install", "claude")
	poke("yes\n", exitUsage, "", "--scope is user or project", "install", "--scope", "everything", "claude")
	poke("yes\n", exitUsage, "", "want one argument, claude", "install", "codex")
	unchanged()

	out = poke("yes\n", exitOK, "Done.\nClaude Code, user scope:\n  ok  MCP server  registered as ", "", "install", "claude")
	for _, want := range []string{"  ok  deny rules  7 of poke's 7 in " + settings + "\n  ok  sandbox     on and starts, denying reading and writing poke's config and data directories\n  ok  skill       "} {
		if !strings.Contains(out, want) {
			t.Errorf("install does not say %q:\n%s", want, out)
		}
	}
	if log, _ := os.ReadFile(filepath.Join(home, "claude.log")); !strings.HasPrefix(string(log), "mcp add --scope user poke -- ") || strings.Count(string(log), "\n") != 1 {
		t.Errorf("claude ran %q", log)
	}
	poke("", exitOK, "Nothing to change in poke's install for Claude Code, user scope.\n", "", "install", "claude")
	poke("", exitOK, "  ok  skill       "+filepath.Join(home, ".claude", "skills", "poke", "SKILL.md")+"\n", "", "status")
	poke("", exitOK, "Claude Code, user scope:\n  ok  MCP server  registered as "+exe+" mcp\n", "", "status", "claude", "--scope", "user")
	poke("", exitError, "", "Nothing was changed", "uninstall", "claude")
	poke("yes\n", exitOK, "Remove Claude Code's MCP server poke: claude mcp remove --scope user poke\n", "", "uninstall", "claude")
	if b, _ := os.ReadFile(settings); string(b) != theirs {
		t.Errorf("after uninstall the settings are %q, want %q", b, theirs)
	}
	poke("", exitOK, "Nothing to change in poke's uninstall for Claude Code, user scope.\n", "", "uninstall", "claude")
}
