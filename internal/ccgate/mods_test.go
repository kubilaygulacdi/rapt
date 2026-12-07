package ccgate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// modsHome is a Claude Code user directory with one plugin installed, p,
// whose hooks file names the hook module ./m.js; the fake claude's
// directory; and Settings that read them with it, its verdicts kept in a
// cache directory.
func modsHome(t *testing.T) (s Settings, plugin, fake string) {
	t.Helper()
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home", ".claude")
	plugin = filepath.Join(home, "plugins", "cache", "m", "p", "1.0.0")
	fake = filepath.Join(tmp, "fake")
	put(t, filepath.Join(home, "plugins", "installed_plugins.json"), fmt.Sprintf(`{"version":2,"plugins":{"p@m":[{"scope":"user","installPath":%q}]}}`, plugin))
	put(t, filepath.Join(home, "plugins", "known_marketplaces.json"), `{}`)
	put(t, filepath.Join(plugin, ".claude-plugin", "plugin.json"), `{"name":"p","version":"1.0.0"}`)
	put(t, filepath.Join(plugin, "hooks", "hooks.json"), `{"description":"a live view","modules":["./m.js"],"hooks":{}}`)
	put(t, filepath.Join(plugin, "hooks", "m.js"), "export const register = on => {}\n")
	if err := os.MkdirAll(fake, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RAPT_FAKE_CLAUDE", fake)
	t.Setenv("GORACE", "atexit_sleep_ms=0") // a race build's fake exits at once
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Settings{Homes: []string{home}, Mods: &Mods{Claude: exe, Cache: filepath.Join(tmp, "data", "plugin-mods"), Timeout: 5 * time.Second}}, plugin, fake
}

func put(t *testing.T, p, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// validated is a report as 'claude plugin validate --json' writes it, of
// file naming module with events, each hooked once.
func validated(file, module string, events ...any) string {
	hooks := []any{}
	for _, e := range events {
		hooks = append(hooks, map[string]any{"pattern": e, "matcher": map[string]any{"has": map[string]any{}}, "isGate": true})
	}
	b, _ := json.Marshal(map[string]any{
		"success":  false,
		"manifest": map[string]any{"file": filepath.Join(filepath.Dir(filepath.Dir(file)), ".claude-plugin", "plugin.json"), "errors": []any{map[string]any{"path": "name", "message": "reserved"}}, "modules": []any{}},
		"contents": []any{map[string]any{"file": file, "type": "hooks", "errors": []any{}, "notes": []any{module + " hooks: …"},
			"modules": []any{map[string]any{"module": module, "uses": map[string]any{"events": events, "calls": []any{}}, "hooks": hooks}}}},
	})
	return string(b)
}

// runs is how many times the fake claude ran.
func runs(t *testing.T, fake string) int {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(fake, "log"))
	return strings.Count(string(b), "\n")
}

// TestMods: a plugin whose hooks file names a hook module counts only if
// 'claude plugin validate' says the module hooks a pattern that could
// match classic.Elicitation or classic.ElicitationResult, or rapt can't
// tell: a report that lists no hooks for it, isn't JSON, or a validate
// that fails or times out. Validation errors elsewhere (exit 1, as for a
// reserved plugin name) don't count.
func TestMods(t *testing.T) {
	file := func(plugin string) string { return filepath.Join(plugin, "hooks", "hooks.json") }
	for _, c := range []struct {
		name  string
		out   func(file string) string
		exit  string
		sleep string
		hook  bool
		what  string
	}{
		{"a live view", func(f string) string {
			return validated(f, "./m.js", "tool.call", "agent.spawn", "turn.complete", "ui.render", "session.attach", "tool.*")
		}, "1", "", false, ""},
		{"classic, not elicitation", func(f string) string { return validated(f, "./m.js", "classic.PreToolUse", "classic.Stop") }, "0", "", false, ""},
		{"classic.Elicitation", func(f string) string { return validated(f, "./m.js", "tool.call", "classic.Elicitation") }, "0", "", true, "classic.Elicitation"},
		{"classic.ElicitationResult", func(f string) string { return validated(f, "./m.js", "classic.ElicitationResult") }, "0", "", true, "classic.ElicitationResult"},
		{"in another case", func(f string) string { return validated(f, "./m.js", "CLASSIC.elicitation") }, "0", "", true, "CLASSIC.elicitation"},
		{"classic.*", func(f string) string { return validated(f, "./m.js", "ui.render", "classic.*") }, "0", "", true, "classic.*"},
		{"every event", func(f string) string { return validated(f, "./m.js", "*") }, "0", "", true, "*"},
		{"a regex", func(f string) string { return validated(f, "./m.js", "/cl.*/") }, "0", "", true, "/cl.*/"},
		{"a pattern rapt doesn't name", func(f string) string { return validated(f, "./m.js", "classic.‮E*") }, "0", "", true, ""},
		{"a pattern that is no string", func(f string) string { return validated(f, "./m.js", map[string]any{"regex": "."}) }, "0", "", true, ""},
		{"no hooks listed for it", func(f string) string { return validated(f, "./other.js", "tool.call") }, "1", "", true, ""},
		{"another file", func(f string) string { return validated(f+".x", "./m.js", "tool.call") }, "0", "", true, ""},
		{"no uses", func(f string) string {
			return strings.Replace(validated(f, "./m.js", "tool.call"), `"uses"`, `"used"`, 1)
		}, "0", "", true, ""},
		{"not JSON", func(string) string { return "./m.js hooks: tool.call\n" }, "0", "", true, ""},
		{"validate fails", func(f string) string { return validated(f, "./m.js", "tool.call") }, "2", "", true, ""},
		{"validate times out", func(f string) string { return validated(f, "./m.js", "tool.call") }, "0", "10", true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, plugin, fake := modsHome(t)
			if c.sleep != "" {
				s.Mods.Timeout = 300 * time.Millisecond
			}
			put(t, filepath.Join(fake, "out"), c.out(file(plugin)))
			put(t, filepath.Join(fake, "exit"), c.exit)
			if c.sleep != "" {
				put(t, filepath.Join(fake, "sleep"), c.sleep)
			}
			_, h := s.Find()
			want := Hook{}
			if c.hook {
				want = Hook{File: file(plugin), Plugin: "p", What: c.what, Mod: true}
			}
			if h != want {
				t.Errorf("Find = %+v, want %+v", h, want)
			}
			if _, hook := s.Check(); hook != want.File {
				t.Errorf("Check = %q, want %q", hook, want.File)
			}
			log, _ := os.ReadFile(filepath.Join(fake, "log"))
			if want := "plugin validate --json " + plugin + "\n"; !strings.HasPrefix(string(log), want) {
				t.Errorf("ran %q, want %q", log, want)
			}
		})
	}
}

