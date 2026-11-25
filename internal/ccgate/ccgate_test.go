package ccgate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestResumeUnknown: a choice for a dialog rapt never showed, or showed
// and already took, does nothing.
func TestResumeUnknown(t *testing.T) {
	gate := &Gate{} // no Open: a choice that reached it would panic
	gate.show(sdk.InputRequestMap{}, shown{thread: "T-7f3k9q"})
	var state string
	for k := range gate.asked {
		state = k
	}
	for _, s := range []string{"forged", ""} {
		r := gate.Resume(context.Background(), &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{RequestState: s, InputResponses: sdk.InputResponseMap{
			"send": &sdk.ElicitResult{Action: "accept", Content: map[string]any{"choice": "send"}}}}})
		if r.Content[0].(*sdk.TextContent).Text != unknown {
			t.Errorf("state %q: %v", s, r.Content[0])
		}
	}
	if _, ok := gate.asked[state]; !ok {
		t.Fatal("a forged state took the real one")
	}
	// The real one is taken once: here with no client to have shown it.
	for _, want := range []string{"rapt: T-7f3k9q: nothing was sent", unknown} {
		r := gate.Resume(context.Background(), &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{RequestState: state, InputResponses: sdk.InputResponseMap{}}})
		if got := r.Content[0].(*sdk.TextContent).Text; !strings.HasPrefix(got, want) {
			t.Errorf("Resume = %q, want %q", got, want)
		}
	}
	if r := gate.Resume(context.Background(), &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{}}); r != nil {
		t.Errorf("a call with no choice: %v", r)
	}
}

