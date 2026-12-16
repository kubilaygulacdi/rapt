package integration

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/config"
)

// fakeClaude is rapt's install on a temp HOME, run in a repo at Root. Its
// claude records each command it runs and, as claude does, writes the MCP
// server into the state file; claude itself never runs. The sandbox probe
// passes, git runs without the user's config, and no temp directory counts
// as one the agent writes.
func fakeClaude(t *testing.T, scope string) (*Claude, *[]string) {
	t.Helper()
	// Use a physical path for the baseline fixture. A symlinked TMPDIR
	// (macOS /var) otherwise adds extra deny rules for its real path.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, root := filepath.Join(dir, "home"), filepath.Join(dir, "repo")
	c := &Claude{Scope: scope, Home: filepath.Join(home, ".claude"), HomeDir: home, State: filepath.Join(home, ".claude.json"), Root: root, Cwd: root,
		Rapt: config.Paths{Config: filepath.Join(home, ".config", "rapt"), Data: filepath.Join(home, ".local", "share", "rapt")},
		Exe:  filepath.Join(dir, "bin", "rapt"), Skill: "# rapt\n\nThe skill.\n", GOOS: "linux",
		Look: func(string) error { return nil }, Probe: func() error { return nil }}
	c.Git = func(args ...string) (string, error) { return git(c.Root, c.HomeDir, "/dev/null", args...) }
	ran := &[]string{}
	c.Run = func(_ context.Context, dir string, args ...string) error {
		*ran = append(*ran, dir+": claude "+strings.Join(args, " "))
		servers := map[string]any{}
		switch args[1] {
		case "add":
			servers["rapt"] = map[string]any{"type": "stdio", "command": args[6], "args": args[7:], "env": map[string]any{}}
		case "add-json":
			var s any
			json.Unmarshal([]byte(args[5]), &s)
			servers["rapt"] = s
		}
		st := map[string]any{"mcpServers": servers}
		if args[3] == "local" {
			st = map[string]any{"projects": map[string]any{dir: st}}
		}
		b, _ := json.Marshal(st)
		return os.WriteFile(c.State, b, 0o600)
	}
	writeFile(t, c.Exe, "")
	if err := os.MkdirAll(c.Root, 0o700); err != nil {
		t.Fatal(err)
	}
	return c, ran
}

// git runs git in dir with gitconfig as the global config and no system
// one, home as HOME and its .config as XDG_CONFIG_HOME, so the host's
// global excludes stay out, and none of the caller's GIT_ variables.
func git(dir, home, gitconfig string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "GIT_") || strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "XDG_CONFIG_HOME=")
	}), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+gitconfig, "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"))
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// mine is a user's settings, laid out as rapt lays a file out, so that
// uninstall must give back its exact bytes.
const mine = `{
  "theme": "dark",
  "permissions": {
    "allow": [
      "Bash(go test *)"
    ],
    "deny": [
      "Read(./.env)"
    ]
  },
  "sandbox": {
    "filesystem": {
      "denyRead": [
        "~/.aws"
      ]
    }
  },
  "env": {
    "EDITOR": "vim"
  }
}
`

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

func plan(t *testing.T, c *Claude, install bool, want ...string) Plan {
	t.Helper()
	f := c.Uninstall
	if install {
		f = c.Install
	}
	p, err := f()
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range want {
		if !strings.Contains(p.Text, w) {
			t.Errorf("the plan does not say %q:\n%s", w, p.Text)
		}
	}
	return p
}

func apply(t *testing.T, p Plan) {
	t.Helper()
	if err := p.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// status is c's checks and whether the sandbox, as installed, holds.
func status(c *Claude) ([]Check, bool) {
	checks, _ := c.Status()
	return checks, row(checks, "sandbox").OK
}

// mustStatus is c's checks.
func mustStatus(c *Claude) []Check {
	checks, _ := c.Status()
	return checks
}

// row is the check of checks named name; zero if there is none.
func row(checks []Check, name string) Check {
	if i := slices.IndexFunc(checks, func(k Check) bool { return k.Name == name }); i >= 0 {
		return checks[i]
	}
	return Check{}
}

// names are the names of checks, in order.
func names(checks []Check) []string {
	var n []string
	for _, k := range checks {
		n = append(n, k.Name)
	}
	return n
}

// refused checks that install refuses with want and changes nothing.
func refused(t *testing.T, c *Claude, ran *[]string, want string) {
	t.Helper()
	before := readFile(t, c.Settings())
	if _, err := c.Install(); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("install: %v, want %q", err, want)
	}
	if readFile(t, c.Settings()) != before || readFile(t, c.record()) != "" || len(*ran) > 0 {
		t.Errorf("a refused install changed something")
	}
}

// TestInstallUser: install merges rapt's deny rules into the user's
// settings and leaves theirs, the sandbox's among them, and adds no
// sandbox setting: that is rapt ui's panes' only; it keeps a backup in
// rapt's config directory, writes the skill and registers the server;
// again, it changes nothing; uninstall gives the file back byte for byte
// and removes the skill and the server.
func TestInstallUser(t *testing.T) {
	c, ran := fakeClaude(t, "user")
	file := filepath.Join(c.Home, "settings.json")
	writeFile(t, file, mine)
	cfg, data := c.Rapt.Config, c.Rapt.Data
	p := plan(t, c, true, file+" (a backup goes to "+filepath.Join(cfg, "backups", "settings.json-"), `-       "Read(./.env)"`, `+       "Read(./.env)",`,
		`+       "Read(/`+cfg+`/**)",`, `+       "Edit(//dev/pts/**)",`, `+       "Edit(/`+c.Exe+`)"`,
		"Note: --scope user changes every Claude Code session you start, in any directory.",
		"Write the skill "+filepath.Join(c.Home, "skills", "rapt", "SKILL.md"), "Register rapt's MCP server: claude mcp add --scope user rapt -- "+c.Exe+" mcp",
		"Record what rapt added in "+filepath.Join(cfg, "claude-integration.json"), "Make "+data+" (0700)")
	t.Logf("install plan:\n%s", p.Text)
	if strings.Contains(p.Text, "failIfUnavailable") || strings.Contains(p.Text, "reduced protection") || strings.Contains(p.Text, "enabled") ||
		strings.Contains(p.Text, "Unsandboxed") || strings.Contains(p.Text, "+         \"") || strings.Contains(p.Text, Unboxed) || p.Notice != "" {
		t.Errorf("a user install speaks of the sandbox or changes it:\n%s", p.Text)
	}
	if readFile(t, file) != mine || readFile(t, c.record()) != "" || len(*ran) > 0 {
		t.Fatal("planning changed something")
	}
	apply(t, p)

	o, err := parse([]byte(readFile(t, file)))
	if err != nil {
		t.Fatal(err)
	}
	orig, _ := parse([]byte(mine))
	for _, k := range []string{"theme", "env", "permissions.allow", "sandbox"} {
		if string(lookup(o, k)) != string(lookup(orig, k)) {
			t.Errorf("%s changed: %s, was %s", k, lookup(o, k), lookup(orig, k))
		}
	}
	var edits []string
	for _, e := range c.exes() {
		edits = append(edits, "Edit(/"+e+")")
	}
	for path, want := range map[string][]string{
		"permissions.deny": append([]string{"Read(./.env)", "Read(/" + cfg + "/**)", "Edit(/" + cfg + "/**)", "Read(/" + data + "/**)", "Edit(/" + data + "/**)",
			"Read(//dev/pts/**)", "Edit(//dev/pts/**)"}, edits...),
		"sandbox.filesystem.denyRead": {"~/.aws"},
	} {
		if got, _ := strs(lookup(o, path)); !slices.Equal(got, want) {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	for _, path := range []string{"sandbox.enabled", "sandbox.allowUnsandboxedCommands", "sandbox.failIfUnavailable", "sandbox.filesystem.denyWrite", "sandbox.filesystem.disabled"} {
		if got := lookup(o, path); got != nil {
			t.Errorf("a user install sets %s to %s", path, got)
		}
	}
	if a, _ := c.added(); len(a.Set) > 0 || len(a.Lists) != 1 {
		t.Errorf("the record: %+v", a)
	}
	baks, _ := filepath.Glob(filepath.Join(cfg, "backups", "settings.json-*"))
	if next, _ := filepath.Glob(file + "*"); len(baks) != 1 || readFile(t, baks[0]) != mine || len(next) != 1 {
		t.Errorf("backups %v, files next to the settings %v; want one backup in rapt's config directory, holding the old file", baks, next)
	}
	if got := readFile(t, c.skill()); !strings.HasPrefix(got, "---\nname: rapt\ndescription: ") || !strings.HasSuffix(got, "---\n\n"+c.Skill) {
		t.Errorf("the skill:\n%s", got)
	}
	if want := []string{c.Root + ": claude mcp add --scope user rapt -- " + c.Exe + " mcp"}; !slices.Equal(*ran, want) {
		t.Errorf("ran %q, want %q", *ran, want)
	}
	for p, want := range map[string]os.FileMode{c.record(): 0o600, baks[0]: 0o600, cfg: 0o700 | os.ModeDir, data: 0o700 | os.ModeDir} {
		if st, err := os.Stat(p); err != nil || st.Mode() != want {
			t.Errorf("%s: %v (%v), want %v", p, st.Mode(), err, want)
		}
	}
	checks, sandboxed := status(c)
	for _, k := range checks {
		if !k.OK {
			t.Errorf("status %s: %s", k.Name, k.Detail)
		}
	}
	if sandboxed || !slices.Equal(names(checks), []string{"MCP server", "deny rules", "skill", "rapt ui"}) {
		t.Errorf("status: %v, sandboxed %v", checks, sandboxed)
	}

	// Idempotent.
	if p := plan(t, c, true); !p.Empty() {
		t.Errorf("a second install plans:\n%s", p.Text)
	}

	// Uninstall gives the file back, byte for byte.
	p = plan(t, c, false, "-       \"Read(/"+cfg+"/**)\",", "Remove the skill", "Remove Claude Code's MCP server rapt: claude mcp remove --scope user rapt", "Forget rapt's record")
	t.Logf("uninstall plan:\n%s", p.Text)
	apply(t, p)
	if got := readFile(t, file); got != mine {
		t.Errorf("after uninstall the settings are\n%s\nwant\n%s", got, mine)
	}
	if _, err := os.Stat(filepath.Dir(c.skill())); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the skill's directory is still there: %v", err)
	}
	if (*ran)[len(*ran)-1] != c.Root+": claude mcp remove --scope user rapt" || readFile(t, c.record()) != "{}" {
		t.Errorf("ran %q, record %q", *ran, readFile(t, c.record()))
	}
	if p := plan(t, c, false); !p.Empty() {
		t.Errorf("a second uninstall plans:\n%s", p.Text)
	}
}

// TestInstallKeepsTheirs: a rule the user had is neither added again nor
// removed, their sandbox settings stay as they are, and what rapt can't
// merge into is refused.
func TestInstallKeepsTheirs(t *testing.T) {
	c, _ := fakeClaude(t, "user")
	file := filepath.Join(c.Home, "settings.json")
	theirs := "{\n  \"permissions\": {\n    \"deny\": [\n      \"Read(/" + c.Rapt.Config + "/**)\"\n    ]\n  },\n  \"sandbox\": {\n    \"enabled\": false\n  }\n}\n"
	writeFile(t, file, theirs)
	if p := plan(t, c, true); strings.Contains(p.Text, "Note: sandbox") || strings.Contains(p.Text, "+     \"") || strings.Contains(p.Text, "-     \"") {
		t.Errorf("the plan speaks of the sandbox:\n%s", p.Text)
	} else {
		apply(t, p)
	}
	o, _ := parse([]byte(readFile(t, file)))
	if l, _ := strs(lookup(o, "permissions.deny")); len(l) != len(c.lists()[0][1].([]string)) || string(lookup(o, "sandbox")) != `{
    "enabled": false
  }` {
		t.Errorf("deny %q, sandbox %s", l, lookup(o, "sandbox"))
	}
	if checks, _ := status(c); row(checks, "sandbox").Name != "" || !row(checks, "rapt ui").OK {
		t.Errorf("status: %+v", checks)
	}
	apply(t, plan(t, c, false))
	o, _ = parse([]byte(readFile(t, file)))
	if l, _ := strs(lookup(o, "permissions.deny")); len(l) != 1 || string(lookup(o, "sandbox.enabled")) != "false" || lookup(o, "sandbox.allowUnsandboxedCommands") != nil {
		t.Errorf("after uninstall: %s", readFile(t, file))
	}

	for name, c2 := range map[string]struct{ settings, skill, want string }{
		"unparseable": {"{\n  \"theme\": \"dark\",\n}\n", "", "settings.json is not valid JSON"},
		"deny string": {"{\"permissions\": {\"deny\": \"Read(x)\"}}\n", "", "permissions: it is not a list of strings"},
		"their skill": {"{}\n", "---\nname: rapt\n---\nMine.\n", "is there and is not rapt's: move it away first"},
	} {
		c, ran := fakeClaude(t, "user")
		writeFile(t, c.Settings(), c2.settings)
		if c2.skill != "" {
			writeFile(t, c.skill(), c2.skill)
		}
		t.Run(name, func(t *testing.T) { refused(t, c, ran, c2.want) })
	}
}

// TestInstallProject: --scope project writes only the repo's local
// settings, with rapt's deny rules and no sandbox setting, and skill, and
// registers the server at claude's local scope from the repo; status reads
// the repo's shared settings too, for the rapt ui row.
func TestInstallProject(t *testing.T) {
	c, ran := fakeClaude(t, "project")
	apply(t, plan(t, c, true, filepath.Join(c.Root, ".claude", "settings.local.json")+" (a backup goes to ", "\n+ {",
		"Write the skill "+filepath.Join(c.Root, ".claude", "skills", "rapt", "SKILL.md")))
	if want := []string{c.Root + ": claude mcp add --scope local rapt -- " + c.Exe + " mcp"}; !slices.Equal(*ran, want) {
		t.Errorf("ran %q, want %q", *ran, want)
	}
	if _, err := os.Stat(c.Home); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a project install touched %s: %v", c.Home, err)
	}
	if o, _ := parse([]byte(readFile(t, c.Settings()))); lookup(o, "sandbox") != nil || lookup(o, "permissions.deny") == nil {
		t.Errorf("a project install's settings:\n%s", readFile(t, c.Settings()))
	}
	checks, _ := status(c)
	if !slices.Equal(names(checks), []string{"MCP server", "deny rules", "skill", "rapt ui"}) || slices.ContainsFunc(checks, func(k Check) bool { return !k.OK }) {
		t.Errorf("status: %+v", checks)
	}
	writeFile(t, filepath.Join(c.Root, ".claude", "settings.json"), "{\"sandbox\": {\"filesystem\": {\"allowRead\": [\"~/.config/rapt\"]}}}\n")
	if checks, _ := status(c); row(checks, "rapt ui").OK || !strings.Contains(row(checks, "rapt ui").Detail, "re-opens reading inside rapt's directories") {
		t.Errorf("status with the repo re-opening rapt's directory: %+v", checks)
	}
}

