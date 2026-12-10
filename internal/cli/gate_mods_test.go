package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/ccgate"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
	"github.com/kubilaygulacdi/rapt/internal/wake"
)

// TestTUIOpensByItself: a draft whose dialog in Claude Code a hook kept
// closed (Deps.Opens) opens its approve screen in the inbox by itself, at
// the next sync: the keys typed ahead are dropped and a key counts only
// once they stop, as on the send screen the answer form hands over. A
// thread with no draft row is dropped after a while; one opens once.
func TestTUIOpensByItself(t *testing.T) {
	r := newReview(t)
	thread := r.ask(reqBody)
	var opens []string
	u := newTUIWith(t, r.tm, "ada", nil, func(d *inbox.Deps) {
		d.Opens = func() []string { o := opens; opens = nil; return o }
	})
	u.not("[ Full text ] [ Back ] [ ? keys ]")
	opens = []string{"T-zzzzzz", thread}
	u.poll()
	u.want("[ Full text ] [ Back ] [ ? keys ]  right-click or m: approve, edit, delete")
	if th, _ := u.m.Selected(); th != thread || u.drains != 1 {
		t.Fatalf("opened %q after %d drains", th, u.drains)
	}
	u.keys("a")
	u.want("That key came straight after others, so it did not count: wait a moment, then press it again.")
	u.not("[ Yes ] [ No ]")
	u.calm()
	u.keys("?")
	u.want("Keys on this screen")
	u.keys("esc", "esc")
	u.not("[ Full text ] [ Back ] [ ? keys ]")
	u.poll()
	u.not("[ Full text ] [ Back ] [ ? keys ]")
	if draftOf(t, r.tm, "ada", thread) == "" {
		t.Fatal("the draft went")
	}
}

