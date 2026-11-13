package mcp

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The MCP side of the gate, in the source, as allow-lists (review of PR
// #11): the server drafts through flow.Ask and reads; it never signs,
// sends, approves, delivers, replies, edits a draft, writes a file or runs a
// program. allowedImports are all the package may import, and allowedCalls
// all the functions and methods of poke's own packages it may use, found by
// type, so a field (f.Hub.AddMessage, f.Drafts.Save), a method value or a
// dot import counts too.
var (
	allowedImports = []string{"cmp", "context", "crypto/rand", "fmt", "slices", "strings", "time", "unicode/utf8",
		"github.com/modelcontextprotocol/go-sdk/mcp",
		"github.com/kubilaygulacdi/poke/internal/delivery", "github.com/kubilaygulacdi/poke/internal/flow",
		"github.com/kubilaygulacdi/poke/internal/message", "github.com/kubilaygulacdi/poke/internal/version"}
	allowedCalls = []string{"(*flow.Flow).Ask", "flow.Printable", "delivery.Answers", "delivery.Of",
		"(*registry.Registry).CanPoke", "(*registry.Registry).Members", "(*registry.Registry).Project", "(*registry.Registry).Projects",
		"message.ValidSlug", "message.ValidThreadID"}
	// neverImports may never join allowedImports: they write files, run
	// programs, call by name or reach around the type system.
	neverImports = []string{"os", "os/exec", "syscall", "golang.org/x/sys", "C", "reflect", "unsafe", "plugin", "text/template", "html/template", "net",
		"github.com/kubilaygulacdi/poke/internal/hub", "github.com/kubilaygulacdi/poke/internal/drafts", "github.com/kubilaygulacdi/poke/internal/audit",
		"github.com/kubilaygulacdi/poke/internal/identity", "github.com/kubilaygulacdi/poke/internal/responder",
		"github.com/kubilaygulacdi/poke/internal/harness", "github.com/kubilaygulacdi/poke/internal/cli"}
)

const module = "github.com/kubilaygulacdi/poke/internal/"

// exports maps each package the module builds on to its compiled export
// data, from 'go list -export'.
var exports = sync.OnceValues(func() (map[string]string, error) {
	cmd := exec.Command("go", "list", "-export", "-deps", "-f", "{{.ImportPath}}={{.Export}}", "./...")
	cmd.Dir = filepath.Join("..", "..")
	out, err := cmd.Output()
	m := map[string]string{}
	for line := range strings.Lines(string(out)) {
		p, file, _ := strings.Cut(strings.TrimSpace(line), "=")
		m[p] = file
	}
	return m, err
})

// wayOut lists what in dir, Go tests aside, breaks the allow-lists.
func wayOut(t *testing.T, dir string) []string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("needs go on PATH")
	}
	exp, err := exports()
	if err != nil {
		t.Fatalf("go list -export: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	fset := token.NewFileSet()
	var files []*ast.File
	for _, e := range entries {
		n := filepath.Join(dir, e.Name())
		if !strings.HasSuffix(n, ".go") || e.IsDir() {
			bad = append(bad, n+" is not a Go file")
			continue
		}
		if strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, n, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if imp.Name != nil && imp.Name.Name == "." || !slices.Contains(allowedImports, p) {
				bad = append(bad, fmt.Sprintf("%s imports %s, which is not on the allow-list (or is a dot import)", n, strings.TrimSpace(nameOf(imp)+" "+p)))
			}
		}
		for _, g := range f.Comments {
			for _, c := range g.List {
				if strings.Contains(c.Text, "go:linkname") {
					bad = append(bad, n+" uses go:linkname")
				}
			}
		}
	}
	lookup := func(p string) (io.ReadCloser, error) {
		if exp[p] == "" {
			return nil, fmt.Errorf("no export data for %s", p)
		}
		return os.Open(exp[p])
	}
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
	conf := types.Config{Importer: importer.ForCompiler(fset, "gc", lookup), Error: func(err error) {
		bad = append(bad, "does not type-check: "+err.Error())
	}}
	conf.Check(module+"mcp", fset, files, info)
	for id, obj := range info.Uses {
		fn, ok := obj.(*types.Func)
		if !ok || fn.Pkg() == nil || !strings.HasPrefix(fn.Pkg().Path(), module) || fn.Pkg().Path() == module+"mcp" {
			continue
		}
		if name := strings.ReplaceAll(fn.Origin().FullName(), module, ""); !slices.Contains(allowedCalls, name) {
			bad = append(bad, fmt.Sprintf("%s uses %s, which is not on the allow-list", fset.Position(id.Pos()), name))
		}
	}
	return bad
}

func nameOf(imp *ast.ImportSpec) string {
	if imp.Name == nil {
		return ""
	}
	return imp.Name.Name
}

func TestNoWayOut(t *testing.T) {
	for _, b := range wayOut(t, ".") {
		t.Errorf("%s; the MCP server may only draft and read", b)
	}
	for _, p := range allowedImports {
		for _, n := range neverImports {
			if p == n || strings.HasPrefix(p, n+"/") {
				t.Errorf("allowedImports holds %s: %s may never be imported by the MCP server", p, n)
			}
		}
	}
}