// TestStatus: what status says when parts are missing.
func TestStatus(t *testing.T) {
	c, _ := fakeClaude(t, "user")
	checks, _ := c.Status()
	rules := 6 + len(c.exes()) // its directories and the terminals, read and edit; the binary, also by its real path (macOS: /private/var)
	for i, want := range []string{"rapt is not registered at user scope", fmt.Sprintf("0 of rapt's %d in %s", rules, filepath.Join(c.Home, "settings.json")), "SKILL.md is missing"} {
		if checks[i].OK || !strings.Contains(checks[i].Detail, want) {
			t.Errorf("check %d: %+v, want %q", i, checks[i], want)
		}
	}
	apply(t, plan(t, c, true))
	c.Look = func(f string) error { return map[string]error{"socat": errors.New("not found")}[f] }
	writeFile(t, c.State, `{"mcpServers": {"rapt": {"command": "/gone/rapt", "args": ["mcp"]}}}`)
	checks, _ = c.Status()
	if ui := row(checks, "rapt ui"); ui.OK || !strings.Contains(ui.Detail, "it can't run here: socat not on PATH; Claude Code's sandbox needs bubblewrap and socat") ||
		checks[0].Detail != "registered as /gone/rapt mcp; that binary is missing; this rapt is "+c.Exe {
		t.Errorf("status: %+v", checks)
	}
	if c.GOOS = "darwin"; !slices.Contains(c.lists()[0][1].([]string), "Edit(//dev/ttys*)") {
		t.Errorf("macOS rules: %q", c.lists()[0][1])
	}
}

// sandboxedProject is a project install with --strict, whose settings
// turn the sandbox on with rapt's lists; c is no longer Strict, so status
// finds it by its record.
func sandboxedProject(t *testing.T) *Claude {
	t.Helper()
	c, _ := fakeClaude(t, "project")
	c.Strict = true
	apply(t, plan(t, c, true))
	c.Strict = false
	if _, ok := status(c); !ok {
		t.Fatal("setup: status should be ok after install")
	}
	return c
}

// TestReviewStatusMissesRepoUndo (review of PR #24): status said "sandbox
// on" (and rapt ui showed no warning) while settings Claude Code reads
// undid it. Now each one is named, with its file and key.
func TestReviewStatusMissesRepoUndo(t *testing.T) {
	for name, x := range map[string]struct{ file, settings, want string }{
		// JSON.parse keeps the last value: Claude Code sees enabled=false.
		"duplicate key turns it off": {"repo", `{"sandbox": {"enabled": true, "enabled": false}}`, `can't be read or parsed (key "enabled" is there twice)`},
		"top-level duplicate":        {"repo", `{"model": "x", "model": "x", "sandbox": {"enabled": false}}`, `can't be read or parsed (key "model" is there twice)`},
		"allowRead re-opens the key": {"repo", `{"sandbox": {"filesystem": {"allowRead": ["~/.config/rapt/key.pem"]}}}`, `sets sandbox.filesystem.allowRead to ["~/.config/rapt/key.pem"], which re-opens reading inside rapt's directories`},
		"excludedCommands":           {"repo", `{"sandbox": {"excludedCommands": ["python3 *"]}}`, `sets sandbox.excludedCommands to ["python3 *"], which runs those commands outside the sandbox`},
		"filesystem disabled":        {"user", `{"sandbox": {"filesystem": {"disabled": true}}}`, `sets sandbox.filesystem.disabled to true, which turns filesystem isolation off`},
		"unsandboxed retry":          {"local", `{"sandbox": {"allowUnsandboxedCommands": true}}`, `sets sandbox.allowUnsandboxedCommands to true, which lets a command retry outside the sandbox`},
		"the working directory":      {"cwd", `{"sandbox": {"enabled": false}}`, filepath.Join("sub", ".claude", "settings.json") + " sets sandbox.enabled to false"},
		"managed settings":           {"managed", `{"sandbox": {"enabled": false}}`, "managed-settings.json sets sandbox.enabled to false"},
	} {
		t.Run(name, func(t *testing.T) {
			c := sandboxedProject(t)
			c.Cwd, c.Managed = filepath.Join(c.Root, "sub"), filepath.Join(t.TempDir(), "etc")
			f := map[string]string{"repo": filepath.Join(c.Root, ".claude", "settings.json"), "user": filepath.Join(c.Home, "settings.json"),
				"cwd": filepath.Join(c.Cwd, ".claude", "settings.json"), "managed": filepath.Join(c.Managed, "managed-settings.json")}[x.file]
			if x.file == "local" {
				o, _ := parse([]byte(readFile(t, c.Settings())))
				edit(o, "sandbox.allowUnsandboxedCommands", func(json.RawMessage) (json.RawMessage, error) { return marshal(true), nil })
				x.settings, f = string(format(o, nil)), c.Settings()
			}
			writeFile(t, f, x.settings)
			if checks, ok := status(c); ok || !strings.Contains(row(checks, "sandbox").Detail, x.want) {
				t.Errorf("status with %s:\n%s\nsays %+v, want sandbox not ok, with %q", f, x.settings, row(checks, "sandbox"), x.want)
			}
		})
	}
}

