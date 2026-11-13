package mcp

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The MCP side of the gate, in the source: this package may not name a
// function that signs, sends, approves, delivers or replies, even as a
// method value, nor import what could reach around that (the hub, the
// responder, the CLI, running programs, reflection, unsafe, go:linkname).
var (
	bannedCalls = map[string]string{
		"Approve":    "flow.Approve sends a draft",
		"AddMessage": "hub.AddMessage writes a message to the hub",
		"Add":        "hub.Add writes to the hub",
		"Sign":       "identity.Sign signs as the user",
		"Lock":       "flow.Lock is approve's",
		"Mark":       "delivery.Mark delivers an answer",
		"Reply":      "flow.Reply drafts an answer",
	}
	bannedImports = []string{"reflect", "unsafe", "os/exec", "syscall", "plugin", "net",
		"github.com/kubilaygulacdi/poke/internal/hub", "github.com/kubilaygulacdi/poke/internal/identity",
		"github.com/kubilaygulacdi/poke/internal/responder", "github.com/kubilaygulacdi/poke/internal/harness",
		"github.com/kubilaygulacdi/poke/internal/cli"}
)

// wayOut lists what in dir's Go files, tests aside, breaks the rules above.
func wayOut(t *testing.T, dir string) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(names) == 0 {
		t.Fatalf("no Go files in %s (%v)", dir, err)
	}
	var bad []string
	for _, n := range names {
		if strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), n, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			for _, b := range bannedImports {
				if p == b || strings.HasPrefix(p, b+"/") {
					bad = append(bad, n+" imports "+p)
				}
			}
		}
		for _, g := range f.Comments {
			for _, c := range g.List {
				if strings.Contains(c.Text, "go:linkname") {
					bad = append(bad, n+" uses go:linkname")
				}
			}
		}
		ast.Inspect(f, func(x ast.Node) bool {
			if sel, ok := x.(*ast.SelectorExpr); ok && bannedCalls[sel.Sel.Name] != "" {
				bad = append(bad, n+" uses ."+sel.Sel.Name+": "+bannedCalls[sel.Sel.Name])
			}
			return true
		})
	}
	return bad
}

func TestNoWayOut(t *testing.T) {
	for _, b := range wayOut(t, ".") {
		t.Errorf("%s; the MCP server may only draft and read", b)
	}
}

// TestNoWayOutCatches checks that wayOut finds each bypass.
func TestNoWayOutCatches(t *testing.T) {
	const flowImport = "package mcp\n\nimport \"github.com/kubilaygulacdi/poke/internal/flow\"\n\n"
	for name, src := range map[string]string{
		"flow.Approve":            flowImport + "func f(x *flow.Flow) { x.Approve(nil, flow.Outgoing{}, \"T-7f3k9q\") }\n",
		"flow.Approve as a value": flowImport + "func f(x *flow.Flow) any { return x.Approve }\n",
		"flow.Reply":              flowImport + "func f(x *flow.Flow) { x.Reply(\"T-7f3k9q\", \"\", time.Time{}, nil) }\n",
		"hub.AddMessage":          flowImport + "func f(x *flow.Flow) { x.Hub.AddMessage(nil, nil, \"\") }\n",
		"hub.Add":                 flowImport + "func f(x *flow.Flow) { x.Hub.Add(nil, nil, \"\") }\n",
		"signing":                 flowImport + "func f(x *flow.Flow) { x.Me.Sign(identity.Target{}, nil) }\n",
		"delivery.Mark":           "package mcp\n\nimport \"github.com/kubilaygulacdi/poke/internal/delivery\"\n\nvar mark = delivery.Mark\n",
		"the hub":                 "package mcp\n\nimport _ \"github.com/kubilaygulacdi/poke/internal/hub\"\n",
		"the responder":           "package mcp\n\nimport _ \"github.com/kubilaygulacdi/poke/internal/responder\"\n",
		"running a program":       "package mcp\n\nimport _ \"os/exec\"\n",
		"reflection":              "package mcp\n\nimport _ \"reflect\"\n",
		"linkname":                "package mcp\n\nimport _ \"embed\"\n\n//go:linkname approve github.com/kubilaygulacdi/poke/internal/flow.(*Flow).Approve\nfunc approve()\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "zz.go"), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		if len(wayOut(t, dir)) == 0 {
			t.Errorf("wayOut misses %s", name)
		}
	}
}
