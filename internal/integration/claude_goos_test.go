package integration

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/config"
)

// On Windows, rapt's directories and binary, as config.Resolve and
// os.Executable give them.
const (
	winConfig = `C:\Users\ada\AppData\Local\rapt\config`
	winData   = `C:\Users\ada\AppData\Local\rapt\data`
	winExe    = `C:\Users\ada\.local\bin\rapt.exe`
)

// winRules are rapt's deny rules on Windows: Claude Code's POSIX form of
// each path, and no terminal rule.
var winRules = []string{
	"Read(//c/Users/ada/AppData/Local/rapt/config/**)", "Edit(//c/Users/ada/AppData/Local/rapt/config/**)",
	"Read(//c/Users/ada/AppData/Local/rapt/data/**)", "Edit(//c/Users/ada/AppData/Local/rapt/data/**)",
	"Edit(//c/Users/ada/.local/bin/rapt.exe)",
}

func winClaude() Claude {
	return Claude{GOOS: "windows", Scope: "user", Rapt: config.Paths{Config: winConfig, Data: winData}, Exe: winExe}
}

// TestRuleWindows (os-audit W11): a rule names a Windows path in Claude
// Code's POSIX form, the drive letter lower-cased; elsewhere a path is
// taken as it is.
func TestRuleWindows(t *testing.T) {
	tests := []struct{ goos, path, want string }{
		{"windows", winConfig, "//c/Users/ada/AppData/Local/rapt/config"},
		{"windows", `D:/rapt/data`, "//d/rapt/data"},
		{"windows", `c:\Rapt`, "//c/Rapt"},
		{"linux", "/home/ada/.config/rapt", "//home/ada/.config/rapt"},
		{"darwin", `/Users/ada/rapt\x`, `//Users/ada/rapt\x`},
	}
	for _, tt := range tests {
		if got := (Claude{GOOS: tt.goos}).rule(tt.path); got != tt.want {
			t.Errorf("rule on %s of %s = %s, want %s", tt.goos, tt.path, got, tt.want)
		}
	}
}

// TestListsWindows (W11, W16): on Windows rapt adds only its deny rules, in
// //c/… form and without a terminal rule, and no sandbox list or setting,
// in an install and in a rapt ui pane's settings, with Strict or without.
func TestListsWindows(t *testing.T) {
	c := winClaude()
	if l := c.lists(); len(l) != 1 || l[0][0] != "permissions.deny" || !slices.Equal(l[0][1].([]string), winRules) {
		t.Errorf("lists on Windows: %q, want only permissions.deny %q", l, winRules)
	}
	for _, strict := range []bool{false, true} {
		c.Strict = strict
		var s map[string]map[string]any
		if err := json.Unmarshal([]byte(c.Session()), &s); err != nil {
			t.Fatal(err)
		}
		if _, sb := s["sandbox"]; sb || len(s) != 1 || len(s["permissions"]["deny"].([]any)) != len(winRules) {
			t.Errorf("session settings on Windows (strict %v): %s", strict, c.Session())
		}
		for _, k := range [][2]any{{"sandbox.enabled"}, {"sandbox.allowUnsandboxedCommands"}, {"sandbox.failIfUnavailable"}} {
			if c.sets(k[0].(string)) {
				t.Errorf("an install on Windows sets %s", k[0])
			}
		}
	}
}

// TestPathsWindows (W12): paths checks the rules' form, so a Windows path
// passes; a pattern character, or a path not on a drive letter, which has
// no documented rule form, is refused.
func TestPathsWindows(t *testing.T) {
	if err := winClaude().paths(); err != nil {
		t.Errorf("paths on Windows: %v", err)
	}
	for _, x := range []struct{ config, want string }{
		{`C:\Users\ada\rapt[x]\config`, `holds a character Claude Code's rules read as a pattern (* ? [ ] { }), so`},
		{`C:\Users\{ada}\config`, "read as a pattern"},
		{`\\server\share\rapt\config`, `is not on a drive letter, the only Windows form Claude Code's rules are documented for`},
		{`rapt\config`, "is not on a drive letter"},
	} {
		c := winClaude()
		c.Rapt.Config = x.config
		if err := c.paths(); err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("paths with %s: %v, want %q", x.config, err, x.want)
		}
	}
	c := winClaude()
	c.GOOS = "linux"
	if err := c.paths(); err == nil || !strings.Contains(err.Error(), `(* ? [ ] { } \)`) {
		t.Errorf("paths on Linux with a \\: %v", err)
	}
}