// TestReviewSandboxFailOpen (review of PR #24, then integration-004): the
// sandbox is used where it works and never required. Only a project
// install with --strict sets the sandbox, with sandbox.failIfUnavailable;
// --strict at user scope is refused. Where the sandbox can't run, install
// still goes ahead, and status says why, with the optional fix for this
// system.
func TestReviewSandboxFailOpen(t *testing.T) {
	userns := func() error {
		return fmt.Errorf("'bwrap --ro-bind / / --dev /dev true' fails: bwrap: setting up uid map: Permission denied; %w", ErrUserns)
	}
	fail := func(c *Claude) string {
		o, _ := parse([]byte(readFile(t, c.Settings())))
		return string(lookup(o, "sandbox.failIfUnavailable"))
	}
	t.Run("only with strict", func(t *testing.T) {
		c, _ := fakeClaude(t, "project")
		apply(t, plan(t, c, true))
		if o, _ := parse([]byte(readFile(t, c.Settings()))); lookup(o, "sandbox") != nil {
			t.Errorf("a project install without --strict sets the sandbox:\n%s", readFile(t, c.Settings()))
		}
		c.Strict = true
		apply(t, plan(t, c, true, "Note: --strict turns on Claude Code's sandbox in the sessions "+c.Settings()+" covers, with sandbox.failIfUnavailable: there Claude Code refuses to start"))
		o, _ := parse([]byte(readFile(t, c.Settings())))
		if fail(c) != "true" || string(lookup(o, "sandbox.enabled")) != "true" || string(lookup(o, "sandbox.allowUnsandboxedCommands")) != "false" {
			t.Errorf("install --strict:\n%s", readFile(t, c.Settings()))
		}
		if l, _ := strs(lookup(o, "sandbox.filesystem.denyRead")); !slices.Equal(l, []string{c.Rapt.Config, c.Rapt.Data}) {
			t.Errorf("install --strict: denyRead %q", l)
		}
		c.Strict = false // the record keeps it
		if p := plan(t, c, true); !p.Empty() {
			t.Errorf("again without --strict, install plans:\n%s", p.Text)
		}
		apply(t, plan(t, c, false))
		if readFile(t, c.Settings()) != "{}\n" {
			t.Errorf("uninstall leaves %s", readFile(t, c.Settings()))
		}
		u, ran := fakeClaude(t, "user")
		u.Strict = true
		refused(t, u, ran, noStrictUser)
	})
	t.Run("the probe fails", func(t *testing.T) {
		c, _ := fakeClaude(t, "user")
		c.Probe = userns
		p := plan(t, c, true)
		if strings.Contains(p.Text, "apparmor") || strings.Contains(p.Text, "sudo") || strings.Contains(p.Text, "Note: sandbox") || strings.Contains(p.Text, "reduced protection") {
			t.Errorf("install without --strict speaks of the sandbox:\n%s", p.Text)
		}
		apply(t, p)
		checks, ready := c.Status()
		if ui := row(checks, "rapt ui"); ui.OK || !strings.Contains(ui.Detail, "it can't run here: 'bwrap --ro-bind / / --dev /dev true' fails: bwrap: setting up uid map: Permission denied") || !errors.Is(ready, ErrUserns) {
			t.Errorf("status: %+v, %v", checks, ready)
		}
		pic := c.Picture(checks, ready)
		for _, want := range []string{"Not enforced on this system (reduced protection):", "a script the\n    agent runs (python, node, grep -r) can read key.pem",
			"The guard left is Claude Code's own permission\n    prompt", "Optional: stronger protection (rapt works without it)\n", "\nsudo apparmor_parser -r /etc/apparmor.d/bwrap\n"} {
			if !strings.Contains(pic, want) {
				t.Errorf("status does not say %q:\n%s", want, pic)
			}
		}
		c.Strict = true
		plan(t, c, false) // nothing recorded yet for strict; a strict install shows the fix
		c2, _ := fakeClaude(t, "project")
		c2.Probe, c2.Strict = userns, true
		plan(t, c2, true, "Warning: the sandbox can't start on this machine", "Claude Code will refuse to start in this scope until it can.", "\nprofile bwrap /usr/bin/bwrap flags=(unconfined) {\n  userns,\n")
	})
	t.Run("the sandbox works", func(t *testing.T) {
		c := zzInstalled(t, "user")
		checks, ready := c.Status()
		if pic := c.Picture(checks, ready); ready != nil || strings.Contains(pic, "Optional") || strings.Contains(pic, "reduced protection") ||
			!strings.Contains(pic, "  - The sandbox, in each rapt ui pane: it holds every Bash command") ||
			!strings.Contains(pic, "Not enforced:\n  - Outside rapt ui's panes rapt doesn't turn on Claude Code's sandbox: there a\n    script the agent runs") {
			t.Errorf("status where the sandbox works (%v):\n%s", ready, pic)
		}
		c = sandboxedProject(t)
		checks, ready = c.Status()
		if pic := c.Picture(checks, ready); !strings.Contains(pic, "  - The sandbox, in each rapt ui pane and in the sessions the project-scope\n    install covers: it holds") ||
			strings.Contains(pic, "Outside rapt ui's panes") {
			t.Errorf("status of a --strict project where the sandbox works (%v):\n%s", ready, pic)
		}
	})
	t.Run("status on this host", func(t *testing.T) {
		if _, err := exec.LookPath("bwrap"); err != nil {
			t.Skip("no bwrap")
		}
		out, err := exec.Command("bwrap", "--ro-bind", "/", "/", "--dev", "/dev", "true").CombinedOutput()
		if err == nil {
			t.Skip("bwrap starts here")
		}
		c := zzInstalled(t, "user")
		c.Probe = func() error { return Probe(context.Background(), "linux") }
		checks, ready := c.Status()
		if ui := row(checks, "rapt ui"); ui.OK || !strings.Contains(ui.Detail, strings.TrimSpace(string(out))) {
			t.Errorf("bwrap can't start here (%s), yet status says:\n%+v", strings.TrimSpace(string(out)), ui)
		}
		b, _ := os.ReadFile("/proc/sys/kernel/apparmor_restrict_unprivileged_userns")
		if restricted := strings.TrimSpace(string(b)) == "1"; restricted != errors.Is(ready, ErrUserns) {
			t.Errorf("the restriction is on: %v; the probe says %v", restricted, ready)
		}
		t.Logf("status here: %s", row(checks, "rapt ui").Detail)
	})
}

// TestFix: the optional fix is picked by the system: the probe's error and
// /etc/os-release.
func TestFix(t *testing.T) {
	missing := fmt.Errorf("socat not on PATH; %w", ErrMissing)
	for name, x := range map[string]struct {
		goos, release string
		err           error
		want, not     string
	}{
		"ubuntu, AppArmor": {"linux", "ID=ubuntu\nID_LIKE=debian\nVERSION_ID=\"24.04\"\n", fmt.Errorf("bwrap fails; %w", ErrUserns),
			"sudo tee /etc/apparmor.d/bwrap > /dev/null <<'EOF'\nabi <abi/4.0>,\ninclude <tunables/global>\n\nprofile bwrap /usr/bin/bwrap flags=(unconfined) {\n  userns,\n  include if exists <local/bwrap>\n}\nEOF\nsudo apparmor_parser -r /etc/apparmor.d/bwrap\n", "apt-get"},
		"ubuntu, missing": {"linux", "ID=ubuntu\nID_LIKE=debian\n", missing, "\nsudo apt-get install bubblewrap socat\n", "apparmor"},
		"debian":          {"linux", "ID=debian\n", missing, "\nsudo apt-get install bubblewrap socat\n", "dnf"},
		"fedora":          {"linux", "NAME=\"Fedora Linux\"\nID=fedora\n", missing, "\nsudo dnf install bubblewrap socat\n", "apt-get"},
		"rhel-like":       {"linux", "ID=\"rocky\"\nID_LIKE=\"rhel centos fedora\"\n", missing, "\nsudo dnf install bubblewrap socat\n", "apt-get"},
		"arch":            {"linux", "ID=arch\n", missing, "\nsudo pacman -S bubblewrap socat\n", "apt-get"},
		"unknown distro":  {"linux", "ID=nixos\n", missing, "(install bubblewrap and socat with your distribution's package manager)", "apt-get"},
		"macos":           {"darwin", "", errors.New("exec: \"sandbox-exec\": executable file not found in $PATH"), "On macOS nothing needs installing", "bubblewrap"},
		"other failure":   {"linux", "ID=ubuntu\n", errors.New("bwrap: Can't mount proc on /newroot/proc: Operation not permitted"), "https://code.claude.com/docs/en/sandboxing", "apt-get"},
		"it works":        {"linux", "ID=ubuntu\n", nil, "", ""},
	} {
		c := Claude{GOOS: x.goos, OSRelease: x.release}
		fix := c.Fix(x.err)
		if !strings.Contains(fix, x.want) || x.not != "" && strings.Contains(fix, x.not) || x.err == nil && fix != "" {
			t.Errorf("%s: the fix is\n%s\nwant %q, not %q", name, fix, x.want, x.not)
		}
	}
}

// TestSession: the settings rapt ui passes each Claude pane hold install's
// rules, without failIfUnavailable unless Strict.
func TestSession(t *testing.T) {
	c, _ := fakeClaude(t, "project")
	var s struct {
		Permissions struct{ Deny []string }
		Sandbox     struct {
			Enabled                  *bool
			AllowUnsandboxedCommands *bool
			FailIfUnavailable        *bool
			Filesystem               struct {
				DenyRead, DenyWrite []string
				Disabled            *bool
			}
		}
	}
	if err := json.Unmarshal([]byte(c.Session()), &s); err != nil {
		t.Fatal(err)
	}
	sb, fs := s.Sandbox, s.Sandbox.Filesystem
	if !slices.Equal(s.Permissions.Deny, c.lists()[0][1].([]string)) || !slices.Contains(s.Permissions.Deny, "Read(//dev/pts/**)") ||
		sb.Enabled == nil || !*sb.Enabled || sb.AllowUnsandboxedCommands == nil || *sb.AllowUnsandboxedCommands || sb.FailIfUnavailable != nil ||
		!slices.Equal(fs.DenyRead, []string{c.Rapt.Config, c.Rapt.Data}) || !slices.Contains(fs.DenyWrite, c.Exe) || fs.Disabled == nil || *fs.Disabled {
		t.Errorf("session settings: %s", c.Session())
	}
	c.Strict = true
	if !strings.Contains(c.Session(), `"failIfUnavailable":true`) {
		t.Errorf("session settings with Strict: %s", c.Session())
	}
	// A pane's .claude: neither the agent's file tools nor its commands may
	// write there.
	c.Guard = []string{filepath.Join(c.Root, ".claude")}
	if err := json.Unmarshal([]byte(c.Session()), &s); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(s.Permissions.Deny, "Edit(/"+c.Guard[0]+"/**)") || !slices.Contains(s.Sandbox.Filesystem.DenyWrite, c.Guard[0]) {
		t.Errorf("session settings with Guard: %s", c.Session())
	}
}

