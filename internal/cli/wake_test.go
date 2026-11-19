package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/wake"
)

// runHook runs rapt with args, a fake environment and stdin.
func runHook(t *testing.T, env map[string]string, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = Run(context.Background(), args, Env{
		Stdout: &out, Stderr: &errOut, Stdin: strings.NewReader(stdin),
		Getenv: func(k string) string { return env[k] },
	})
	return code, out.String(), errOut.String()
}

func TestWakeCmd(t *testing.T) {
	home := t.TempDir()
	const token = "ABCDEFGHIJKLMNOPQRSTUVWX23"
	shim := filepath.Join(home, "data", "shim", token)
	if err := os.MkdirAll(shim, 0o700); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"RAPT_HOME": home, "RAPT_SHIM": token, "RAPT_PANE": "1:2"}
	dir, _ := wake.Dir(shim, "1:2")
	lock, err := wake.Arm(dir)
	if err != nil {
		t.Fatal(err)
	}
	ev := wake.Event{Kind: wake.Request, Thread: "T-7f3k9q", From: "ada", Project: "core-api", FromProject: "checkout-web"}
	if err := wake.Queue(dir, ev); err != nil {
		t.Fatal(err)
	}
	// Another watcher serves the pane: this one ends at once, silently.
	if code, out, errOut := runHook(t, env, `{"hook_event_name":"Stop"}`, "wake"); code != 0 || out != "" || errOut != "" {
		t.Errorf("with the pane armed: %d %q %q", code, out, errOut)
	}
	lock.Close()
	code, out, errOut := runHook(t, env, `{"hook_event_name":"SessionStart"}`, "wake")
	if code != 2 || out != "" || errOut != wake.Message([]wake.Event{ev}) {
		t.Errorf("rapt wake: %d %q, stderr %q", code, out, errOut)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 || ents[0].Name() != "lock" {
		t.Errorf("the queue still holds %v", ents)
	}

	// Not a claude of a rapt ui pane: exit 0 at once, and nothing made.
	other := filepath.Join(home, "data", "shim", "ZZZZZZZZZZZZZZZZZZZZZZZZZZ")
	for name, e := range map[string]map[string]string{
		"no RAPT_SHIM":           {"RAPT_HOME": home, "RAPT_PANE": "1:2"},
		"a RAPT_SHIM path":       {"RAPT_HOME": home, "RAPT_SHIM": "../shim/" + token, "RAPT_PANE": "1:2"},
		"no RAPT_PANE":           {"RAPT_HOME": home, "RAPT_SHIM": token},
		"a RAPT_PANE path":       {"RAPT_HOME": home, "RAPT_SHIM": token, "RAPT_PANE": "../../x"},
		"a workspace gone":       {"RAPT_HOME": home, "RAPT_SHIM": filepath.Base(other), "RAPT_PANE": "1:2"},
		"no rapt home":           {"RAPT_HOME": "relative", "RAPT_SHIM": token, "RAPT_PANE": "1:2"},
		"another rapt home":      {"RAPT_HOME": t.TempDir(), "RAPT_SHIM": token, "RAPT_PANE": "1:2"},
		"a pane id out of range": {"RAPT_HOME": home, "RAPT_SHIM": token, "RAPT_PANE": "1:12345678901"},
	} {
		if code, out, errOut := runHook(t, e, "", "wake"); code != 0 || out != "" || errOut != "" {
			t.Errorf("%s: %d %q %q", name, code, out, errOut)
		}
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Errorf("rapt wake made a gone workspace's shim: %v", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(shim, 0o755); err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := runHook(t, env, "", "wake"); code != 0 || errOut != "" {
			t.Errorf("a shim others can read: %d %q", code, errOut)
		}
	}
}

func TestWakeGuardCmd(t *testing.T) {
	repo := t.TempDir()
	home := filepath.Join(repo, ".rapt-home")
	env := map[string]string{"RAPT_HOME": home, "CLAUDE_PROJECT_DIR": repo}
	read := func(p string) string {
		b, _ := json.Marshal(map[string]any{"tool_name": "Read", "cwd": repo, "tool_input": map[string]string{"file_path": p}})
		return string(b)
	}
	for _, tt := range []struct {
		name, input string
		env         map[string]string
		code        int
	}{
		{"in the repo", read(filepath.Join(repo, "main.go")), env, 0},
		{"outside", read(filepath.Join(filepath.Dir(repo), "x")), env, 2},
		{"rapt's data", read(filepath.Join(home, "data", "key.pem")), env, 2},
		{"rapt's config", read(filepath.Join(home, "config", "key.pem")), env, 2},
		{"no project dir", read(filepath.Join(repo, "main.go")), map[string]string{"RAPT_HOME": home}, 2},
		{"no rapt home", read(filepath.Join(repo, "main.go")), map[string]string{"RAPT_HOME": "relative", "CLAUDE_PROJECT_DIR": repo}, 2},
	} {
		code, out, errOut := runHook(t, tt.env, tt.input, "wake", "--guard")
		if code != tt.code || out != "" || (code == 0) != (errOut == "") {
			t.Errorf("%s: %d %q, stderr %q", tt.name, code, out, errOut)
		}
	}
}

func TestWakeHidden(t *testing.T) {
	if _, out, _ := run(t, nil, "help"); strings.Contains(out, "wake") {
		t.Errorf("rapt help lists wake:\n%s", out)
	}
	if code, out, _ := run(t, nil, "help", "wake"); code != 0 || !strings.Contains(out, "Usage: rapt wake [flags]") {
		t.Errorf("rapt help wake: %d\n%s", code, out)
	}
}

func TestWakeSettings(t *testing.T) {
	const exe = "/opt/rapt bin/rapt"
	type hooks map[string][]struct {
		Matcher string
		Hooks   []map[string]any
	}
	var s struct {
		Hooks       hooks
		Permissions struct{ Allow, Deny []string }
		Sandbox     struct{ Enabled bool }
	}
	for _, rules := range []string{`{"permissions":{"deny":["Read(//data/**)"]},"sandbox":{"enabled":true}}`, ""} {
		s.Hooks, s.Permissions.Deny = nil, nil
		if err := json.Unmarshal([]byte(wakeSettings(exe, rules)), &s); err != nil {
			t.Fatal(err)
		}
		if rules != "" && (!slices.Equal(s.Permissions.Deny, []string{"Read(//data/**)"}) || !s.Sandbox.Enabled) {
			t.Errorf("rapt's rules lost: %+v", s)
		}
		if !slices.Equal(s.Permissions.Allow, []string{"mcp__rapt__rapt_read", "mcp__rapt__rapt_request", "mcp__rapt__rapt_draft_answer"}) || len(s.Hooks) != 3 {
			t.Errorf("allow %q, hooks %v", s.Permissions.Allow, s.Hooks)
		}
		for _, ev := range []string{"SessionStart", "UserPromptSubmit", "Stop"} {
			h := s.Hooks[ev]
			if len(h) != 1 || len(h[0].Hooks) != 1 || h[0].Matcher != "" {
				t.Fatalf("%s: %+v", ev, h)
			}
			got, _ := json.Marshal(h[0].Hooks[0])
			if want := `{"args":["wake"],"asyncRewake":true,"command":"/opt/rapt bin/rapt","timeout":604800,"type":"command"}`; string(got) != want {
				t.Errorf("%s hook %s, want %s", ev, got, want)
			}
		}
	}

	var a map[string]struct {
		Description, Prompt, Model string
		Tools                      []string
		Hooks                      hooks
	}
	if err := json.Unmarshal([]byte(researchAgent(exe)), &a); err != nil || len(a) != 1 {
		t.Fatalf("agents %v: %v", a, err)
	}
	r := a["rapt-research"]
	if !slices.Equal(r.Tools, []string{"Read", "Grep", "Glob", "mcp__rapt__rapt_request", "mcp__rapt__rapt_draft_answer"}) || r.Model != "sonnet" ||
		!strings.Contains(r.Prompt, "rapt_request") || !strings.Contains(r.Prompt, "rapt_draft_answer") || !strings.Contains(r.Description, "only the thread id") {
		t.Errorf("rapt-research: %+v", r)
	}
	pre := r.Hooks["PreToolUse"]
	if len(pre) != 1 || len(r.Hooks) != 1 || pre[0].Matcher != "Read|Grep|Glob" || len(pre[0].Hooks) != 1 {
		t.Fatalf("guard hooks: %+v", r.Hooks)
	}
	if got, _ := json.Marshal(pre[0].Hooks[0]); string(got) != `{"args":["wake","--guard"],"command":"/opt/rapt bin/rapt","type":"command"}` {
		t.Errorf("guard hook %s", got)
	}
}
