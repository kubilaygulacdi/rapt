package cli

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	raptmcp "github.com/kubilaygulacdi/rapt/internal/mcp"
)

// TestPaneToolNames: every MCP tool name a pane's claude is given (the
// allow list and the guard's matcher in its settings, and the research
// agent's tools) names a server in its MCP config and a tool that server
// offers: 'rapt mcp --research', whose research tools need Incoming.
func TestPaneToolNames(t *testing.T) {
	flags := map[string]string{}
	for _, f := range claudeFlags("/opt/rapt/bin/rapt", "") {
		k, v, _ := strings.Cut(f, "=")
		flags[k] = v
	}
	var cfg struct {
		Servers map[string]struct{ Args []string } `json:"mcpServers"`
	}
	var settings struct {
		Permissions struct{ Allow []string }
		Hooks       struct{ PreToolUse []struct{ Matcher string } }
	}
	var agents map[string]struct{ Tools []string }
	for k, v := range map[string]any{"--mcp-config": &cfg, "--settings": &settings, "--agents": &agents} {
		if err := json.Unmarshal([]byte(flags[k]), v); err != nil {
			t.Fatalf("%s: %v", k, err)
		}
	}
	if s, ok := cfg.Servers["rapt"]; len(cfg.Servers) != 1 || !ok || !slices.Equal(s.Args, []string{"mcp", "--research"}) {
		t.Fatalf("the pane's MCP config is %+v, want rapt mcp --research only", cfg.Servers)
	}

	st, ct := sdk.NewInMemoryTransports()
	ss, err := raptmcp.New(raptmcp.Deps{Incoming: func(context.Context, string) (raptmcp.Incoming, error) {
		return raptmcp.Incoming{}, nil
	}}).Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "test"}, nil).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	offered := map[string]bool{}
	for _, tool := range list.Tools {
		offered["mcp__rapt__"+tool.Name] = true
	}

	names := slices.Clone(settings.Permissions.Allow)
	for _, h := range settings.Hooks.PreToolUse {
		names = append(names, strings.Split(h.Matcher, "|")...)
	}
	for _, a := range agents {
		names = append(names, a.Tools...)
	}
	checked := 0
	for _, n := range names {
		if strings.HasPrefix(n, "mcp__") {
			checked++
			if !offered[n] {
				t.Errorf("the pane's claude is given %s, which rapt mcp --research does not offer", n)
			}
		}
	}
	if checked < 4 {
		t.Errorf("only %d MCP tool names found in %q", checked, names)
	}
}