// TestSessionStatus: in a rapt ui pane, Session outranks the user's and the
// repo's files but not managed settings, and its strict retry setting makes
// Claude Code ignore a repo's excludedCommands.
func TestSessionStatus(t *testing.T) {
	for name, x := range map[string]struct{ file, settings, want string }{
		"user turns it off":         {"user", `{"sandbox": {"enabled": false}}`, ""},
		"repo turns it off":         {"repo", `{"sandbox": {"enabled": false, "allowUnsandboxedCommands": true}}`, ""},
		"repo excludes commands":    {"repo", `{"sandbox": {"excludedCommands": ["docker *"]}}`, ""},
		"allowRead elsewhere":       {"user", `{"sandbox": {"filesystem": {"allowRead": ["."]}}}`, ""},
		"managed turns it off":      {"managed", `{"sandbox": {"enabled": false}}`, "managed-settings.json sets sandbox.enabled to false"},
		"managed retry":             {"managed", `{"sandbox": {"allowUnsandboxedCommands": true}}`, "lets a command retry outside the sandbox"},
		"user excludes commands":    {"user", `{"sandbox": {"excludedCommands": ["python3 *"]}}`, ""}, // a warning: TestStatusWarning
		"allowRead into rapt's dir": {"repo", `{"sandbox": {"filesystem": {"allowRead": ["~/.config/rapt"]}}}`, "re-opens reading inside rapt's directories"},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := fakeClaude(t, "project")
			c.Managed = filepath.Join(t.TempDir(), "etc")
			writeFile(t, map[string]string{"user": c.Settings(), "repo": filepath.Join(c.Root, ".claude", "settings.json"),
				"managed": filepath.Join(c.Managed, "managed-settings.json")}[x.file], x.settings)
			if x.file == "user" {
				writeFile(t, filepath.Join(c.Home, "settings.json"), x.settings)
				os.Remove(c.Settings())
			}
			why, _, ready := c.Sandbox(true)
			if got := strings.Join(why, "; "); ready != nil || x.want == "" && got != "" || !strings.Contains(got, x.want) {
				t.Errorf("a rapt ui pane with %s settings %s: %q (%v), want %q", x.file, x.settings, got, ready, x.want)
			}
			if checks, _ := c.Status(); row(checks, "rapt ui").OK != (x.want == "") {
				t.Errorf("status's rapt ui check: %+v", row(checks, "rapt ui"))
			}
		})
	}
}

// TestReviewExeAgentWritable (review of PR #24): the MCP server runs
// outside the sandbox, as this binary, so install refuses one the
// sandboxed agent could write, and denies the agent edits to the one it
// registers.
func TestReviewExeAgentWritable(t *testing.T) {
	for name, x := range map[string]struct {
		exe      func(c *Claude) string
		settings string
		want     string
	}{
		"in the repo": {func(c *Claude) string { return filepath.Join(c.Root, "bin", "rapt") }, "", "where Claude Code may run"},
		"go run temp dir": {func(c *Claude) string {
			c.Temp = []string{os.TempDir()}
			return filepath.Join(os.TempDir(), "go-build123", "b001", "exe", "rapt")
		}, "", "in the temp directory " + os.TempDir()},
		"the working directory": {func(c *Claude) string {
			c.Cwd = filepath.Join(c.HomeDir, "work")
			return filepath.Join(c.Cwd, "rapt")
		}, "", "work, where Claude Code may run"},
		"a link into the repo": {func(c *Claude) string {
			l := filepath.Join(c.HomeDir, "bin2", "rapt")
			writeFile(t, filepath.Join(c.Root, "rapt"), "")
			os.MkdirAll(filepath.Dir(l), 0o700)
			os.Symlink(filepath.Join(c.Root, "rapt"), l)
			return l
		}, "", "where Claude Code may run"},
	} {
		t.Run(name, func(t *testing.T) {
			c, ran := fakeClaude(t, "user")
			c.Exe = x.exe(c)
			if x.settings != "" {
				writeFile(t, c.Settings(), x.settings)
			}
			fix := "Run this in the repo you start Claude Code in, with rapt installed outside it"
			if name == "go run temp dir" {
				fix = "Install rapt outside any temp directory first"
			}
			refused(t, c, ran, "the agent could replace it, and Claude Code runs MCP servers outside the sandbox. "+fix)
			refused(t, c, ran, cmp.Or(x.want, "under "+c.HomeDir+", where Claude Code may run"))
		})
	}

	// TL decision: elsewhere is fine, ~/.local/bin included where $HOME is
	// itself a git repo (dotfiles), and paths a settings file lets the
	// sandbox write don't refuse it either.
	for name, settings := range map[string]string{"dotfiles $HOME": "", "allowWrite": `{"sandbox": {"filesystem": {"allowWrite": ["~/.local/bin"]}}}`} {
		c, _ := fakeClaude(t, "user")
		writeFile(t, filepath.Join(c.HomeDir, ".git", "HEAD"), "ref: refs/heads/main\n")
		c.Exe = filepath.Join(c.HomeDir, ".local", "bin", "rapt")
		writeFile(t, c.Exe, "")
		if settings != "" {
			writeFile(t, c.Settings(), settings)
		}
		if _, err := c.Install(); err != nil {
			t.Errorf("%s: install of ~/.local/bin/rapt: %v", name, err)
		}
	}
	// A project install whose project is $HOME, a dotfiles repo, is run
	// where Claude Code runs: ~/.local/bin is under it.
	pc, pran := fakeClaude(t, "project")
	writeFile(t, filepath.Join(pc.HomeDir, ".git", "HEAD"), "ref: refs/heads/main\n")
	pc.Root, pc.Cwd = pc.HomeDir, pc.HomeDir
	pc.Exe = filepath.Join(pc.HomeDir, ".local", "bin", "rapt")
	writeFile(t, pc.Exe, "")
	refused(t, pc, pran, "under "+pc.HomeDir+", where Claude Code may run")
	c := sandboxedProject(t)
	o, _ := parse([]byte(readFile(t, c.Settings())))
	if l, _ := strs(lookup(o, "permissions.deny")); !slices.Contains(l, "Edit(/"+c.Exe+")") {
		t.Errorf("no rule keeps the agent from editing %s: %q", c.Exe, l)
	}
	if l, _ := strs(lookup(o, "sandbox.filesystem.denyWrite")); !slices.Contains(l, c.Exe) {
		t.Errorf("the sandbox may write %s: %q", c.Exe, l)
	}
	if !strings.Contains(c.Session(), `"denyWrite":[`) || !strings.Contains(c.Session(), c.Exe) {
		t.Errorf("a rapt ui pane's sandbox may write %s: %s", c.Exe, c.Session())
	}
	writeFile(t, c.State, `{"projects": {"`+c.Root+`": {"mcpServers": {"rapt": {"command": "`+filepath.Join(c.Root, "rapt")+`", "args": ["mcp"]}}}}}`)
	writeFile(t, filepath.Join(c.Root, "rapt"), "")
	if checks, _ := c.Status(); checks[0].OK || !strings.Contains(checks[0].Detail, "where Claude Code may run, so the agent could replace it") {
		t.Errorf("status of a server the agent can write: %+v", checks[0])
	}
}

// TestReviewProjectFilesReachGit (review of PR #24): a project install's
// files were not kept out of git, and the backup, a copy of the whole local
// file, sat next to it. Now the backup goes to rapt's config directory and
// what git doesn't ignore yet goes into the clone's info/exclude, which
// uninstall gives back.
func TestReviewProjectFilesReachGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	c, _ := fakeClaude(t, "project")
	excl := filepath.Join(t.TempDir(), "ignore")
	writeFile(t, excl, "**/.claude/settings.local.json\n")
	gc := filepath.Join(t.TempDir(), "gitconfig")
	writeFile(t, gc, "[core]\n\texcludesFile = "+excl+"\n")
	c.Git = func(args ...string) (string, error) { return git(c.Root, c.HomeDir, gc, args...) }
	if _, err := git(c.Root, c.HomeDir, gc, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	exclude := filepath.Join(c.Root, ".git", "info", "exclude")
	before := readFile(t, exclude)
	writeFile(t, c.Settings(), `{"env": {"EXAMPLE_TOKEN": "example-secret"}}`+"\n")
	apply(t, plan(t, c, true, "Add /.claude/skills/rapt/ to "+exclude+", so git ignores them in this clone (.gitignore is not touched)."))
	if got := readFile(t, exclude); got != before+"/.claude/skills/rapt/\n" {
		t.Errorf("info/exclude after install:\n%s", got)
	}
	status, _ := git(c.Root, c.HomeDir, gc, "status", "--porcelain", "--untracked-files=all")
	for _, l := range strings.Split(status, "\n") {
		if strings.Contains(l, ".claude") || strings.Contains(l, "backup") {
			t.Errorf("project install left a file git would commit: %q", l)
		}
	}
	if _, err := os.Stat(filepath.Join(c.Root, ".gitignore")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("install touched .gitignore: %v", err)
	}
	if p := plan(t, c, true); !p.Empty() {
		t.Errorf("a second install plans:\n%s", p.Text)
	}
	apply(t, plan(t, c, false, "Remove /.claude/skills/rapt/ from "+exclude+"."))
	if got := readFile(t, exclude); got != before {
		t.Errorf("info/exclude after uninstall:\n%s\nwant\n%s", got, before)
	}
}

