package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/poke/internal/config"
)

// fakeClaude is poke's install on a temp HOME. Its claude records each
// command it runs and, as claude does, writes the MCP server into the state
// file; claude itself never runs.
func fakeClaude(t *testing.T, scope string) (*Claude, *[]string) {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	c := &Claude{Scope: scope, Home: filepath.Join(home, ".claude"), State: filepath.Join(home, ".claude.json"), Root: filepath.Join(dir, "repo"),
		Poke: config.Paths{Config: filepath.Join(home, ".config", "poke"), Data: filepath.Join(home, ".local", "share", "poke")},
		Exe:  filepath.Join(dir, "bin", "poke"), Skill: "# poke\n\nThe skill.\n", GOOS: "linux", Look: func(string) error { return nil }}
	ran := &[]string{}
	c.Run = func(_ context.Context, dir string, args ...string) error {
		*ran = append(*ran, dir+": claude "+strings.Join(args, " "))
		servers := map[string]any{}
		if args[1] == "add" {
			servers["poke"] = map[string]any{"type": "stdio", "command": args[6], "args": args[7:], "env": map[string]any{}}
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

// mine is a user's settings, laid out as poke lays a file out, so that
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

// TestInstallUser: install merges poke's entries into the user's settings
// and leaves theirs, keeps a backup, writes the skill and registers the
// server; again, it changes nothing; uninstall gives the file back byte for
// byte and removes the skill and the server.
func TestInstallUser(t *testing.T) {
	c, ran := fakeClaude(t, "user")
	file := filepath.Join(c.Home, "settings.json")
	writeFile(t, file, mine)
	cfg, data := c.Poke.Config, c.Poke.Data
	p := plan(t, c, true, file+" (a backup goes next to it):\n", `-       "Read(./.env)"`, `+       "Read(./.env)",`,
		`+       "Read(/`+cfg+`/**)",`, `+       "Edit(//dev/pts/**)"`, `+         "~/.aws",`, `+         "`+data+`"`, `+     "enabled": true,`, `+     "allowUnsandboxedCommands": false`,
		"Write the skill "+filepath.Join(c.Home, "skills", "poke", "SKILL.md"), "Register poke's MCP server: claude mcp add --scope user poke -- "+c.Exe+" mcp",
		"Record what poke added in "+filepath.Join(cfg, "claude-integration.json"), "Make "+data+" (0700)")
	t.Logf("install plan:\n%s", p.Text)
	if readFile(t, file) != mine || readFile(t, c.record()) != "" || len(*ran) > 0 {
		t.Fatal("planning changed something")
	}
	apply(t, p)

	o, err := parse([]byte(readFile(t, file)))
	if err != nil {
		t.Fatal(err)
	}
	orig, _ := parse([]byte(mine))
	for _, k := range []string{"theme", "env", "permissions.allow"} {
		if string(lookup(o, k)) != string(lookup(orig, k)) {
			t.Errorf("%s changed: %s, was %s", k, lookup(o, k), lookup(orig, k))
		}
	}
	for path, want := range map[string]string{
		"permissions.deny":                 `["Read(./.env)","Read(/` + cfg + `/**)","Edit(/` + cfg + `/**)","Read(/` + data + `/**)","Edit(/` + data + `/**)","Read(//dev/pts/**)","Edit(//dev/pts/**)"]`,
		"sandbox.filesystem.denyRead":      `["~/.aws","` + cfg + `","` + data + `"]`,
		"sandbox.filesystem.denyWrite":     `["` + cfg + `","` + data + `"]`,
		"sandbox.enabled":                  "true",
		"sandbox.allowUnsandboxedCommands": "false",
	} {
		if got, _ := json.Marshal(json.RawMessage(lookup(o, path))); string(got) != want {
			t.Errorf("%s = %s, want %s", path, got, want)
		}
	}
	baks, _ := filepath.Glob(file + ".poke-backup-*")
	if len(baks) != 1 || readFile(t, baks[0]) != mine {
		t.Errorf("backups %v, want one holding the old file", baks)
	}
	if got := readFile(t, c.skill()); got != "---\nname: poke\ndescription: "+strings.SplitN(string(c.skillFile()), "description: ", 2)[1] || !strings.HasSuffix(got, "---\n\n"+c.Skill) {
		t.Errorf("the skill:\n%s", got)
	}
	if want := []string{c.Root + ": claude mcp add --scope user poke -- " + c.Exe + " mcp"}; !slices.Equal(*ran, want) {
		t.Errorf("ran %q, want %q", *ran, want)
	}
	for p, want := range map[string]os.FileMode{c.record(): 0o600, cfg: 0o700 | os.ModeDir, data: 0o700 | os.ModeDir} {
		if st, err := os.Stat(p); err != nil || st.Mode() != want {
			t.Errorf("%s: %v (%v), want %v", p, st.Mode(), err, want)
		}
	}
	checks, sandboxed := c.Status()
	for _, k := range checks {
		if !k.OK {
			t.Errorf("status %s: %s", k.Name, k.Detail)
		}
	}
	if !sandboxed || len(checks) != 4 {
		t.Errorf("status: %v, sandboxed %v", checks, sandboxed)
	}

	// Idempotent.
	if p := plan(t, c, true); !p.Empty() || p.Text != "" {
		t.Errorf("a second install plans:\n%s", p.Text)
	}

	// Uninstall gives the file back, byte for byte.
	p = plan(t, c, false, "-       \"Read(/"+cfg+"/**)\",", "Remove the skill", "Remove Claude Code's MCP server poke: claude mcp remove --scope user poke", "Forget poke's record")
	t.Logf("uninstall plan:\n%s", p.Text)
	apply(t, p)
	if got := readFile(t, file); got != mine {
		t.Errorf("after uninstall the settings are\n%s\nwant\n%s", got, mine)
	}
	if _, err := os.Stat(filepath.Dir(c.skill())); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the skill's directory is still there: %v", err)
	}
	if (*ran)[len(*ran)-1] != c.Root+": claude mcp remove --scope user poke" || readFile(t, c.record()) != "{}" {
		t.Errorf("ran %q, record %q", *ran, readFile(t, c.record()))
	}
	if p := plan(t, c, false); !p.Empty() {
		t.Errorf("a second uninstall plans:\n%s", p.Text)
	}
}

// TestInstallKeepsTheirs: a rule the user had is neither added again nor
// removed, a value they set stays, and what poke can't merge into is refused.
func TestInstallKeepsTheirs(t *testing.T) {
	c, _ := fakeClaude(t, "user")
	file := filepath.Join(c.Home, "settings.json")
	theirs := "{\n  \"permissions\": {\n    \"deny\": [\n      \"Read(/" + c.Poke.Config + "/**)\"\n    ]\n  },\n  \"sandbox\": {\n    \"enabled\": false\n  }\n}\n"
	writeFile(t, file, theirs)
	apply(t, plan(t, c, true, "Note: sandbox.enabled is false in "+file+"; poke leaves it as it is."))
	o, _ := parse([]byte(readFile(t, file)))
	if l, _ := strs(lookup(o, "permissions.deny")); len(l) != 6 || string(lookup(o, "sandbox.enabled")) != "false" {
		t.Errorf("deny %q, sandbox.enabled %s", l, lookup(o, "sandbox.enabled"))
	}
	if checks, sandboxed := c.Status(); sandboxed || !strings.Contains(checks[2].Detail, "off: "+file+" sets sandbox.enabled to false") {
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
		"sandbox off": {"{\"sandbox\": false}\n", "", "sandbox: it is not a JSON object"},
		"their skill": {"{}\n", "---\nname: poke\n---\nMine.\n", "is there and is not poke's: move it away first"},
	} {
		c, ran := fakeClaude(t, "user")
		file := filepath.Join(c.Home, "settings.json")
		writeFile(t, file, c2.settings)
		if c2.skill != "" {
			writeFile(t, c.skill(), c2.skill)
		}
		if _, err := c.Install(); err == nil || !strings.Contains(err.Error(), c2.want) {
			t.Errorf("%s: install: %v, want %q", name, err, c2.want)
		}
		if readFile(t, file) != c2.settings || readFile(t, c.record()) != "" || len(*ran) > 0 {
			t.Errorf("%s: a refused install changed something", name)
		}
	}
}

// TestInstallProject: --scope project writes only the repo's local
// settings and skill, and registers the server at claude's local scope
// from the repo; status reads the repo's shared settings too.
func TestInstallProject(t *testing.T) {
	c, ran := fakeClaude(t, "project")
	apply(t, plan(t, c, true, filepath.Join(c.Root, ".claude", "settings.local.json")+" (a backup goes next to it):\n+ {",
		"Write the skill "+filepath.Join(c.Root, ".claude", "skills", "poke", "SKILL.md"), "settings.local.json names your directories: keep it out of git."))
	if want := []string{c.Root + ": claude mcp add --scope local poke -- " + c.Exe + " mcp"}; !slices.Equal(*ran, want) {
		t.Errorf("ran %q, want %q", *ran, want)
	}
	if _, err := os.Stat(c.Home); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a project install touched %s: %v", c.Home, err)
	}
	if checks, sandboxed := c.Status(); !sandboxed || !checks[0].OK || !checks[1].OK || !checks[3].OK {
		t.Errorf("status: %+v", checks)
	}
	writeFile(t, filepath.Join(c.Root, ".claude", "settings.json"), "{\"sandbox\": {\"enabled\": false}}\n")
	if checks, sandboxed := c.Status(); sandboxed || !strings.Contains(checks[2].Detail, "settings.json sets sandbox.enabled to false") {
		t.Errorf("status with the repo's sandbox off: %+v", checks)
	}
}

// TestStatus: what status says when parts are missing.
func TestStatus(t *testing.T) {
	c, _ := fakeClaude(t, "user")
	checks, sandboxed := c.Status()
	for i, want := range []string{"poke is not registered at user scope", "0 of poke's 6 in " + filepath.Join(c.Home, "settings.json"),
		"off: no settings file turns it on; sandbox.filesystem.denyRead lacks poke's config or data directory; sandbox.filesystem.denyWrite lacks", "SKILL.md is missing"} {
		if checks[i].OK || !strings.Contains(checks[i].Detail, want) {
			t.Errorf("check %d: %+v, want %q", i, checks[i], want)
		}
	}
	apply(t, plan(t, c, true))
	c.Look = func(f string) error { return map[string]error{"bwrap": errors.New("not found")}[f] }
	writeFile(t, c.State, `{"mcpServers": {"poke": {"command": "/gone/poke", "args": ["mcp"]}}}`)
	checks, sandboxed = c.Status()
	if sandboxed || !strings.Contains(checks[2].Detail, "bwrap is not on PATH, so Claude Code runs commands unsandboxed") ||
		checks[0].Detail != "registered as /gone/poke mcp; that binary is missing; this poke is "+c.Exe {
		t.Errorf("status: %+v", checks)
	}
	if c.GOOS = "darwin"; !slices.Contains(c.lists()[0][1].([]string), "Edit(//dev/ttys*)") {
		t.Errorf("macOS rules: %q", c.lists()[0][1])
	}
}