// TestGateClaude: the claude whose validate reads a plugin's hook modules
// is, in a rapt ui pane, the one its shim runs, and elsewhere the first on
// PATH outside rapt's data directory (where the shim's own claude is).
func TestGateClaude(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the gate is not on Windows")
	}
	home := t.TempDir()
	getenv := map[string]string{"RAPT_HOME": home}
	p, err := config.Resolve(func(k string) string { return getenv[k] })
	if err != nil {
		t.Fatal(err)
	}
	exe := func(dir string) string {
		c := filepath.Join(dir, "claude")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(c, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return c
	}
	token := "ABCDEFGHIJKLMNOP"
	shim := filepath.Join(p.Data, "shim", token)
	exe(shim) // the shim's own claude, in rapt's data directory
	plain := t.TempDir()
	put := func(name, data string) {
		if err := os.WriteFile(name, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	notExec := t.TempDir()
	put(filepath.Join(notExec, "claude"), "")
	real := exe(filepath.Join(t.TempDir(), "bin"))
	for _, d := range []string{p.Data, filepath.Join(p.Data, "shim"), shim} {
		os.Chmod(d, 0o700)
	}
	env := func(m map[string]string) Env {
		return Env{Getenv: func(k string) string {
			if v, ok := m[k]; ok {
				return v
			}
			return getenv[k]
		}}
	}
	path := strings.Join([]string{"relative", shim, notExec, plain, filepath.Dir(real)}, string(os.PathListSeparator))
	if got := gateClaude(env(map[string]string{"PATH": path}), p); got != real {
		t.Errorf("on PATH: %q, want %q", got, real)
	}
	if got := gateClaude(env(map[string]string{"PATH": shim}), p); got != "" {
		t.Errorf("the shim's own: %q", got)
	}
	pane := env(map[string]string{"PATH": path, "RAPT_SHIM": token})
	if got := gateClaude(pane, p); got != "" {
		t.Errorf("a pane with no record: %q", got)
	}
	put(filepath.Join(shim, shimClaude), real+"\n")
	if got := gateClaude(pane, p); got != real {
		t.Errorf("a pane: %q, want %q", got, real)
	}
	os.Chmod(shim, 0o755)
	if got := gateClaude(pane, p); got != "" {
		t.Errorf("a shim directory others can read: %q", got)
	}
	os.Chmod(shim, 0o700)
	if s := claudeHooks(t.Context(), pane); s.Mods == nil || s.Mods.Claude != real || s.Mods.Cache != filepath.Join(p.Data, modsCache) {
		t.Errorf("claudeHooks: %+v", s.Mods)
	}
	// markOpen records a draft for the pane's workspace; wake.Opens takes it once.
	pane = env(map[string]string{"RAPT_SHIM": token, "RAPT_PANE": "1:1"})
	markOpen(pane, "T-7f3k9q")
	markOpen(pane, "../x")
	if got := wake.Opens(shim); !slices.Equal(got, []string{"T-7f3k9q"}) {
		t.Errorf("Opens = %q", got)
	}
	if got := wake.Opens(shim); got != nil {
		t.Errorf("Opens again = %q", got)
	}
}

// TestClaudeStartMod: with a plugin whose hook module handles classic.*,
// 'rapt claude-start' records the plugin and what its module handles, read
// with the claude the pane's shim runs (here a fake); the session's line
// names them, and 'rapt integration status' too. A module that hooks
// nothing of the dialog keeps it open.
func TestClaudeStartMod(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the gate is not on Windows")
	}
	tm, _, _, _ := agentTeam(t)
	claude := t.TempDir()
	e := gateEnv(t, tm, "ada", claude, "")
	shim := filepath.Join(tm.homes["ada"], "data", "shim", e["RAPT_SHIM"])
	writeRepo(t, shim, map[string]string{"gate/on": claude + "\n"})
	fake, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	writeRepo(t, shim, map[string]string{shimClaude: fake + "\n"})
	plugin := filepath.Join(claude, "plugins", "cache", "m", "live-view", "1.0.0")
	hooks := filepath.Join(plugin, "hooks", "hooks.json")
	writeRepo(t, claude, map[string]string{
		"plugins/installed_plugins.json":  `{"version":2,"plugins":{"live-view@m":[{"scope":"user","installPath":"` + plugin + `"}]}}`,
		"plugins/known_marketplaces.json": `{}`,
	})
	writeRepo(t, plugin, map[string]string{".claude-plugin/plugin.json": `{"name":"live-view"}`, "hooks/hooks.json": `{"modules":["./m.js"]}`, "hooks/m.js": "export const register = on => {}\n"})
	report := func(events string) string {
		return `{"contents":[{"file":"` + hooks + `","modules":[{"module":"./m.js","uses":{"events":[` + events + `]},"hooks":[]}]}]}`
	}
	getenv := func(k string) string {
		if v, ok := e[k]; ok {
			return v
		}
		return map[string]string{"RAPT_HOME": tm.homes["ada"]}[k]
	}
	env := Env{Stdout: io.Discard, Stderr: io.Discard, Getenv: getenv, Getwd: func() (string, error) { return claude, nil }, IsTerminal: func() bool { return true }}
	record := filepath.Join(shim, "gate", strconv.Itoa(os.Getppid()))
	start := func() gateRecord {
		t.Helper()
		if code := Run(context.Background(), []string{"claude-start", "--"}, env); code != 0 {
			t.Fatalf("claude-start: %d", code)
		}
		b, err := os.ReadFile(record)
		var r gateRecord
		if err == nil {
			err = json.Unmarshal(b, &r)
		}
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	t.Setenv("RAPT_FAKE_VALIDATE", report(`"tool.call","ui.render"`))
	if r := start(); r.Hook != "" || r.Mod {
		t.Errorf("a live view: %+v", r)
	}
	if why, h := gateSession(env, config.Paths{Data: filepath.Join(tm.homes["ada"], "data")})(); why != "" || h != (ccgate.Hook{}) {
		t.Errorf("session: %q %+v", why, h)
	}
	writeRepo(t, plugin, map[string]string{"hooks/m.js": "export const register = on => { on('classic.*', ($, e, next) => next(e)) }\n"})
	t.Setenv("RAPT_FAKE_VALIDATE", report(`"classic.*"`))
	if r := start(); r.Hook != hooks || !r.Mod || r.Plugin != "live-view" || r.What != "classic.*" {
		t.Errorf("classic.*: %+v", r)
	}
	if why, h := gateSession(env, config.Paths{Data: filepath.Join(tm.homes["ada"], "data")})(); why != "" || h != (ccgate.Hook{File: hooks, Plugin: "live-view", What: "classic.*", Mod: true}) {
		t.Errorf("session: %q %+v", why, h)
	}
	if c := gateCheck(context.Background(), env); len(c) != 1 || c[0].OK || c[0].Detail != "live-view ("+hooks+") names a hook module that handles classic.*, which could answer its dialog in your place, so the dialog stays closed and drafts open in rapt's inbox: remove that plugin, then restart claude" {
		t.Errorf("integration status: %+v", c)
	}
}