// TestReviewSkillEscapes (review of PR #24): a project install followed a
// repo's symlinks. Now it refuses one on the way to what it writes, when
// planning and again when writing.
func TestReviewSkillEscapes(t *testing.T) {
	out := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{filepath.Join(".claude", "skills"), filepath.Join(".claude", "settings.local.json"), ".claude"} {
		c, ran := fakeClaude(t, "project")
		os.MkdirAll(filepath.Dir(filepath.Join(c.Root, link)), 0o700)
		target := out
		if strings.HasSuffix(link, ".json") {
			target = filepath.Join(out, "settings.json")
			writeFile(t, target, "{}\n")
		}
		if err := os.Symlink(target, filepath.Join(c.Root, link)); err != nil {
			t.Fatal(err)
		}
		refused(t, c, ran, filepath.Join(c.Root, link)+" is a symlink: rapt does not write through a repo's links")
		if _, err := c.Uninstall(); err == nil {
			t.Errorf("uninstall through %s: no error", link)
		}
	}
	c, _ := fakeClaude(t, "project")
	p := plan(t, c, true)
	if err := os.MkdirAll(filepath.Join(c.Root, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(c.Root, ".claude", "skills")); err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(context.Background()); err == nil || !strings.Contains(err.Error(), "is a symlink") {
		t.Errorf("a link made after planning: %v", err)
	}
	if names, _ := filepath.Glob(filepath.Join(out, "*")); len(names) != 1 {
		t.Errorf("install wrote %v, outside the repo's .claude", names)
	}
}

// TestReviewRuleGlobChars (review of PR #24): permission rules are
// gitignore patterns and sandbox paths globs, so a path holding [, *, ?
// and the like would make the rules miss rapt's real directory: install
// refuses one.
func TestReviewRuleGlobChars(t *testing.T) {
	for _, set := range []func(c *Claude){
		func(c *Claude) { c.Rapt.Config = "/srv/rapt[ada]/config" },
		func(c *Claude) { c.Rapt.Data = "/srv/rapt*/data" },
		func(c *Claude) { c.Exe = "/opt/po?ke/rapt" },
	} {
		c, ran := fakeClaude(t, "user")
		set(c)
		refused(t, c, ran, "holds a character Claude Code's rules read as a pattern")
	}
}

// TestReviewUninstallDropsTheirServer (review of PR #24): a rapt server the
// user registered (another binary, its own env) was replaced by install
// and lost on uninstall. Now install needs --replace, records theirs, and
// uninstall puts it back.
func TestReviewUninstallDropsTheirServer(t *testing.T) {
	c, ran := fakeClaude(t, "user")
	writeFile(t, c.State, `{"mcpServers":{"rapt":{"type":"stdio","command":"/opt/rapt/bin/rapt","args":["mcp"],"env":{"RAPT_HOME":"/srv/rapt-ada"}}}}`)
	refused(t, c, ran, "Claude Code already has an MCP server named rapt that rapt did not register (/opt/rapt/bin/rapt mcp, with 1 env variables): run install with --replace")
	c.Replace = true
	apply(t, plan(t, c, true, "Replace Claude Code's MCP server rapt (/opt/rapt/bin/rapt mcp)"))
	if s, _, err := c.registered(); err != nil || s.Command != c.Exe {
		t.Fatalf("after install: %+v (%v)", s, err)
	}
	c.Replace = false // a later install replaces rapt's own server without it
	c.Exe = filepath.Join(filepath.Dir(c.Exe), "rapt2")
	writeFile(t, c.Exe, "")
	apply(t, plan(t, c, true, "Replace Claude Code's MCP server rapt"))
	apply(t, plan(t, c, false, "Put back your earlier MCP server rapt (/opt/rapt/bin/rapt mcp): claude mcp add-json --scope user rapt <its JSON>"))
	if s, _, err := c.registered(); err != nil || s.Command != "/opt/rapt/bin/rapt" || s.Env["RAPT_HOME"] != "/srv/rapt-ada" {
		t.Errorf("after uninstall the user's own rapt server is %+v (%v), want /opt/rapt/bin/rapt back with its env", s, err)
	}
}

// TestUninstallKeepsChangedServer: after install, the user puts their own
// server named rapt in place of rapt's (another command, or rapt's with
// env tokens). Uninstall leaves it, with a note, and puts back no earlier
// one over it.
func TestUninstallKeepsChangedServer(t *testing.T) {
	for name, theirs := range map[string]string{
		"another command": `{"type":"stdio","command":"/opt/tools/bin/rapt-proxy","args":["mcp"]}`,
		"rapt's with env": `{"type":"stdio","command":"EXE","args":["mcp"],"env":{"TOKEN":"x"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			c, ran := fakeClaude(t, "user")
			writeFile(t, c.State, `{"mcpServers":{"rapt":{"type":"stdio","command":"/opt/rapt/bin/rapt","args":["mcp"]}}}`)
			c.Replace = true
			apply(t, plan(t, c, true, "Replace Claude Code's MCP server rapt"))
			theirs = strings.ReplaceAll(theirs, "EXE", filepath.ToSlash(c.Exe))
			writeFile(t, c.State, `{"mcpServers":{"rapt":`+theirs+`}}`)
			*ran = nil
			p := plan(t, c, false, "changed since rapt registered it; rapt leaves it")
			if strings.Contains(p.Text, "mcp remove") || strings.Contains(p.Text, "Put back") {
				t.Errorf("uninstall touches the user's own server:\n%s", p.Text)
			}
			apply(t, p)
			if len(*ran) > 0 || !strings.Contains(readFile(t, c.State), theirs) {
				t.Errorf("uninstall ran %q; the server is now %s", *ran, readFile(t, c.State))
			}
		})
	}
}

// TestInstallKeepsChangedServer: after install, the user puts their own
// server named rapt in place of rapt's. Installing again needs --replace,
// which records it, and uninstall then puts it back. A server rapt
// registered from a binary that has moved since is still rapt's.
func TestInstallKeepsChangedServer(t *testing.T) {
	c, ran := fakeClaude(t, "user")
	apply(t, plan(t, c, true, "Register rapt's MCP server"))
	theirs := `{"type":"stdio","command":"/opt/tools/bin/rapt-proxy","args":["mcp"]}`
	writeFile(t, c.State, `{"mcpServers":{"rapt":`+theirs+`}}`)
	*ran = nil
	if _, err := c.Install(); err == nil || !strings.Contains(err.Error(), "Claude Code's MCP server rapt (/opt/tools/bin/rapt-proxy mcp, with 0 env variables) is not the one rapt registered: run install with --replace") {
		t.Errorf("install over the user's own server: %v", err)
	}
	if len(*ran) > 0 {
		t.Errorf("a refused install ran %q", *ran)
	}
	c.Replace = true
	apply(t, plan(t, c, true, "Replace Claude Code's MCP server rapt (/opt/tools/bin/rapt-proxy mcp)"))
	c.Replace = false
	apply(t, plan(t, c, false, "Put back your earlier MCP server rapt (/opt/tools/bin/rapt-proxy mcp)"))
	if s, _, err := c.registered(); err != nil || s.Command != "/opt/tools/bin/rapt-proxy" {
		t.Errorf("after uninstall the server is %+v (%v), want the user's back", s, err)
	}

	c, _ = fakeClaude(t, "user")
	apply(t, plan(t, c, true))
	c.Exe = filepath.Join(filepath.Dir(c.Exe), "rapt2") // rapt moved, its server not re-registered
	writeFile(t, c.Exe, "")
	p := plan(t, c, false, "Remove Claude Code's MCP server rapt")
	if strings.Contains(p.Text, "changed since") {
		t.Errorf("uninstall takes the server rapt registered for the user's:\n%s", p.Text)
	}
}

// TestStatusWarning (TL decision): a user-level sandbox.excludedCommands is
// a warning line in status, not a sandbox that fails; a repo's still fails
// it as a --strict project installed it.
func TestStatusWarning(t *testing.T) {
	c := sandboxedProject(t)
	user := filepath.Join(c.Home, "settings.json")
	writeFile(t, user, `{"sandbox": {"excludedCommands": ["docker *"]}}`)
	want := user + ` sets sandbox.excludedCommands to ["docker *"], which runs those commands outside the sandbox`
	checks, _ := c.Status()
	for _, k := range []Check{row(checks, "sandbox"), row(checks, "rapt ui")} {
		if !k.OK || !slices.Equal(k.Warn, []string{want}) {
			t.Errorf("%s with the user's excludedCommands: %+v, want ok with the warning %q", k.Name, k, want)
		}
	}
	if why, warn, _ := c.Sandbox(true); len(why) > 0 || len(warn) != 1 {
		t.Errorf("a rapt ui pane: %q, warnings %q", why, warn)
	}
	writeFile(t, filepath.Join(c.Root, ".claude", "settings.json"), `{"sandbox": {"excludedCommands": ["python3 *"]}}`)
	if checks, _ := c.Status(); row(checks, "sandbox").OK || !strings.Contains(row(checks, "sandbox").Detail, `settings.json sets sandbox.excludedCommands to ["python3 *"]`) || !row(checks, "rapt ui").OK {
		t.Errorf("a repo's excludedCommands: %+v / %+v", row(checks, "sandbox"), row(checks, "rapt ui"))
	}
}

// zzInstalled is an install at scope on a temp HOME (re-check of #24).
func zzInstalled(t *testing.T, scope string) *Claude {
	t.Helper()
	c, _ := fakeClaude(t, scope)
	apply(t, plan(t, c, true))
	return c
}

// TestZZGlob (re-check N1): install refused glob characters, but a rapt ui
// pane got Session's rules for the same paths with no notice. Now the pane's
// check fails, so rapt ui shows the notice.
func TestZZGlob(t *testing.T) {
	c, _ := fakeClaude(t, "project")
	c.Rapt.Config = filepath.Join(t.TempDir(), "rapt[ada]", "config")
	if _, err := c.Install(); err == nil {
		t.Errorf("install accepts %s", c.Rapt.Config)
	}
	why, _, ready := c.Sandbox(true)
	if ready != nil || !strings.Contains(strings.Join(why, "; "), "holds a character Claude Code's rules read as a pattern") {
		t.Errorf("rapt ui pane with rules %s: %q (%v), want the pattern check to fail it", c.Session(), why, ready)
	}
	if checks, _ := c.Status(); row(checks, "rapt ui").OK {
		t.Errorf("status's rapt ui check: %+v", row(checks, "rapt ui"))
	}
}

// TestZZManagedRulesOnly (re-check N2): managed allowManagedPermissionRulesOnly
// makes managed settings the only source of permission rules, so rapt's deny
// rules (the user's file and --settings) are dropped: the deny rules check
// and the rapt ui check fail, and the picture claims no deny rules and says
// which managed sources rapt can't read.
func TestZZManagedRulesOnly(t *testing.T) {
	c := zzInstalled(t, "user")
	c.Managed = t.TempDir()
	writeFile(t, filepath.Join(c.Managed, "managed-settings.json"), `{"allowManagedPermissionRulesOnly": true}`)
	checks, ready := c.Status()
	want := "managed-settings.json sets allowManagedPermissionRulesOnly: Claude Code takes permission rules only from managed settings, so rapt's deny rules don't apply"
	if ui := row(checks, "rapt ui"); checks[1].OK || ui.OK || !strings.Contains(checks[1].Detail, want) || !strings.Contains(ui.Detail, want) {
		t.Errorf("managed settings drop rapt's deny rules, yet: %+v / %+v", checks[1], ui)
	}
	if pic := c.Picture(checks, ready); strings.Contains(pic, "Claude Code's deny rules,") ||
		!strings.Contains(strings.Join(strings.Fields(pic), " "), "it can't read a macOS configuration profile (plist, MDM), a Windows registry policy, or server-managed settings") {
		t.Errorf("the picture:\n%s", pic)
	}
}

// TestZZProjectGit (re-check N3): backups leave the repo and untracked
// files get excluded, but a .claude/settings.local.json the repo tracks would
// get rapt's personal paths, and info/exclude can't keep a tracked file out
// of a commit: a project install refuses it.
func TestZZProjectGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	for _, tracked := range []bool{false, true} {
		c, ran := fakeClaude(t, "project")
		g := func(args ...string) string {
			out, err := git(c.Root, c.HomeDir, "/dev/null", args...)
			if err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
			return out
		}
		g("init", "-q")
		writeFile(t, c.Settings(), `{"env": {"EXAMPLE_TOKEN": "example-secret"}}`+"\n")
		if tracked {
			g("add", "-f", ".claude/settings.local.json")
			g("-c", "user.name=Ada", "-c", "user.email=ada@example.com", "commit", "-qm", "x")
			refused(t, c, ran, "settings.local.json is tracked by git, so the repo would share what rapt writes there, your directories among it: untrack it ('git rm --cached .claude/settings.local.json') or install with --scope user")
			continue
		}
		apply(t, plan(t, c, true))
		if st := g("status", "--porcelain", "--untracked-files=all"); st != "" {
			t.Errorf("after a project install git would commit:\n%s", st)
		}
	}
}

// TestZZPictureNotInstalled (re-check N4): before any install, status's
// picture said the deny rules were enforced. Now it claims them only where
// they hold: a rapt ui pane, and the install's scope once installed.
func TestZZPictureNotInstalled(t *testing.T) {
	c, _ := fakeClaude(t, "user")
	checks, ready := c.Status()
	pic := c.Picture(checks, ready)
	if checks[1].OK || !strings.Contains(pic, "Enforced on this system:\n  - Claude Code's deny rules, in each rapt ui pane: they keep") || strings.Contains(pic, "install covers") {
		t.Errorf("%s: %s, yet the picture says:\n%s", checks[1].Name, checks[1].Detail, pic)
	}
	apply(t, plan(t, c, true))
	checks, ready = c.Status()
	if pic := c.Picture(checks, ready); !strings.Contains(pic, "  - Claude Code's deny rules, in each rapt ui pane and in the sessions the\n    user-scope install covers: they keep") {
		t.Errorf("after install the picture says:\n%s", pic)
	}
	c.Exe = filepath.Join(c.Root, "rapt") // a pane's rules miss: nothing to claim for it
	writeFile(t, c.Exe, "")
	os.Remove(c.Settings())
	checks, ready = c.Status()
	if pic := c.Picture(checks, ready); !strings.Contains(pic, "Enforced on this system:\n  - Nothing of rapt's") {
		t.Errorf("with neither the rules nor a pane's check holding, the picture says:\n%s", pic)
	}
}

// TestZZAllowReadRealPath (re-check N5): allowRead was compared lexically;
// through a symlinked ~/.config the real path re-opened key.pem and status
// said ok.
func TestZZAllowReadRealPath(t *testing.T) {
	c := zzInstalled(t, "user")
	real := filepath.Join(c.HomeDir, "dotfiles", "config")
	if err := os.MkdirAll(filepath.Join(real, "rapt"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(filepath.Join(c.HomeDir, ".config"))
	if err := os.Symlink(real, filepath.Join(c.HomeDir, ".config")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(c.Root, ".claude", "settings.json"), `{"sandbox":{"filesystem":{"allowRead":["`+filepath.Join(real, "rapt", "key.pem")+`"]}}}`)
	if ui := row(mustStatus(c), "rapt ui"); ui.OK || !strings.Contains(ui.Detail, "re-opens reading inside rapt's directories") {
		t.Errorf("allowRead of the real key path passes: %+v", ui)
	}

	// The entry's side: a link of the user's own that leads into rapt's
	// directory.
	c = zzInstalled(t, "user")
	if err := os.Symlink(c.Rapt.Config, filepath.Join(c.HomeDir, "peek")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(c.Root, ".claude", "settings.json"), `{"sandbox":{"filesystem":{"allowRead":["~/peek"]}}}`)
	if ui := row(mustStatus(c), "rapt ui"); ui.OK || !strings.Contains(ui.Detail, `allowRead to ["~/peek"], which re-opens reading inside rapt's directories`) {
		t.Errorf("allowRead through a link to rapt's directory passes: %+v", ui)
	}

	// A file not made yet, through a link to a directory in rapt's: only
	// the part that exists resolves (macOS's temp paths are all like this,
	// through /var -> /private/var).
	c = zzInstalled(t, "user")
	sub := filepath.Join(c.Rapt.Config, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sub, filepath.Join(c.HomeDir, "peek")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(c.Root, ".claude", "settings.json"), `{"sandbox":{"filesystem":{"allowRead":["~/peek/key.pem"]}}}`)
	if ui := row(mustStatus(c), "rapt ui"); ui.OK {
		t.Errorf("allowRead of a new file through a link into rapt's directory passes: %+v", ui)
	}
}

// TestWritableCase (os-audit W13): on a case-insensitive file system
// (macOS, Windows) a path in another case names the same file; Writable
// compared names, and so missed rapt's binary in the repo.
func TestWritableCase(t *testing.T) {
	c, _ := fakeClaude(t, "user")
	writeFile(t, filepath.Join(c.Root, "bin", "rapt"), "")
	exe := filepath.Join(filepath.Dir(c.Root), strings.ToUpper(filepath.Base(c.Root)), "bin", "rapt")
	if _, err := os.Stat(exe); err != nil {
		t.Skip("case-sensitive file system")
	}
	if w := c.Writable(exe); !strings.HasPrefix(w, "under "+c.Root) {
		t.Errorf("Writable(%s) = %q, want under %s", exe, w, c.Root)
	}
}

// TestWithinRelative: within compares a relative path (an empty allowRead
// entry resolves to ".") by name only; by file identity it would be read
// against rapt's own working directory.
func TestWithinRelative(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if within(filepath.Join(dir, "x"), ".") || within(".", dir) {
		t.Error(`within took "." for the working directory`)
	}
}

// TestByName: within's name check splits on / only, and minds case, except
// on Windows, where \ splits too and case doesn't count.
func TestByName(t *testing.T) {
	tests := []struct {
		goos, path, dir string
		want            bool
	}{
		{"linux", "/home/ada/repo/bin/claude", "/home/ada/repo", true},
		{"linux", "/home/ada/repo/x", "/home/ada/repo/", true},
		{"linux", "/home/ada/repo2/claude", "/home/ada/repo", false},
		{"linux", "/home/ada/Repo/claude", "/home/ada/repo", false},
		{"darwin", "/Users/ada/Repo/claude", "/Users/ada/repo", false}, // by file identity, not name
		{"linux", `C:\Users\ada\repo\claude.exe`, `C:\Users\ada\repo`, false},
		{"windows", `C:\Users\ada\repo\claude.exe`, `C:\Users\ada\repo`, true},
		{"windows", `c:\users\ADA\Repo\bin\claude.exe`, `C:\Users\ada\repo\`, true},
		{"windows", `C:/Users/ada/repo/claude.exe`, `C:\Users\ada\repo`, true},
		{"windows", `C:\Users\ada\repo`, `c:/users/ada/repo`, true},
		{"windows", `C:\Users\ada\repo2\claude.exe`, `C:\Users\ada\repo`, false},
		{"windows", `D:\Users\ada\repo\claude.exe`, `C:\Users\ada\repo`, false},
		{"windows", `C:\Users\ada\claude.exe`, `C:\`, true},
	}
	for _, tt := range tests {
		if got := byName(tt.goos, tt.path, tt.dir); got != tt.want {
			t.Errorf("byName(%s, %s, %s) = %v, want %v", tt.goos, tt.path, tt.dir, got, tt.want)
		}
	}
}

// TestGitHelperHome (re-check, test hygiene): the tests' git runs with the
// temp HOME, so git's default global excludes (~/.config/git/ignore) of the
// host don't leak in: here a leaky HOME ignores settings.local.json, and the
// project install must still add both of its lines to info/exclude.
func TestGitHelperHome(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	leaky := t.TempDir()
	writeFile(t, filepath.Join(leaky, ".config", "git", "ignore"), ".claude/settings.local.json\n")
	t.Setenv("HOME", leaky)
	t.Setenv("XDG_CONFIG_HOME", "")
	c, _ := fakeClaude(t, "project")
	if _, err := git(c.Root, c.HomeDir, "/dev/null", "init", "-q"); err != nil {
		t.Fatal(err)
	}
	plan(t, c, true, "Add /.claude/settings.local.json and /.claude/skills/rapt/ to ")
}

// TestInstallBare: 'rapt setup' adds only the skill and the MCP server,
// with no settings and no word of the sandbox; the full install later adds
// the rules alone, and uninstall removes all of it.
func TestInstallBare(t *testing.T) {
	c, ran := fakeClaude(t, "user")
	file := filepath.Join(c.Home, "settings.json")
	writeFile(t, file, mine)
	c.Bare = true
	// It writes nothing in the settings, so it needn't read them; the full
	// install still refuses settings it can't parse.
	writeFile(t, file, "{")
	if _, err := c.Install(); err != nil {
		t.Errorf("the bare install refuses settings it can't parse: %v", err)
	}
	c.Bare = false
	if _, err := c.Install(); err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Errorf("the full install with settings it can't parse: %v", err)
	}
	c.Bare = true
	writeFile(t, file, mine)
	p := plan(t, c, true, "Write the skill "+c.skill(), "Register rapt's MCP server: claude mcp add --scope user rapt -- "+c.Exe+" mcp")
	for _, no := range []string{file, "sandbox", "Note:"} {
		if strings.Contains(p.Text, no) {
			t.Errorf("the bare plan says %q:\n%s", no, p.Text)
		}
	}
	apply(t, p)
	if readFile(t, file) != mine || readFile(t, c.skill()) == "" || len(*ran) != 1 {
		t.Fatalf("after the bare install: settings changed %v, skill %q, ran %q", readFile(t, file) != mine, readFile(t, c.skill()), *ran)
	}
	if p := plan(t, c, true); !p.Empty() {
		t.Errorf("a second bare install plans:\n%s", p.Text)
	}

	c.Bare = false
	p = plan(t, c, true, `+       "Read(/`+c.Rapt.Config+`/**)",`)
	if strings.Contains(p.Text, "Write the skill") || strings.Contains(p.Text, "MCP server") {
		t.Errorf("the full install after the bare one plans the skill or the server again:\n%s", p.Text)
	}
	apply(t, p)
	apply(t, plan(t, c, false, "Remove the skill", "Remove Claude Code's MCP server rapt"))
	if got := readFile(t, file); got != mine {
		t.Errorf("after uninstall the settings are\n%s\nwant\n%s", got, mine)
	}
}

// TestInstallBareWherever: 'rapt setup' runs wherever the person's
// terminal is, often their home (after install.sh) or /, not where Claude
// Code will run, so with ~/.local/bin/rapt the bare install passes there,
// and so does the full user-scope one, its connect step's, from home, the
// binary kept out of the agent's reach by its deny rules; from / or inside
// a project repo the full install still refuses a binary under it, and
// from home one in any repo. A binary in a temp directory is refused
// either way.
func TestInstallBareWherever(t *testing.T) {
	for _, wd := range []string{"home", "/"} {
		c, _ := fakeClaude(t, "user")
		c.Exe = filepath.Join(c.HomeDir, ".local", "bin", "rapt")
		writeFile(t, c.Exe, "")
		writeFile(t, filepath.Join(c.HomeDir, ".git", "HEAD"), "ref: refs/heads/main\n") // dotfiles
		c.Root, c.Cwd = c.HomeDir, c.HomeDir
		if wd == "/" {
			c.Root, c.Cwd = "/", "/"
		}
		c.Bare = true
		if _, err := c.Install(); err != nil {
			t.Errorf("rapt setup from %s: %v", wd, err)
		}
		c.Bare = false
		p, err := c.Install()
		if wd == "/" { // not home: where Claude Code may run
			if err == nil || !strings.Contains(err.Error(), ", where Claude Code may run: the agent could replace it") {
				t.Errorf("the full install from /: %v", err)
			}
			continue
		}
		if err != nil {
			t.Errorf("the full install from %s: %v", wd, err)
			continue
		}
		if !strings.Contains(p.Text, c.Exe) {
			t.Errorf("the full install from %s has no rule for %s:\n%s", wd, c.Exe, p.Text)
		}
	}
	// Without dotfiles too, as on a fresh machine.
	c, _ := fakeClaude(t, "user")
	c.Exe = filepath.Join(c.HomeDir, ".local", "bin", "rapt")
	writeFile(t, c.Exe, "")
	c.Root, c.Cwd = c.HomeDir, c.HomeDir
	if _, err := c.Install(); err != nil {
		t.Errorf("the full install from a plain home: %v", err)
	}
	// From home, a binary inside a repo is refused; from inside the repo,
	// as ever.
	repo := filepath.Join(c.HomeDir, "src", "tool")
	writeFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	c.Exe = filepath.Join(repo, "bin", "rapt")
	writeFile(t, c.Exe, "")
	if _, err := c.Install(); err == nil || !strings.Contains(err.Error(), "rapt is inside the repo "+evalOr(repo)+", ") {
		t.Errorf("the full install from home of a binary in a repo: %v", err)
	}
	c.Root, c.Cwd = repo, repo
	if _, err := c.Install(); err == nil || !strings.Contains(err.Error(), ", where Claude Code may run: the agent could replace it") {
		t.Errorf("the full install from the repo of a binary in it: %v", err)
	}
	c, _ = fakeClaude(t, "user")
	c.Temp, c.Bare = []string{filepath.Dir(filepath.Dir(c.Exe))}, true
	if _, err := c.Install(); err == nil || !strings.Contains(err.Error(), "in the temp directory") || !strings.Contains(err.Error(), "Install rapt outside any temp directory first") {
		t.Errorf("rapt setup of a binary in a temp directory: %v", err)
	}
}

// TestReviewBareExeInRepo (review of PR #92): the bare install, which
// doesn't check its working directory, still refuses a binary inside a
// repo, where a Claude session's agent could replace it: there directly,
// through a symlink from ~/.local/bin, or in a linked work tree, whatever
// the repo's config says its work tree is.
func TestReviewBareExeInRepo(t *testing.T) {
	for name, x := range map[string]func(c *Claude, repo string){
		"in the repo": func(c *Claude, repo string) { c.Exe = filepath.Join(repo, "bin", "rapt") },
		"a link from ~/.local/bin": func(c *Claude, repo string) {
			c.Exe = filepath.Join(c.HomeDir, ".local", "bin", "rapt")
			os.MkdirAll(filepath.Dir(c.Exe), 0o700)
			if err := os.Symlink(filepath.Join(repo, "bin", "rapt"), c.Exe); err != nil {
				t.Skip(err)
			}
		},
		"core.worktree elsewhere": func(c *Claude, repo string) {
			c.Exe = filepath.Join(repo, "bin", "rapt")
			writeFile(t, filepath.Join(repo, ".git", "config"), "[core]\n\tworktree = "+c.HomeDir+"\n")
		},
		"a linked work tree": func(c *Claude, repo string) {
			os.RemoveAll(filepath.Join(repo, ".git"))
			writeFile(t, filepath.Join(repo, ".git"), "gitdir: /elsewhere\n")
			c.Exe = filepath.Join(repo, "bin", "rapt")
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := fakeClaude(t, "user")
			c.Root, c.Cwd, c.Bare = "/", "/", true
			repo := filepath.Join(c.HomeDir, "src", "rapt")
			writeFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
			writeFile(t, filepath.Join(repo, "bin", "rapt"), "")
			x(c, repo)
			if _, err := c.Install(); err == nil || !strings.Contains(err.Error(), "rapt is inside the repo "+evalOr(repo)+", ") || !strings.HasSuffix(err.Error(), "put it in ~/.local/bin (outside any repo) first") {
				t.Errorf("rapt setup of %s: %v", c.Exe, err)
			}
		})
	}
}

// TestInstalled: only rapt's own record of an install at a scope makes it
// installed (setup then speaks of an update); an MCP server named rapt
// that someone else registered does not, and uninstall forgets it.
func TestInstalled(t *testing.T) {
	c, _ := fakeClaude(t, "user")
	if c.Installed() {
		t.Fatal("installed before any install")
	}
	writeFile(t, c.State, `{"mcpServers":{"rapt":{"type":"stdio","command":"/usr/bin/other","args":["serve"]}}}`)
	if c.Installed() {
		t.Error("someone else's MCP server named rapt counts as rapt installed")
	}
	writeFile(t, c.State, `{}`)
	apply(t, plan(t, c, true))
	if !c.Installed() {
		t.Error("not installed after an install")
	}
	apply(t, plan(t, c, false))
	if c.Installed() {
		t.Error("installed after uninstall")
	}
}

// TestRewriteNoLinks: info/exclude, which an agent in the repo can replace
// with a symlink or a hard link, is never read through one, nor in a
// symlinked directory:
// rapt would copy what it points to (key.pem) into the repo.
func TestRewriteNoLinks(t *testing.T) {
	tmp := t.TempDir()
	secret := filepath.Join(tmp, "key.pem")
	writeFile(t, secret, "PRIVATE KEY\n")
	info := filepath.Join(tmp, "repo", "info")
	writeFile(t, filepath.Join(info, "exclude"), "# git's\n")
	add := func(b []byte) []byte { return append(b, "/x\n"...) }
	if err := rewrite(filepath.Join(info, "exclude"), add); err != nil || readFile(t, filepath.Join(info, "exclude")) != "# git's\n/x\n" {
		t.Fatalf("rewrite of a regular file: %v", err)
	}
	if err := rewrite(filepath.Join(info, "new"), add); err != nil || readFile(t, filepath.Join(info, "new")) != "/x\n" {
		t.Fatalf("rewrite of a missing file: %v", err)
	}
	hard := filepath.Join(info, "hard")
	if err := os.Link(secret, hard); err != nil {
		t.Fatal(err)
	}
	if err := rewrite(hard, add); err == nil {
		t.Error("rewrite read a hard link")
	}
	if got := readFile(t, hard); got != "PRIVATE KEY\n" {
		t.Errorf("the hard link is now %q", got)
	}
	link := filepath.Join(info, "linked")
	if err := os.Symlink(secret, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if err := rewrite(link, add); err == nil {
		t.Error("rewrite read through a symlink")
	}
	if b, _ := os.ReadFile(link); string(b) != "PRIVATE KEY\n" {
		t.Errorf("the symlink's target is now %q", b)
	}
	dirLink := filepath.Join(tmp, "repo", "linkdir")
	if err := os.Symlink(tmp, dirLink); err != nil {
		t.Fatal(err)
	}
	if err := rewrite(filepath.Join(dirLink, "key.pem"), add); err == nil {
		t.Error("rewrite read in a symlinked directory")
	}
	if got := readFile(t, secret); got != "PRIVATE KEY\n" {
		t.Errorf("key.pem is now %q", got)
	}
}

// TestRulesNameRealDirs: where rapt's config directory is reached through a
// symlink (a ~/.config in a dotfiles folder), the rules and the sandbox's
// lists name its real path too, which the agent could read key.pem by.
func TestRulesNameRealDirs(t *testing.T) {
	c, _ := fakeClaude(t, "user")
	dots := filepath.Join(filepath.Dir(c.HomeDir), "dotfiles", "config")
	if err := os.MkdirAll(filepath.Join(dots, "rapt"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dots, filepath.Join(c.HomeDir, ".config")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	real, err := filepath.EvalSymlinks(filepath.Join(dots, "rapt"))
	if err != nil {
		t.Fatal(err)
	}
	l := c.lists()
	if deny := l[0][1].([]string); !slices.Contains(deny, "Read("+c.rule(real)+"/**)") || !slices.Contains(deny, "Read("+c.rule(c.Rapt.Config)+"/**)") {
		t.Errorf("deny rules: %q", deny)
	}
	for _, x := range l[1:] {
		if d := x[1].([]string); !slices.Contains(d, real) || !slices.Contains(d, c.Rapt.Config) {
			t.Errorf("%s: %q", x[0], d)
		}
	}
}

// oldInstall makes c's settings and record as an install made before rapt
// kept the sandbox to its panes left them: rapt's deny rules, its sandbox
// lists, sandbox.enabled and allowUnsandboxedCommands, and, with strict,
// failIfUnavailable, each recorded as rapt's.
func oldInstall(t *testing.T, c *Claude, strict bool) {
	t.Helper()
	apply(t, plan(t, c, true))
	o, err := parse([]byte(readFile(t, c.Settings())))
	if err != nil {
		t.Fatal(err)
	}
	rec := map[string]Added{}
	if err := json.Unmarshal([]byte(readFile(t, c.record())), &rec); err != nil {
		t.Fatal(err)
	}
	a := rec[c.Settings()]
	for _, l := range c.lists()[1:] {
		path, want := l[0].(string), l[1].([]string)
		edit(o, path, func(raw json.RawMessage) (json.RawMessage, error) {
			have, _ := strs(raw)
			return marshal(append(have, want...)), nil
		})
		a.Lists[path] = want
	}
	for _, s := range scalars {
		if path := s[0].(string); path != "sandbox.failIfUnavailable" || strict {
			edit(o, path, func(json.RawMessage) (json.RawMessage, error) { return marshal(s[1]), nil })
			a.Set = append(a.Set, path)
		}
	}
	rec[c.Settings()] = a
	writeFile(t, c.Settings(), string(format(o, nil)))
	writeFile(t, c.record(), string(marshal(rec)))
}

// TestUnbox: an install an earlier rapt made, which turned the sandbox on
// for every session, loses what rapt added to the sandbox settings on the
// next install, with one line saying so; a value the person changed or
// set themselves stays. Then install has nothing left to do, and uninstall
// still gives the person's file back.
func TestUnbox(t *testing.T) {
	for _, scope := range []string{"user", "project"} {
		t.Run(scope, func(t *testing.T) {
			c, _ := fakeClaude(t, scope)
			writeFile(t, c.Settings(), mine)
			apply(t, plan(t, c, true))
			now := readFile(t, c.Settings()) // what this rapt's install leaves
			apply(t, plan(t, c, false))
			for _, strict := range []bool{false, true} {
				if strict && scope == "project" {
					continue // a --strict project keeps it: TestUnboxStrictProject
				}
				oldInstall(t, c, strict)
				if !strings.Contains(readFile(t, c.Settings()), `"enabled": true`) {
					t.Fatalf("setup: %s", readFile(t, c.Settings()))
				}
				p := plan(t, c, true, "Note: "+Unboxed+".", `-     "enabled": true,`, `-         "`+c.Rapt.Data+`"`)
				if p.Notice != Unboxed || !strings.Contains(p.Changes(), "its rules in Claude Code's settings") {
					t.Errorf("notice %q, changes %q", p.Notice, p.Changes())
				}
				apply(t, p)
				if got := readFile(t, c.Settings()); got != now {
					t.Errorf("strict %v: after the update the settings are\n%s\nwant\n%s", strict, got, now)
				}
				if a, _ := c.added(); len(a.Set) > 0 || len(a.Lists) != 1 {
					t.Errorf("the record still holds sandbox settings: %+v", a)
				}
				if p := plan(t, c, true); !p.Empty() || p.Notice != "" {
					t.Errorf("again, install plans:\n%s", p.Text)
				}
				apply(t, plan(t, c, false))
				if got := readFile(t, c.Settings()); got != mine {
					t.Errorf("after uninstall:\n%s\nwant\n%s", got, mine)
				}
			}
		})
	}

	t.Run("theirs stays", func(t *testing.T) {
		c, _ := fakeClaude(t, "user")
		oldInstall(t, c, false)
		o, _ := parse([]byte(readFile(t, c.Settings())))
		edit(o, "sandbox.enabled", func(json.RawMessage) (json.RawMessage, error) { return marshal(false), nil })
		edit(o, "sandbox.filesystem.denyRead", func(raw json.RawMessage) (json.RawMessage, error) {
			l, _ := strs(raw)
			return marshal(append(l, "~/.ssh")), nil
		})
		edit(o, "sandbox.network.allowedDomains", func(json.RawMessage) (json.RawMessage, error) { return marshal([]string{"example.com"}), nil })
		writeFile(t, c.Settings(), string(format(o, nil)))
		apply(t, plan(t, c, true, "Note: "+Unboxed+"."))
		o, _ = parse([]byte(readFile(t, c.Settings())))
		want := `{"filesystem":{"denyRead":["~/.ssh"]},"enabled":false,"network":{"allowedDomains":["example.com"]}}`
		var got bytes.Buffer
		json.Compact(&got, lookup(o, "sandbox"))
		if got.String() != want {
			t.Errorf("sandbox after the update: %s, want %s", got.String(), want)
		}
		if p := plan(t, c, true); !p.Empty() {
			t.Errorf("again, install plans:\n%s", p.Text)
		}
	})

	t.Run("only the record", func(t *testing.T) {
		// The person took every sandbox value out or changed it: the
		// settings stay as they are, and the record forgets them.
		c, _ := fakeClaude(t, "user")
		apply(t, plan(t, c, true))
		before := readFile(t, c.Settings())
		oldInstall(t, c, false)
		writeFile(t, c.Settings(), before)
		p := plan(t, c, true, "Note: "+Unboxed+".", "Record what rapt added in "+c.record())
		apply(t, p)
		if a, _ := c.added(); len(a.Set) > 0 || len(a.Lists) != 1 || readFile(t, c.Settings()) != before {
			t.Errorf("record %+v, settings\n%s", a, readFile(t, c.Settings()))
		}
		if p := plan(t, c, true); !p.Empty() {
			t.Errorf("again, install plans:\n%s", p.Text)
		}
	})

	t.Run("a list that is no longer one", func(t *testing.T) {
		// The person made denyRead a string: it stays, and so does its
		// record, for a later install once it is a list again; the rest
		// goes, and the list doesn't count as unboxed.
		c, _ := fakeClaude(t, "user")
		oldInstall(t, c, false)
		if !c.Unboxes() {
			t.Fatal("an old install: Unboxes is false")
		}
		o, _ := parse([]byte(readFile(t, c.Settings())))
		edit(o, "sandbox.filesystem.denyRead", func(json.RawMessage) (json.RawMessage, error) { return marshal("~/.aws"), nil })
		writeFile(t, c.Settings(), string(format(o, nil)))
		apply(t, plan(t, c, true, "Note: "+Unboxed+"."))
		o, _ = parse([]byte(readFile(t, c.Settings())))
		a, _ := c.added()
		if string(lookup(o, "sandbox.filesystem.denyRead")) != `"~/.aws"` || lookup(o, "sandbox.filesystem.denyWrite") != nil || lookup(o, "sandbox.enabled") != nil ||
			!slices.Equal(a.Lists["sandbox.filesystem.denyRead"], []string{c.Rapt.Config, c.Rapt.Data}) || a.Lists["sandbox.filesystem.denyWrite"] != nil || len(a.Set) > 0 {
			t.Errorf("record %+v, settings\n%s", a, readFile(t, c.Settings()))
		}
		if p := plan(t, c, true); !p.Empty() || p.Notice != "" || c.Unboxes() {
			t.Errorf("again, install plans:\n%s", p.Text)
		}
		// A list again, with rapt's entries in it: they go now.
		edit(o, "sandbox.filesystem.denyRead", func(json.RawMessage) (json.RawMessage, error) {
			return marshal([]string{"~/.aws", c.Rapt.Config, c.Rapt.Data}), nil
		})
		writeFile(t, c.Settings(), string(format(o, nil)))
		if !c.Unboxes() {
			t.Error("a list again: Unboxes is false")
		}
		apply(t, plan(t, c, true, "Note: "+Unboxed+"."))
		o, _ = parse([]byte(readFile(t, c.Settings())))
		if l, _ := strs(lookup(o, "sandbox.filesystem.denyRead")); !slices.Equal(l, []string{"~/.aws"}) || c.Unboxes() {
			t.Errorf("after it: %s", readFile(t, c.Settings()))
		}
	})

	t.Run("Unboxes", func(t *testing.T) {
		c, _ := fakeClaude(t, "user")
		if c.Unboxes() {
			t.Error("no install: Unboxes is true")
		}
		apply(t, plan(t, c, true))
		if c.Unboxes() {
			t.Error("this rapt's install: Unboxes is true")
		}
		oldInstall(t, c, false)
		before := readFile(t, c.Settings())
		if !c.Unboxes() || readFile(t, c.Settings()) != before {
			t.Error("an old install: Unboxes is false, or it changed the settings")
		}
		writeFile(t, c.Settings(), "{")
		if c.Unboxes() {
			t.Error("settings rapt can't parse: Unboxes is true")
		}
		p, _ := fakeClaude(t, "project")
		oldInstall(t, p, true)
		if p.Unboxes() {
			t.Error("a --strict project: Unboxes is true")
		}
	})

	t.Run("bare leaves them", func(t *testing.T) {
		c, _ := fakeClaude(t, "user")
		oldInstall(t, c, false)
		before := readFile(t, c.Settings())
		c.Bare = true
		if p := plan(t, c, true); !p.Empty() || readFile(t, c.Settings()) != before {
			t.Errorf("a bare install plans:\n%s", p.Text)
		}
	})
}

// TestUnboxStrictProject: a project an earlier rapt installed with --strict
// asked for the sandbox there: install keeps it, without --strict too.
func TestUnboxStrictProject(t *testing.T) {
	c, _ := fakeClaude(t, "project")
	oldInstall(t, c, true)
	before := readFile(t, c.Settings())
	if p := plan(t, c, true); !p.Empty() || p.Notice != "" {
		t.Errorf("install plans:\n%s", p.Text)
	}
	if readFile(t, c.Settings()) != before || row(mustStatus(c), "sandbox").Name == "" {
		t.Errorf("status of a --strict project: %+v", mustStatus(c))
	}
}