// TestCheck: anything Claude Code reads that could name an Elicitation
// hook, however spelled, names its file: settings and managed settings,
// agents, skills and commands, the files a plugin's hooks come from
// (pluginFile) and the file a plugin's hooks names, a directory a setting adds, through
// symlinks; a file that can't name one does not; any change to a file read
// changes the fingerprint.
func TestCheck(t *testing.T) {
	tmp := t.TempDir()
	home, root, managed, extra := filepath.Join(tmp, "home", ".claude"), filepath.Join(tmp, "root"), filepath.Join(tmp, "managed"), filepath.Join(tmp, "extra")
	s := Settings{Homes: []string{home}, Managed: managed, Roots: []string{root, "relative"}}
	put := func(p, data string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	put(filepath.Join(root, "notes", "settings.json"), "Elicitation")
	put(filepath.Join(home, "settings.json"), `{"hooks":{"PreToolUse":[]}}`)
	put(filepath.Join(home, "plugins", "cache", "m", "p", "README.md"), "C:\\x !! no front matter\n---\n")
	put(filepath.Join(home, "skills", "s", "SKILL.md"), "---\nname: s\n---\nC:\\x !!\n")
	put(filepath.Join(home, "plugins", "cache", "m", "p", ".claude-plugin", "plugin.json"), `{"name":"p","hooks":"./h.txt"}`)
	for _, f := range []string{"node_modules/human-id/tsconfig.json", "node_modules/x/hooks/hooks.json", "node_modules/x/.claude-plugin/plugin.json", "node_modules/x/skills/s/SKILL.md", "package.json", "docs/hooks.md", "hooks/other.json"} {
		put(filepath.Join(home, "plugins", "cache", "m", "p", filepath.FromSlash(f)), "{ // Elicitation\n\"a\": 1 }")
	}
	put(filepath.Join(home, "plugins", "installed_plugins.json"), "{ // not hooks")
	if err := os.Symlink(filepath.Join(home, "skills"), filepath.Join(home, "skills", "s", "loop")); err != nil {
		t.Fatal(err)
	}
	if _, hook := s.Check(); hook != "" {
		t.Fatalf("hook in %s", hook)
	}
	jsonHooks := []string{`{"hooks":{"Elicitation":[]}}`, `{"hooks":{"\u0045licitation":[]}}`, `{"hooks":{"ElicitationResult":[]}}`, `{"a":1,"a":{"elicitation":1}}`, `{"hooks":`}
	mdHooks := []string{"---\nhooks:\n  Elicitation: []\n---\n", "---\nhooks:\n  \"\\x45licitation\": []\n---\n", "\ufeff---\nhooks: !!binary RWxp\n---\n", "---\nhooks: {elicitationresult: []}"}
	linked := put(filepath.Join(tmp, "elsewhere", "x", "SKILL.md"), "")
	if err := os.Symlink(filepath.Dir(linked), filepath.Join(home, "skills", "x")); err != nil {
		t.Fatal(err)
	}
	put(filepath.Join(root, ".claude", "settings.local.json"), `{"permissions":{"additionalDirectories":["../extra"]}}`)
	plugin := filepath.Join(home, "plugins", "cache", "m", "p")
	for _, p := range []string{
		filepath.Join(home, "settings.json"), filepath.Join(home, "settings.local.json"),
		filepath.Join(root, ".claude", "settings.json"),
		filepath.Join(root, ".claude", "agents", "a.md"), filepath.Join(home, "skills", "s", "SKILL.md"),
		filepath.Join(root, ".claude", "commands", "c.md"), filepath.Join(home, "skills", "x", "SKILL.md"),
		filepath.Join(plugin, "hooks", "hooks.json"), filepath.Join(plugin, ".claude-plugin", "plugin.json"), filepath.Join(plugin, "plugin.json"),
		filepath.Join(plugin, "skills", "k", "SKILL.md"), filepath.Join(plugin, "agents", "a.md"), filepath.Join(plugin, "commands", "c.md"), filepath.Join(plugin, "h.txt"),
		filepath.Join(home, "plugins", "marketplaces", "m", ".claude-plugin", "marketplace.json"),
		filepath.Join(extra, ".claude", "settings.json"), filepath.Join(extra, ".claude", "skills", "e", "SKILL.md"),
		filepath.Join(managed, "managed-settings.json"), filepath.Join(managed, "managed-settings.d", "10.json"),
	} {
		hooks := jsonHooks
		if strings.HasSuffix(p, ".md") {
			hooks = mdHooks
		}
		old, _ := os.ReadFile(p)
		for _, h := range hooks {
			if strings.HasSuffix(p, "plugin.json") {
				h = strings.Replace(h, "{", `{"hooks":"./h.txt",`, 1)
			}
			put(p, h)
			want := p
			if strings.Contains(p, "elsewhere") || strings.HasSuffix(p, "x/SKILL.md") {
				want = filepath.Join(home, "skills", "x", "SKILL.md")
			}
			if _, hook := s.Check(); hook != want {
				t.Errorf("%s in %s: found %q", h, p, hook)
			}
		}
		if old != nil {
			put(p, string(old))
		} else {
			os.Remove(p)
		}
	}
	now, hook := s.Check()
	if hook != "" {
		t.Fatalf("hook in %s", hook)
	}
	p := filepath.Join(home, "settings.json")
	os.Chtimes(p, time.Now(), time.Now().Add(time.Hour))
	if again, _ := s.Check(); again == now {
		t.Error("a new time does not change the fingerprint")
	}
}

// TestPluginFile: under plugins, only the files Claude Code reads a
// plugin's hooks from count.
func TestPluginFile(t *testing.T) {
	plugins := filepath.Join(t.TempDir(), "plugins")
	for _, c := range []struct {
		p    string
		want bool
	}{
		{"cache/m/p/1.3.1/.claude-plugin/plugin.json", true},
		{"cache/m/p/1.3.1/plugin.json", true},
		{"cache/m/p/1.3.1/hooks/hooks.json", true},
		{"marketplaces/m/.claude-plugin/marketplace.json", true},
		{"cache/m/p/1.3.1/skills/s/SKILL.md", true},
		{"cache/m/p/1.3.1/agents/a.md", true},
		{"cache/m/p/1.3.1/commands/c.md", true},
		{"cache/m/p/1.3.1/node_modules/human-id/tsconfig.json", false},
		{"cache/m/p/1.3.1/package.json", false},
		{"cache/m/p/1.3.1/hooks/other.json", false},
		{"cache/m/p/1.3.1/hooks.json", false},
		{"cache/m/p/1.3.1/marketplace.json", false},
		{"cache/m/p/1.3.1/README.md", false},
		{"cache/m/p/1.3.1/skills/s/run.sh", false},
		{"installed_plugins.json", false},
		{"known_marketplaces.json", false},
	} {
		if got := pluginFile(plugins, filepath.Join(plugins, filepath.FromSlash(c.p))); got != c.want {
			t.Errorf("%s: %v, want %v", c.p, got, c.want)
		}
	}
}

// TestMdHook: a .md front matter's YAML escapes that spell no letter, as a
// skill's quoted description holds, name no hook; one that spells a letter
// or joins two lines' words, or a tag, could.
func TestMdHook(t *testing.T) {
	for _, c := range []struct {
		front string
		hook  bool
	}{
		{`description: "Open pages in \"your own browser\", not a new one"`, false},
		{`description: "a\\b \n\t\/ \0\a\b\v\f\r\e\ \N\_\L\P"` + "\\\t.\"", false},
		{`description: C:\\x41 is a path`, false}, // \\ pairs: a \ and x41, which spell no letter
		{`description: 'it''s \ plain'`, false},
		{"description: \"no escape\"\nname: x", false},
		{`hooks: {"\x45licitation": []}`, true},
		{`hooks: {"\u0045licitation": []}`, true},
		{`hooks: {"\U00000045licitation": []}`, true},
		{`hooks: {"\\\x45licitation": []}`, true},
		{"hooks: {\"Elicit\\\n  ation\": []}", true},
		{"hooks: {\"Elicit\\\r\n  ation\": []}", true},
		{`hooks: {"\q": []}`, true},
		{`hooks: !!binary RWxp`, true},
		{`hooks: !<tag:yaml.org,2002:binary> RWxp`, true},
		{"%TAG !e! tag:yaml.org,2002:\nhooks: !e!binary RWxp", true},
		{"%TAG ! tag:yaml.org,2002:\nhooks: !binary RWxp", true},
		{`hooks: !e!binary RWxp`, true},
		{`description: "Wow! It works!"`, false},
		{`description: Elicitation`, true},
	} {
		if got := mdHook([]byte("---\n" + c.front + "\n---\n# Body \\x41\n")); got != c.hook {
			t.Errorf("%q: hook %v", c.front, got)
		}
	}
	if !mdHook([]byte("---\nname: x \\")) {
		t.Error("a \\ ending the file names no hook")
	}
	// Front matter opens and ends as Claude Code reads it, JavaScript's \s
	// holding U+FEFF: what it reads, mdHook reads too.
	for _, f := range []string{
		"\ufeff---\ufeff\nhooks: {\"\\x45licitation\": []}\n---\n",
		"---\ufeff\nhooks: {\"\\x45licitation\": []}\n---\n",
		"--- \t\r\nhooks: {\"\\x45licitation\": []}\n---\n",
		"---\nname: x\n  ---\nhooks: {\"\\x45licitation\": []}\n---\n",
		"---\nname: x\n---\u0085\nhooks: {\"\\x45licitation\": []}\n---\n",
	} {
		if !mdHook([]byte(f)) {
			t.Errorf("%q names no hook", f)
		}
	}
	if mdHook([]byte("---\nname: x\n---\ufeff \r\n\\x41 in the body\n")) {
		t.Error("front matter ended by --- and U+FEFF reads on into the body")
	}
}
