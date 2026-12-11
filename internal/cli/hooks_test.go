package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/config"
)

// person answers rapt's forms in Claude Code in a test: next answers
// each.
type person struct {
	t     *testing.T
	shown []*sdk.ElicitParams
	next  func(p *sdk.ElicitParams) *sdk.ElicitResult
}

func (h *person) opts() *sdk.ClientOptions {
	return &sdk.ClientOptions{ElicitationHandler: func(_ context.Context, r *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
		h.shown = append(h.shown, r.Params)
		if h.next == nil {
			h.t.Errorf("a form showed: %q", r.Params.Message)
			return &sdk.ElicitResult{Action: "cancel"}, nil
		}
		return h.next(r.Params), nil
	}}
}

func act(a string) func(*sdk.ElicitParams) *sdk.ElicitResult {
	return func(*sdk.ElicitParams) *sdk.ElicitResult { return &sdk.ElicitResult{Action: a} }
}

func init() {
	passwdHome = func() string { return "" } // never the real home
}

// framedIn checks that word, the hub's or its git server's, is in s, a
// result an agent reads, only inside rapt's data frame.
func framedIn(t *testing.T, name, s, word string) {
	t.Helper()
	start, end := strings.Index(s, "<<<RAPT-DATA-"), strings.LastIndex(s, "RAPT-DATA-")
	if start < 0 || end <= start || !strings.Contains(s[start:end], word) || strings.Contains(s[:start]+s[end:], word) {
		t.Errorf("%s: the hub's text is not framed:\n%s", name, s)
	}
}

// TestClaudeHooks: rapt reads ~/.claude by the user database too, so an
// environment's $HOME or $CLAUDE_CONFIG_DIR can't move it away.
func TestClaudeHooks(t *testing.T) {
	passwd, env := t.TempDir(), t.TempDir()
	defer func(old func() string) { passwdHome = old }(passwdHome)
	passwdHome = func() string { return passwd }
	s := claudeHooks(context.Background(), Env{Getenv: func(k string) string {
		return map[string]string{"HOME": env, "USERPROFILE": env, "CLAUDE_CONFIG_DIR": filepath.Join(env, "c")}[k]
	}})
	want := []string{filepath.Join(env, ".claude"), filepath.Join(passwd, ".claude"), filepath.Join(env, "c")}
	if !slices.Equal(s.Homes, want) {
		t.Errorf("Homes = %q, want %q", s.Homes, want)
	}
}

// TestHooksClaude: the claude whose validate reads a plugin's hook modules
// is, in a rapt ui pane, the one its shim runs, and elsewhere the first on
// PATH outside rapt's data directory (where the shim's own claude is).
func TestHooksClaude(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a script for claude")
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
	if got := hooksClaude(env(map[string]string{"PATH": path}), p); got != real {
		t.Errorf("on PATH: %q, want %q", got, real)
	}
	if got := hooksClaude(env(map[string]string{"PATH": shim}), p); got != "" {
		t.Errorf("the shim's own: %q", got)
	}
	pane := env(map[string]string{"PATH": path, "RAPT_SHIM": token})
	if got := hooksClaude(pane, p); got != "" {
		t.Errorf("a pane with no record: %q", got)
	}
	put(filepath.Join(shim, shimClaude), real+"\n")
	if got := hooksClaude(pane, p); got != real {
		t.Errorf("a pane: %q, want %q", got, real)
	}
	os.Chmod(shim, 0o755)
	if got := hooksClaude(pane, p); got != "" {
		t.Errorf("a shim directory others can read: %q", got)
	}
	os.Chmod(shim, 0o700)
	if s := claudeHooks(t.Context(), pane); s.Mods == nil || s.Mods.Claude != real || s.Mods.Cache != filepath.Join(p.Data, modsCache) {
		t.Errorf("claudeHooks: %+v", s.Mods)
	}
}
