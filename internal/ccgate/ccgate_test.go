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

// TestCheck: an Elicitation hook in any settings file, plugin hook file,
// agent or skill Claude Code reads names that file; another plugin file,
// or a hook elsewhere, does not count; any change to a file read changes
// the fingerprint.
func TestCheck(t *testing.T) {
	home, root, managed := t.TempDir(), t.TempDir(), t.TempDir()
	s := Settings{Home: home, Managed: managed, Roots: []string{root, "relative"}}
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
	put(filepath.Join(home, "plugins", "cache", "x", "transcripts", "a.json"), "Elicitation")
	put(filepath.Join(home, "plugins", "cache", "x", "README.md"), "Elicitation")
	put(filepath.Join(root, "notes", "settings.json"), "Elicitation")
	put(filepath.Join(home, "settings.json"), `{"hooks":{"PreToolUse":[]}}`)
	if _, hook := s.Check(); hook != "" {
		t.Fatalf("hook in %s", hook)
	}
	for _, p := range []string{
		filepath.Join(home, "settings.json"), filepath.Join(home, "settings.local.json"),
		filepath.Join(root, ".claude", "settings.json"), filepath.Join(root, ".claude", "settings.local.json"),
		filepath.Join(root, ".claude", "agents", "a.md"), filepath.Join(home, "skills", "s", "SKILL.md"),
		filepath.Join(home, "plugins", "cache", "m", "p", "1.0", "hooks", "hooks.json"),
		filepath.Join(home, "plugins", "cache", "m", "p", "1.0", ".claude-plugin", "plugin.json"),
		filepath.Join(managed, "managed-settings.json"), filepath.Join(managed, "managed-settings.d", "10.json"),
	} {
		old, _ := os.ReadFile(p)
		put(p, `{"hooks":{"ElicitationResult":[]}}`)
		if _, hook := s.Check(); hook != p {
			t.Errorf("a hook in %s: found %q", p, hook)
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
