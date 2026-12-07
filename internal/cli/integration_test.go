package cli

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/integration"
)

// TestIntegration runs 'rapt integration' on a temp HOME, with a claude,
// bwrap and socat on PATH that only record what they are asked, and a rapt
// binary in no temp directory: install shows the diff, writes only once yes
// is typed on a terminal, and changes nothing a second time; status
// reports; uninstall gives the settings back. Flags go before or after
// claude.
func TestIntegration(t *testing.T) {
	bin, home, repo := realTempDir(t), realTempDir(t), realTempDir(t) // the binary has one path: 7 deny rules
	exe := filepath.Join(home, "bin", "rapt")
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
add) printf '{"mcpServers":{"rapt":{"type":"stdio","command":"%s","args":["mcp"]}}}' "$7" > "$HOME/.claude.json" ;;
remove) printf '{"mcpServers":{}}' > "$HOME/.claude.json" ;;
esac`,
		"bwrap": `[ -f "` + filepath.Join(bin, "bwrap-fails") + `" ] && { echo "bwrap: setting up uid map: Permission denied" >&2; exit 1; }; exit 0`, "socat": "",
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
	vars := map[string]string{"HOME": home, "USERPROFILE": home, "RAPT_HOME": filepath.Join(home, "rapt")}
	rapt := func(typed string, wantCode int, wantOut, wantErr string, args ...string) string {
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
			t.Fatalf("rapt integration %s: code %d\nstdout:\n%s\nstderr: %s\nwant code %d, stdout with %q, stderr with %q", strings.Join(args, " "), code, out.String(), errOut.String(), wantCode, wantOut, wantErr)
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

	// The default scope is the project: this repo's local settings.
	local := filepath.Join(repo, ".claude", "settings.local.json")
	out := rapt("", exitOK, "rapt's install for Claude Code, project scope would change:\n"+local+" (a backup goes to ", "", "install", "--dry-run", "claude")
	if !strings.Contains(out, "Register rapt's MCP server: claude mcp add --scope local rapt -- ") || strings.Contains(out, "every Claude Code session") {
		t.Errorf("the default install:\n%s", out)
	}

	// --scope user says it covers every session.
	out = rapt("", exitOK, "rapt's install for Claude Code, user scope would change:\n"+settings+" (a backup goes to "+filepath.Join(home, "rapt", "config", "backups", "settings.json-"), "",
		"install", "--dry-run", "--scope", "user", "claude")
	if !strings.Contains(out, "\n  {\n-   \"theme\": \"dark\"\n+   \"theme\": \"dark\",\n+   \"permissions\": {\n") {
		t.Errorf("the dry run shows no diff")
	}
	t.Logf("rapt integration install --dry-run --scope user claude\n%s", out)
	for _, want := range []string{"Note: --scope user changes every Claude Code session you start, in any directory.\n", "Register rapt's MCP server: claude mcp add --scope user rapt -- ",
		"This was a dry run: nothing was changed.\nClaude Code, user scope:\n  no  MCP server  rapt is not registered at user scope\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("the dry run does not say %q", want)
		}
	}
	if strings.Contains(out, "\"sandbox\"") || strings.Contains(out, "failIfUnavailable") || strings.Contains(out, "Enforced on this system") {
		t.Errorf("a user install sets the sandbox, or prints status's picture:\n%s", out)
	}
	rapt("", exitError, "", "--strict is for --scope project only: rapt never turns on Claude Code's sandbox for every session (rapt ui's panes have it). Nothing was changed.", "install", "--scope", "user", "claude", "--dry-run", "--strict")
	if runtime.GOOS != "windows" {
		rapt("", exitOK, `+     "failIfUnavailable": true`, "", "install", "claude", "--dry-run", "--strict")
	}
	rapt("", exitOK, "This was a dry run: nothing was changed.", "", "install", "claude", "--scope", "user", "--dry-run", "--replace")
	rapt("", exitUsage, "", "flag provided but not defined: -nope", "install", "claude", "--nope")
	unchanged()
	rapt("", exitError, "", "integration install shows the changes and reads your confirmation only on the terminal it runs in the foreground of, and this process has no controlling terminal: run 'rapt integration install --scope user claude' yourself in a terminal, not through an agent or a '!' shell. Nothing was changed", "install", "--scope", "user", "claude")
	rapt("yes please\n", exitError, "Type yes to make these changes, anything else to stop: ", "you did not type yes: nothing was changed", "install", "--scope", "user", "claude")
	rapt("yes\n", exitUsage, "", "--scope is user or project", "install", "--scope", "everything", "claude")
	rapt("yes\n", exitUsage, "", "want one argument, claude", "install", "codex")
	unchanged()

	out = rapt("yes\n", exitOK, "Done.\nClaude Code, user scope:\n  ok  MCP server  registered as ", "", "install", "--scope", "user", "claude")
	for _, want := range []string{"  ok  deny rules  7 of rapt's 7 in " + settings + "\n  ok  skill       "} {
		if !strings.Contains(out, want) {
			t.Errorf("install does not say %q:\n%s", want, out)
		}
	}
	if log, _ := os.ReadFile(filepath.Join(home, "claude.log")); !strings.HasPrefix(string(log), "mcp add --scope user rapt -- ") || strings.Count(string(log), "\n") != 1 {
		t.Errorf("claude ran %q", log)
	}
	rapt("", exitOK, "Nothing to change in rapt's install for Claude Code, user scope.\n", "", "install", "--scope", "user", "claude")
	out = rapt("", exitOK, "  ok  skill       "+filepath.Join(home, ".claude", "skills", "rapt", "SKILL.md")+"\n", "", "status", "--scope", "user")
	gate := "  ok  claude-gate on: no hook file here could answer its dialog in a rapt ui pane\n" // on by default (TestGateCheck)
	if runtime.GOOS == "windows" {
		gate = ""
	}
	if !strings.Contains(out, "  ok  rapt ui     each Claude pane gets rapt's rules with --settings, and the sandbox starts\n"+gate+"Enforced on this system:\n") || strings.Contains(out, "Optional") {
		t.Errorf("status where the sandbox works:\n%s", out)
	}
	rapt("", exitOK, "Claude Code, user scope:\n  ok  MCP server  registered as "+exe+" mcp\n", "", "status", "claude", "--scope", "user")
	if strings.Contains(out, "  sandbox ") || !strings.Contains(out, "Outside rapt ui's panes rapt doesn't turn on Claude Code's sandbox") {
		t.Errorf("status of a user install:\n%s", out)
	}
	saved, _ := os.ReadFile(settings)
	if err := os.WriteFile(settings, bytes.Replace(saved, []byte(`"theme": "dark",`), []byte(`"theme": "dark", "sandbox": {"excludedCommands": ["docker *"]},`), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	rapt("", exitOK, "  ok  rapt ui     each Claude pane gets rapt's rules with --settings, and the sandbox starts\n                  warning: "+settings+` sets sandbox.excludedCommands to ["docker *"], which runs those commands outside the sandbox`+"\n", "", "status", "--scope", "user")
	if err := os.WriteFile(settings, saved, 0o644); err != nil {
		t.Fatal(err)
	}
	rapt("", exitOK, "Claude Code, project scope:\n", "", "status")
	Run(context.Background(), []string{"experiment", "off", "claude-gate"}, Env{Stdout: io.Discard, Stderr: io.Discard, Getenv: func(k string) string { return vars[k] }})
	if out := rapt("", exitOK, "", "", "status", "--scope", "user"); strings.Contains(out, "claude-gate") {
		t.Errorf("status with claude-gate off:\n%s", out)
	}

	// Where the sandbox can't start, install still works and says nothing
	// of it; status shows the picture and the optional fix. On macOS
	// rapt only looks sandbox-exec up: PATH then holds only the fakes.
	if err := os.WriteFile(filepath.Join(bin, "bwrap-fails"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	why, path := "'bwrap --ro-bind / / --dev /dev true' fails: bwrap: setting up uid map: Permission denied", os.Getenv("PATH")
	if runtime.GOOS == "darwin" {
		why = `exec: "sandbox-exec": executable file not found in $PATH`
		t.Setenv("PATH", bin)
	}
	out = rapt("yes\n", exitOK, "Done.\n", "", "install", "claude")
	if strings.Contains(out, "Note: sandbox") || strings.Contains(out, "reduced protection") || strings.Contains(out, "  sandbox ") || strings.Contains(out, "sudo") || strings.Contains(out, "Optional") {
		t.Errorf("install where the sandbox can't start:\n%s", out)
	}
	out = rapt("", exitOK, "Not enforced on this system (reduced protection):\n", "", "status")
	t.Logf("rapt integration status, the sandbox failing:\n%s", out)
	for _, want := range []string{"  no  rapt ui     it can't run here: " + why, "\nOptional: stronger protection (rapt works without it)\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("status does not say %q", want)
		}
	}
	rapt("yes\n", exitOK, "Done.", "", "uninstall", "claude")
	if _, err := os.Stat(local); err == nil {
		b, _ := os.ReadFile(local)
		if string(b) != "{}\n" {
			t.Errorf("after the project uninstall %s holds %q", local, b)
		}
	}
	os.Remove(filepath.Join(bin, "bwrap-fails"))
	t.Setenv("PATH", path)

	rapt("", exitError, "", "Nothing was changed", "uninstall", "--scope", "user", "claude")
	rapt("yes\n", exitOK, "Remove Claude Code's MCP server rapt: claude mcp remove --scope user rapt\n", "", "uninstall", "--scope", "user", "claude")
	if b, _ := os.ReadFile(settings); string(b) != theirs {
		t.Errorf("after uninstall the settings are %q, want %q", b, theirs)
	}
	rapt("", exitOK, "Nothing to change in rapt's uninstall for Claude Code, user scope.\n", "", "uninstall", "--scope", "user", "claude")
}

// TestOSTemp: on Windows the agent's temp directory is os.TempDir only;
// /tmp and /var/tmp are Unix's.
func TestOSTemp(t *testing.T) {
	tests := []struct {
		goos, tmp string
		want      []string
	}{
		{"linux", "/tmp", []string{"/tmp", "/var/tmp"}},
		{"darwin", "/var/folders/xy/T", []string{"/var/folders/xy/T", "/tmp", "/var/tmp"}},
		{"windows", `C:\Users\ada\AppData\Local\Temp`, []string{`C:\Users\ada\AppData\Local\Temp`}},
	}
	for _, tt := range tests {
		if got := osTemp(tt.goos, tt.tmp); !slices.Equal(got, tt.want) {
			t.Errorf("osTemp(%s, %s) = %q, want %q", tt.goos, tt.tmp, got, tt.want)
		}
	}
}

// TestClaudeAtHome: Claude Code's directory is under HOME, and on Windows
// under USERPROFILE, whichever else is set; CLAUDE_CONFIG_DIR moves it but
// not the home ~ expands to. Without the home variable, the error names it.
func TestClaudeAtHome(t *testing.T) {
	home, profile, cfg, dir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	want := map[string]string{"HOME": home, "USERPROFILE": profile}[config.HomeVar()]
	tests := []struct {
		name            string
		vars            map[string]string
		claude, homeDir string
	}{
		{"both set", map[string]string{"HOME": home, "USERPROFILE": profile}, filepath.Join(want, ".claude"), want},
		{"CLAUDE_CONFIG_DIR", map[string]string{"HOME": home, "USERPROFILE": profile, "CLAUDE_CONFIG_DIR": cfg}, cfg, want},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.vars["RAPT_HOME"] = filepath.Join(dir, "rapt")
			c, err := claudeAt(context.Background(), Env{Getenv: func(k string) string { return tt.vars[k] }}, "user", dir)
			if err != nil || c.Home != tt.claude || c.HomeDir != tt.homeDir || c.State != filepath.Join(cmp.Or(tt.vars["CLAUDE_CONFIG_DIR"], want), ".claude.json") {
				t.Errorf("claudeAt: Home %s, HomeDir %s, State %s, %v; want %s and %s", c.Home, c.HomeDir, c.State, err, tt.claude, tt.homeDir)
			}
		})
	}
	other := map[string]string{"HOME": "USERPROFILE", "USERPROFILE": "HOME"}[config.HomeVar()]
	_, err := claudeAt(context.Background(), Env{Getenv: func(k string) string {
		return map[string]string{other: home, "RAPT_HOME": filepath.Join(dir, "rapt")}[k]
	}}, "user", dir)
	if want := "cannot find Claude Code's directory: " + config.HomeVar() + " is not set or not absolute"; err == nil || err.Error() != want {
		t.Errorf("claudeAt with only %s: %v, want %q", other, err, want)
	}
}

// TestClaudeRunNeedsEnviron: with no environment given, rapt never runs
// claude with its own process's, whose home is the real one.
func TestClaudeRunNeedsEnviron(t *testing.T) {
	bin, home := t.TempDir(), t.TempDir()
	mark := filepath.Join(home, "ran")
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\ntouch "+mark+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	vars := map[string]string{config.HomeVar(): home, "RAPT_HOME": filepath.Join(home, "rapt")}
	c, err := claudeAt(context.Background(), Env{Getenv: func(k string) string { return vars[k] }}, "user", home)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Run(context.Background(), home, "mcp", "list"); err == nil || !strings.Contains(err.Error(), "no environment given") {
		t.Errorf("Run with no environment: %v", err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("claude ran with rapt's own environment")
	}
}

// TestManagedDir (os-audit W14): status reads managed settings where Claude
// Code does on each OS, Windows' C:\Program Files\ClaudeCode among them.
func TestManagedDir(t *testing.T) {
	for goos, want := range map[string]string{"linux": "/etc/claude-code", "darwin": "/Library/Application Support/ClaudeCode",
		"windows": `C:\Program Files\ClaudeCode`, "freebsd": ""} {
		if got := managedDir(goos); got != want {
			t.Errorf("managedDir(%s) = %q, want %q", goos, got, want)
		}
	}
}

// TestReportWindows (W16): after an install on Windows, the checks say
// nothing of the sandbox; status's picture does.
func TestReportWindows(t *testing.T) {
	dir := t.TempDir()
	c := integration.Claude{Scope: "user", GOOS: "windows", Home: filepath.Join(dir, ".claude"), State: filepath.Join(dir, ".claude.json"),
		Rapt: config.Paths{Config: `C:\Users\ada\AppData\Local\rapt\config`, Data: `C:\Users\ada\AppData\Local\rapt\data`}, Exe: `C:\Users\ada\.local\bin\rapt.exe`}
	var out bytes.Buffer
	report(Env{Stdout: &out}, c, false)
	if strings.Contains(out.String(), "sandbox") || strings.Contains(out.String(), "reduced protection") {
		t.Errorf("report after install on Windows:\n%s", out.String())
	}
	out.Reset()
	report(Env{Stdout: &out}, c, true)
	if strings.Contains(out.String(), "  sandbox ") || !strings.Contains(out.String(), "Claude Code has no sandbox on native Windows") {
		t.Errorf("status on Windows:\n%s", out.String())
	}
}