// TestModsKept: a verdict is kept and used again until the plugin's files
// change (any file, the module's included) or another claude runs; one
// from a validate that didn't run to its end is not kept. The cache is
// private.
func TestModsKept(t *testing.T) {
	s, plugin, fake := modsHome(t)
	f := filepath.Join(plugin, "hooks", "hooks.json")
	put(t, filepath.Join(fake, "out"), validated(f, "./m.js", "tool.call"))
	for i := range 3 {
		if _, h := s.Find(); h != (Hook{}) {
			t.Fatalf("Find %d = %+v", i, h)
		}
	}
	if n := runs(t, fake); n != 1 {
		t.Errorf("validate ran %d times for one plugin, want 1", n)
	}
	if runtime.GOOS != "windows" {
		ents, _ := os.ReadDir(s.Mods.Cache)
		st, err := os.Stat(s.Mods.Cache)
		if err != nil || st.Mode().Perm() != 0o700 || len(ents) != 1 {
			t.Fatalf("cache %v %v, %d files", st.Mode(), err, len(ents))
		}
		if st, _ := os.Stat(filepath.Join(s.Mods.Cache, ents[0].Name())); st.Mode().Perm() != 0o600 {
			t.Errorf("a verdict's mode %v", st.Mode())
		}
	}
	// The module changes: validated again, and now it hooks the dialog.
	put(t, filepath.Join(plugin, "hooks", "m.js"), "export const register = on => { on('classic.*', ($, e, next) => next(e)) }\n")
	put(t, filepath.Join(fake, "out"), validated(f, "./m.js", "classic.*"))
	if _, h := s.Find(); !h.Mod || h.What != "classic.*" {
		t.Errorf("a changed module: %+v", h)
	}
	if _, h := s.Find(); !h.Mod || runs(t, fake) != 2 {
		t.Errorf("kept: %+v, %d runs", h, runs(t, fake))
	}
	// Another file of the plugin changes: validated again.
	put(t, filepath.Join(plugin, "hooks", "lib.js"), "export const x = 1\n")
	put(t, filepath.Join(fake, "out"), validated(f, "./m.js", "tool.call"))
	if _, h := s.Find(); h != (Hook{}) || runs(t, fake) != 3 {
		t.Errorf("a new file: %+v, %d runs", h, runs(t, fake))
	}
	// A validate that times out is not kept.
	put(t, filepath.Join(plugin, "hooks", "lib.js"), "export const x = 2\n")
	put(t, filepath.Join(fake, "sleep"), "10")
	s.Mods.Timeout = 300 * time.Millisecond
	for range 2 {
		if _, h := s.Find(); !h.Mod {
			t.Errorf("timed out: %+v", h)
		}
	}
	if n := runs(t, fake); n != 5 {
		t.Errorf("a timeout kept: %d runs, want 5", n)
	}
	os.Remove(filepath.Join(fake, "sleep"))
	s.Mods.Timeout = 5 * time.Second
	if _, h := s.Find(); h != (Hook{}) || runs(t, fake) != 6 {
		t.Errorf("after the timeout: %+v, %d runs", h, runs(t, fake))
	}
	// Another claude in the same place: its directory's time changed.
	dir := filepath.Dir(s.Mods.Claude)
	if real, err := filepath.EvalSymlinks(s.Mods.Claude); err == nil {
		dir = filepath.Dir(real)
	}
	if err := os.Chtimes(dir, time.Now(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, h := s.Find(); h != (Hook{}) || runs(t, fake) != 7 {
		t.Errorf("claude's directory changed: %+v, %d runs", h, runs(t, fake))
	}
	// No claude, or none set: the module counts, nothing runs.
	for _, m := range []*Mods{{Claude: "", Cache: s.Mods.Cache}, {Claude: "claude", Cache: s.Mods.Cache}, nil} {
		s2 := s
		s2.Mods = m
		if _, h := s2.Find(); h.File != f || runs(t, fake) != 7 {
			t.Errorf("Mods %+v: %+v, %d runs", m, h, runs(t, fake))
		}
	}
}

// TestModsOther: what else Check finds goes first, and validate doesn't
// run then; a hooks file that names Elicitation counts whatever its
// module hooks; a module named in a way rapt can't read counts.
func TestModsOther(t *testing.T) {
	s, plugin, fake := modsHome(t)
	f := filepath.Join(plugin, "hooks", "hooks.json")
	put(t, filepath.Join(fake, "out"), validated(f, "./m.js", "tool.call"))
	settings := filepath.Join(s.Homes[0], "settings.json")
	put(t, settings, `{"hooks":{"Elicitation":[]}}`)
	if _, h := s.Find(); h != (Hook{File: settings}) || runs(t, fake) != 0 {
		t.Errorf("a settings hook: %+v, %d runs", h, runs(t, fake))
	}
	os.Remove(settings)
	for _, data := range []string{
		`{"modules":["./m.js"],"hooks":{"Elicitation":[]}}`,
		`{"modules":[{"path":"./m.js"}]}`,
		`{"modules":["./m.js", 7]}`,
		`{"modules":{"m":"./m.js"}}`,
	} {
		put(t, f, data)
		if _, h := s.Find(); h.File != f || h.Mod {
			t.Errorf("%s: %+v", data, h)
		}
	}
	// A module outside the plugin's folder counts, unvalidated: its code is
	// in no fingerprint.
	n := runs(t, fake)
	for _, m := range []string{"../../m.js", "./../../../p/1.0.0/../../x.js", filepath.Join(plugin, "hooks", "m.js")} {
		b, _ := json.Marshal(map[string]any{"modules": []string{m}})
		put(t, f, string(b))
		put(t, filepath.Join(fake, "out"), validated(f, m, "tool.call"))
		if _, h := s.Find(); h != (Hook{File: f, Plugin: "p", Mod: true}) || runs(t, fake) != n {
			t.Errorf("module %s: %+v, %d runs", m, h, runs(t, fake)-n)
		}
	}
	put(t, filepath.Join(fake, "out"), validated(f, "./m.js", "tool.call"))
	// Two modules: each must be listed, with no hook of the dialog.
	put(t, f, `{"modules":["./m.js","./n.js"]}`)
	if _, h := s.Find(); h != (Hook{File: f, Plugin: "p", Mod: true}) {
		t.Errorf("a module unlisted: %+v", h)
	}
}

// TestGateMod: when a plugin's hook module keeps the dialog closed, now
// or at claude's start, the agent's line names the plugin, what its
// module handles and what the person can do, and rapt ui's inbox is told
// to open the draft (Show); with no plugin to name, it says so.
func TestGateMod(t *testing.T) {
	ctx := context.Background()
	ct, st := sdk.NewInMemoryTransports()
	ss, err := sdk.NewServer(&sdk.Implementation{Name: "rapt", Version: "test"}, nil).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "claude", Version: "test"}, &sdk.ClientOptions{
		ElicitationHandler: func(context.Context, *sdk.ElicitRequest) (*sdk.ElicitResult, error) { return nil, nil }}).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	s, plugin, fake := modsHome(t)
	put(t, filepath.Join(fake, "out"), validated(filepath.Join(plugin, "hooks", "hooks.json"), "./m.js", "classic.*"))
	var shown []string
	start := Hook{}
	gate := &Gate{Session: func() (string, Hook) { return "", start }, Hooks: s, Show: func(thread string) { shown = append(shown, thread) }} // no Open: a send would panic
	resume := func() string {
		r := gate.Resume(ctx, &sdk.CallToolRequest{Session: ss, Params: &sdk.CallToolParamsRaw{
			RequestState:   gate.show(sdk.InputRequestMap{}, shown2("T-7f3k9q")).RequestState,
			InputResponses: sdk.InputResponseMap{"send": &sdk.ElicitResult{Action: "accept"}}}})
		return r.Content[0].(*sdk.TextContent).Text
	}
	const now = "rapt: T-7f3k9q: nothing was sent (the plugin p, whose mod handles classic.*, could answer it in your human's place; they approve in rapt, where it opens by itself, or remove that plugin and restart claude). The draft waits for your human in rapt's Outbox."
	if got := resume(); !strings.HasPrefix(got, now) || fmt.Sprint(shown) != "[T-7f3k9q]" {
		t.Errorf("now: %q, shown %v", got, shown)
	}
	// At claude's start, a plugin with no plain name whose module rapt
	// couldn't read; now none: the module changed, and was validated again.
	put(t, filepath.Join(plugin, "hooks", "m.js"), "export const register = on => { on('tool.call', ($, e, next) => next(e)) }\n")
	put(t, filepath.Join(fake, "out"), validated(filepath.Join(plugin, "hooks", "hooks.json"), "./m.js", "tool.call"))
	start = Hook{File: "/x/hooks.json", Mod: true}
	const then = "rapt: T-7f3k9q: nothing was sent (a plugin, whose mod rapt can't read, could answer it in your human's place; they approve in rapt, where it opens by itself, or remove that plugin and restart claude)."
	if got := resume(); !strings.HasPrefix(got, then) || len(shown) != 2 {
		t.Errorf("at the start: %q, shown %v", got, shown)
	}
	// A hook file at the start keeps its words, and the draft opens too.
	start = Hook{File: "/x/settings.json"}
	if got := resume(); !strings.Contains(got, "(a hook file Claude Code read at its start could answer it: see 'rapt integration status', then restart claude)") || len(shown) != 3 {
		t.Errorf("a hook file: %q, shown %v", got, shown)
	}
	// The answer dialog names no draft to open.
	start = Hook{File: "/x/hooks.json", Plugin: "p", What: "classic.Elicitation", Mod: true}
	r := gate.Type(ctx, &sdk.CallToolRequest{Session: ss}, "T-7f3k9q", 2)
	const typed = "rapt: nothing was written (rapt's dialog couldn't open here: the plugin p, whose mod handles classic.Elicitation, could answer it in your human's place; they use rapt instead, or remove that plugin and restart claude). Your human can answer Q2 in rapt's Inbox, where the draft waits."
	if got := r.Content[0].(*sdk.TextContent).Text; !strings.HasPrefix(got, typed) || len(shown) != 3 {
		t.Errorf("the answer dialog: %q, shown %v", got, shown)
	}
	// No hook: no line, nothing opens.
	start = Hook{}
	if why := gate.check(&sdk.CallToolRequest{Session: ss}, "T-7f3k9q"); why != "" || len(shown) != 3 {
		t.Errorf("no hook: %q, shown %v", why, shown)
	}
}