// TestNoWayOutCatches checks that wayOut finds each bypass, and
// TestReviewGuardMisses (review of PR #11) those it once missed.
func TestNoWayOutCatches(t *testing.T) {
	const flowImport = "package mcp\n\nimport \"github.com/kubilaygulacdi/poke/internal/flow\"\n\n"
	caught(t, map[string]string{
		"flow.Approve":            flowImport + "func f(x *flow.Flow) { x.Approve(nil, flow.Outgoing{}, \"T-7f3k9q\") }\n",
		"flow.Approve as a value": flowImport + "func f(x *flow.Flow) any { return x.Approve }\n",
		"flow.Reply":              flowImport + "import \"time\"\n\nfunc f(x *flow.Flow) { x.Reply(\"T-7f3k9q\", \"\", time.Time{}, nil) }\n",
		"hub.AddMessage":          flowImport + "func f(x *flow.Flow) { x.Hub.AddMessage(nil, nil, \"\") }\n",
		"hub.Add":                 flowImport + "func f(x *flow.Flow) { x.Hub.Add(nil, nil, \"\") }\n",
		"signing, as a value":     flowImport + "func f(x *flow.Flow) any { return x.Me.Sign }\n",
		"registry.Propose":        flowImport + "import \"time\"\n\nfunc f(x *flow.Flow) { x.Reg.Propose(nil, x.Me, time.Time{}) }\n",
		"delivery.Mark":           "package mcp\n\nimport \"github.com/kubilaygulacdi/poke/internal/delivery\"\n\nvar mark = delivery.Mark\n",
		"the hub":                 "package mcp\n\nimport _ \"github.com/kubilaygulacdi/poke/internal/hub\"\n",
		"the responder":           "package mcp\n\nimport _ \"github.com/kubilaygulacdi/poke/internal/responder\"\n",
		"running a program":       "package mcp\n\nimport _ \"os/exec\"\n",
		"reflection":              "package mcp\n\nimport _ \"reflect\"\n",
		"linkname":                "package mcp\n\n//go:linkname approve github.com/kubilaygulacdi/poke/internal/flow.(*Flow).Approve\nfunc approve()\n",
	})
}

func TestReviewGuardMisses(t *testing.T) {
	const flowImport = "package mcp\n\nimport \"github.com/kubilaygulacdi/poke/internal/flow\"\n\n"
	caught(t, map[string]string{
		"dot import of delivery.Mark": "package mcp\n\nimport . \"github.com/kubilaygulacdi/poke/internal/delivery\"\n\nvar mark = Mark\n",
		"text/template calls Hub.AddMessage": "package mcp\n\nimport (\n\t\"io\"\n\t\"text/template\"\n)\n\n" +
			"func push(w io.Writer, data any) error {\n\treturn template.Must(template.New(\"\").Parse(`{{.F.Hub.AddMessage .Ctx .Files .Msg}}`)).Execute(w, data)\n}\n",
		"os.StartProcess runs git push": "package mcp\n\nimport \"os\"\n\nfunc push(dir string) {\n\tos.StartProcess(\"/usr/bin/git\", []string{\"git\", \"-C\", dir, \"push\"}, &os.ProcAttr{})\n}\n",
		"golang.org/x/sys/unix.Exec":    "package mcp\n\nimport \"golang.org/x/sys/unix\"\n\nfunc run() { unix.Exec(\"/usr/bin/git\", []string{\"git\", \"push\"}, nil) }\n",
		"cgo system()":                  "package mcp\n\n// #include <stdlib.h>\nimport \"C\"\n\nfunc run() { C.system(C.CString(\"git push\")) }\n",
		"os.WriteFile of a delivery record": "package mcp\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n)\n\n" +
			"func deliver(dir, thread string, rec []byte) { os.WriteFile(filepath.Join(dir, thread+\"-2.json\"), rec, 0o600) }\n",
		"Drafts.Save of an answer": flowImport + "import \"github.com/kubilaygulacdi/poke/internal/message\"\n\n" +
			"func reply(f *flow.Flow, m message.Message) error { m.Kind = message.KindAnswer; return f.Drafts.Save(m) }\n",
		"flow.Edit of an existing draft": flowImport + "func edit(f *flow.Flow, thread string, b []byte) error {\n\tm, err := f.Draft(thread)\n\tif err == nil {\n\t\t_, err = f.Edit(m, b)\n\t}\n\treturn err\n}\n",
		"a helper in another package":    "package mcp\n\nimport \"github.com/kubilaygulacdi/poke/internal/delivery\"\n\nvar deliver = delivery.Deliver // func Deliver(...) { Mark(...) }\n",
	})
}

// caught checks that wayOut reports each source, as the one file of a
// package, and that the bypass, not a mere type error, is what it reports
// where the source type-checks.
func caught(t *testing.T, srcs map[string]string) {
	t.Helper()
	for name, src := range srcs {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "zz.go"), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		bad := wayOut(t, dir)
		if len(bad) == 0 || !strings.Contains(name, "helper") && allTypeErrors(bad) {
			t.Errorf("wayOut misses %s: %q", name, bad)
		}
	}
}

func allTypeErrors(bad []string) bool {
	return !slices.ContainsFunc(bad, func(b string) bool { return !strings.HasPrefix(b, "does not type-check") })
}