// TestSamePath (W17): on Windows two paths are the same in any case and
// with \ or /, as git and Go print them; elsewhere only when equal.
func TestSamePath(t *testing.T) {
	tests := []struct {
		goos, a, b string
		want       bool
	}{
		{"windows", `C:\Users\ada\repo`, `C:/Users/ada/repo`, true},
		{"windows", `c:\users\ADA\Repo\`, `C:\Users\ada\repo`, true},
		{"windows", `C:\Users\ada\repo\sub`, `C:\Users\ada\repo`, false},
		{"windows", `D:\Users\ada\repo`, `C:\Users\ada\repo`, false},
		{"linux", "/home/ada/Repo", "/home/ada/repo", false},
		{"darwin", "/Users/ada/repo", "/Users/ada/repo", true},
	}
	for _, tt := range tests {
		if got := samePath(tt.goos, tt.a, tt.b); got != tt.want {
			t.Errorf("samePath(%s, %s, %s) = %v, want %v", tt.goos, tt.a, tt.b, got, tt.want)
		}
	}
	s := server{Command: `c:/users/ada/.local/bin/RAPT.EXE`, Args: []string{"mcp"}}
	if c := winClaude(); !c.ours(s) {
		t.Errorf("on Windows %s is not this rapt, %s", s, c.Exe)
	}
	linux := winClaude()
	if linux.GOOS = "linux"; linux.ours(s) {
		t.Errorf("on Linux %s is this rapt, %s", s, linux.Exe)
	}
}

// TestInstallWindows (W11, W15, W16, MCP): an install on Windows writes the
// //c/… deny rules and nothing of the sandbox, refuses --strict and a
// project install below the repo's root, finds its MCP server under
// Claude Code's project key in another case and form, and status and
// uninstall work on it. Here on Linux a Windows path is one relative file
// name, so the test runs in a temp directory, where those files land.
func TestInstallWindows(t *testing.T) {
	c, ran := fakeClaude(t, "project")
	t.Chdir(t.TempDir())
	c.GOOS, c.Rapt, c.Exe, c.Managed = "windows", config.Paths{Config: winConfig, Data: winData}, winExe, `C:\Program Files\ClaudeCode`
	writeFile(t, c.Exe, "")
	if err := os.MkdirAll(c.HomeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	run := c.Run
	c.Run = func(ctx context.Context, dir string, args ...string) error {
		return run(ctx, strings.ToUpper(strings.ReplaceAll(dir, "/", `\`)), args...) // the key as Windows might write it
	}

	c.Strict = true
	refused(t, c, ran, noStrict)
	c.Strict = false
	root := c.Root
	c.Cwd = filepath.Join(root, "sub")
	refused(t, c, ran, "on Windows Claude Code reads .claude/settings.local.json in the folder it starts in, not the repo's root: run this in "+root+", and start claude there")
	if c.GOOS = "linux"; c.below() {
		t.Error("on Linux an install below the root counts as below it")
	}
	c.GOOS, c.Cwd = "windows", strings.ToUpper(root) // the root, as typed

	p := plan(t, c, true, `+       "Read(//c/Users/ada/AppData/Local/rapt/config/**)",`, `+       "Edit(//c/Users/ada/.local/bin/rapt.exe)"`,
		"Note: "+NoSandbox+".\n", "Register rapt's MCP server: claude mcp add --scope local rapt -- "+winExe+" mcp")
	if strings.Contains(p.Text, `"sandbox"`) || strings.Contains(p.Text, "the sandbox") || strings.Contains(p.Text, "/dev/") {
		t.Errorf("the plan on Windows names the sandbox or a terminal:\n%s", p.Text)
	}
	apply(t, p)
	o, err := parse([]byte(readFile(t, c.Settings())))
	if err != nil {
		t.Fatal(err)
	}
	if l, _ := strs(lookup(o, "permissions.deny")); !slices.Equal(l, winRules) || lookup(o, "sandbox") != nil {
		t.Errorf("the settings on Windows:\n%s", readFile(t, c.Settings()))
	}

	checks, ready := c.Status()
	for i, want := range []string{"registered as " + winExe + " mcp", "5 of rapt's 5 in " + c.Settings(), "Claude Code has no sandbox on native Windows: Bash and PowerShell commands run unsandboxed",
		"SKILL.md", "each Claude pane gets rapt's deny rules with --settings; Windows has no sandbox"} {
		if checks[i].Detail != want && !strings.HasSuffix(checks[i].Detail, want) || checks[i].OK == (i == 2) {
			t.Errorf("status %s: %v %s, want %q", checks[i].Name, checks[i].OK, checks[i].Detail, want)
		}
	}
	pic := c.Picture(checks, ready)
	t.Logf("the picture on Windows:\n%s", pic)
	flat := strings.Join(strings.Fields(pic), " ")
	for _, want := range []string{windowsGaps, "Optional: stronger protection (rapt works without it)\n" + wslFix,
		"Enforced on this system:\n  - Claude Code's deny rules, in each rapt ui pane and in the sessions the\n    project-scope install covers: they keep"} {
		if !strings.Contains(pic, want) {
			t.Errorf("the picture lacks %q", want)
		}
	}
	for _, want := range []string{`off its binary. Not enforced`, `only from C:\Program Files\ClaudeCode\managed-settings.json and managed-settings.d\: it`} {
		if !strings.Contains(flat, want) {
			t.Errorf("the picture lacks %q", want)
		}
	}
	for _, not := range []string{"The sandbox,", "terminal devices", "with the sandbox or without it", "can turn the sandbox off"} {
		if strings.Contains(pic, not) {
			t.Errorf("the picture on Windows says %q", not)
		}
	}
	if p := plan(t, c, true); !p.Empty() {
		t.Errorf("a second install plans:\n%s", p.Text)
	}

	c.Cwd = filepath.Join(root, "sub") // status reads the file Claude Code reads there
	if checks, _ := c.Status(); checks[1].OK || checks[1].Detail != "0 of rapt's 5 in "+filepath.Join(root, "sub", ".claude", "settings.local.json") {
		t.Errorf("status below the root: %+v", checks[1])
	}
	apply(t, plan(t, c, false, `-       "Read(//c/Users/ada/AppData/Local/rapt/config/**)",`, "Remove Claude Code's MCP server rapt: claude mcp remove --scope local rapt"))
	if o, _ := parse([]byte(readFile(t, c.Settings()))); lookup(o, "permissions") != nil {
		t.Errorf("after uninstall: %s", readFile(t, c.Settings()))
	}
}

// TestReducedWindows (W16): the one line said where the sandbox can't run
// names Windows there; elsewhere it is as before.
func TestReducedWindows(t *testing.T) {
	for goos, want := range map[string]string{"windows": "no sandbox on Windows: reduced protection — see 'rapt integration status'", "linux": Unavailable, "darwin": Unavailable} {
		if got := (Claude{GOOS: goos}).Reduced(); got != want {
			t.Errorf("Reduced on %s = %q, want %q", goos, got, want)
		}
	}
	c := winClaude()
	c.Probe = func() error { return nil } // never asked: Windows has no sandbox
	if err := c.Ready(); err != ErrWindows {
		t.Errorf("Ready on Windows: %v", err)
	}
	c.Home, c.Managed = t.TempDir(), t.TempDir() // sandbox settings mean nothing without one
	writeFile(t, filepath.Join(c.Managed, "managed-settings.json"), `{"sandbox": {"enabled": false, "allowUnsandboxedCommands": true}}`)
	if why, _, ready := c.Sandbox(true); len(why) > 0 || ready != ErrWindows {
		t.Errorf("a rapt ui pane on Windows: %q (%v), want only the missing sandbox", why, ready)
	}
}