// shown2 is a send dialog shown for thread.
func shown2(thread string) shown { return shown{thread: thread, box: "Outbox"} }

// TestElicits: the patterns a mod hooks that could match the dialog's
// hooks.
func TestElicits(t *testing.T) {
	for p, want := range map[string]bool{
		"tool.call": false, "ui.render": false, "classic.PreToolUse": false, "classic.Stop": false, "tool.*": false, "session.*": false,
		"a-b_c.d": false, "agent.spawn": false, "turn.complete": false, "UI.*": false, "Tool.Call": false,
		"classic.Elicitation": true, "classic.ElicitationResult": true, "Elicitation": true, "x.elicitationresult": true, "classic": true,
		"elicit": true, "classic.ElicitX": true, "mcp.ELICIT": true, "foo.elicits": true,
		"*": true, "classic.*": true, "Classic.E*": true, "/classic/": true, "cl*": true, " classic.Stop": true, "": true, ".*": true,
		"classic.Pre*": true, "tool.call|classic.Stop": true, "e.*": true, "result": true, "c.a": true, "foo.*": true, "mcp.*": true,
		"tool.call*": true, "tool*": true,
	} {
		if got := elicits(p); got != want {
			t.Errorf("elicits(%q) = %v, want %v", p, got, want)
		}
	}
}
