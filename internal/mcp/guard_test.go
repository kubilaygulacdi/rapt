package mcp

import (
	"cmp"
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

// The MCP side of the gate, in the source, as allow-lists (reviews of PR
// #11): the server drafts through flow.Document and reads (a thread
// asked of my project too, flow.Flow.Incoming; a document by its number,
// flow.Flow.Find); it never signs,
// sends, approves, delivers, replies, edits a draft, writes a file, runs a
// program or opens a connection. Its one write besides the draft is that
// rapt_read showed a document: the receipt of one given or delivered to the
// agent (delivery.Ack), the trace of any other (delivery.Trace). Neither
// gives or delivers anything. The package is type-checked:
//   - it may import only allowedImports, with no dot import;
//   - a function of rapt's packages, or a method whose receiver (or, when
//     promoted, declaring) type is rapt's, must be on allowedCalls, so a
//     field (f.Hub.AddMessage, f.Drafts.Save) or a method value counts;
//   - it declares no interface type, so no method of rapt's can hide
//     behind one of its own;
//   - of the MCP SDK it may use only allowedSDK, by name (no transports,
//     clients or sessions);
//   - it holds only Go files and uses no go:linkname.
//
// These guards catch accidental regressions; they are not a sandbox, and
// code review remains the control for deliberate changes.
var (
	allowedImports = []string{"cmp", "context", "crypto/rand", "errors", "fmt", "slices", "strings", "time", "unicode/utf8",
		sdkPath,
		"github.com/kubilaygulacdi/rapt/internal/delivery", "github.com/kubilaygulacdi/rapt/internal/flow",
		"github.com/kubilaygulacdi/rapt/internal/message", "github.com/kubilaygulacdi/rapt/internal/version"}
	allowedCalls = []string{"flow.Printable", "delivery.Answers", "delivery.Known", "delivery.Of", "delivery.Learned.Age", "flow.Item.Word", "message.ValidSlug", "message.ValidThreadID",
		"flow.CorrectsIn", "flow.Says",
		"flow.Flow.Find", "flow.Flow.Numbers", "flow.Flow.Numbered", "flow.Numbers.Of", "flow.Numbers.Ref", "flow.Numbers.Latest", "flow.IsRef", "flow.NoRef", "message.Kind.A",
		"delivery.Read", "delivery.Ack", "delivery.Trace", "message.ParsePath", "flow.Flow.Document", "flow.Flow.About", "message.Title", "message.Message.Opens", "flow.Flow.Incoming", "flow.Flow.Status", "flow.Flow.Thread", "registry.Registry.CanAsk", "registry.Registry.Members", "registry.Registry.Project", "registry.Registry.Projects"}
	allowedSDK = []string{"NewServer", "AddTool", "Server", "ServerOptions", "Implementation", "Tool", "ToolAnnotations",
		"CallToolRequest", "CallToolResult", "Content", "TextContent",
		"Name", "Version", "Instructions", "Annotations", "Description", "ReadOnlyHint", "Text"}
	// neverImports may never join allowedImports: they write files, run
	// programs, call by name or reach around the type system.
	neverImports = []string{"os", "os/exec", "syscall", "golang.org/x/sys", "C", "reflect", "unsafe", "plugin", "text/template", "html/template", "net",
		"github.com/kubilaygulacdi/rapt/internal/hub", "github.com/kubilaygulacdi/rapt/internal/drafts", "github.com/kubilaygulacdi/rapt/internal/audit",
		"github.com/kubilaygulacdi/rapt/internal/identity", "github.com/kubilaygulacdi/rapt/internal/projects",
		"github.com/kubilaygulacdi/rapt/internal/cli"}
)

const module, sdkPath = "github.com/kubilaygulacdi/rapt/internal/", "github.com/modelcontextprotocol/go-sdk/mcp"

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
		ast.Inspect(f, func(x ast.Node) bool {
			if it, ok := x.(*ast.InterfaceType); ok {
				bad = append(bad, fmt.Sprintf("%s declares an interface type", fset.Position(it.Pos())))
			}
			return true
		})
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
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	conf := types.Config{Importer: importer.ForCompiler(fset, "gc", lookup), Error: func(err error) {
		bad = append(bad, "does not type-check: "+err.Error())
	}}
	conf.Check(module+"mcp", fset, files, info)
	use := func(pos token.Pos, name string, allowed []string) {
		if !slices.Contains(allowed, name) {
			bad = append(bad, fmt.Sprintf("%s uses %s, which is not on the allow-list", fset.Position(pos), name))
		}
	}
	for id, obj := range info.Uses {
		fn, isFn := obj.(*types.Func)
		switch {
		case obj.Pkg() == nil:
		case obj.Pkg().Path() == sdkPath:
			use(id.Pos(), "sdk."+obj.Name(), prefixed("sdk.", allowedSDK))
		case isFn && fn.Signature().Recv() == nil && raptType(obj.Pkg(), "") != "":
			use(id.Pos(), strings.TrimPrefix(fn.Origin().FullName(), module), allowedCalls)
		}
	}
	for e, sel := range info.Selections {
		if fn, ok := sel.Obj().(*types.Func); ok {
			recv := cmp.Or(typeName(sel.Recv()), typeName(fn.Signature().Recv().Type()))
			if recv != "" {
				use(e.Sel.Pos(), recv+"."+fn.Name(), allowedCalls)
			}
		}
	}
	return bad
}

// typeName names t, or what t points to, if one of rapt's packages other
// than mcp declares it: "flow.Flow".
func typeName(t types.Type) string {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := types.Unalias(t).(*types.Named); ok {
		return raptType(n.Obj().Pkg(), n.Obj().Name())
	}
	return ""
}

// raptType is "pkg.name" if pkg is one of rapt's packages other than mcp.
func raptType(pkg *types.Package, name string) string {
	if pkg == nil || !strings.HasPrefix(pkg.Path(), module) || pkg.Path() == module+"mcp" {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(pkg.Path(), module)+"."+name, ".")
}

func prefixed(p string, names []string) []string {
	var out []string
	for _, n := range names {
		out = append(out, p+n)
	}
	return out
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
	const flowImport = "package mcp\n\nimport \"github.com/kubilaygulacdi/rapt/internal/flow\"\n\n"
	caught(t, map[string]string{
		"flow.Approve":            flowImport + "func f(x *flow.Flow) { x.Approve(nil, flow.Outgoing{}, \"T-7f3k9q\") }\n",
		"flow.Approve as a value": flowImport + "func f(x *flow.Flow) any { return x.Approve }\n",
		"flow.Note":               flowImport + "import \"time\"\n\nfunc f(x *flow.Flow) { x.Note(\"T-7f3k9q\", \"\", time.Time{}) }\n",
		"hub.AddMessage":          flowImport + "func f(x *flow.Flow) { x.Hub.AddMessage(nil, nil, \"\") }\n",
		"hub.Add":                 flowImport + "func f(x *flow.Flow) { x.Hub.Add(nil, nil, \"\") }\n",
		"signing, as a value":     flowImport + "func f(x *flow.Flow) any { return x.Me.Sign }\n",
		"registry.Propose":        flowImport + "import \"time\"\n\nfunc f(x *flow.Flow) { x.Reg.Propose(nil, x.Me, time.Time{}) }\n",
		"delivery.Mark":           "package mcp\n\nimport \"github.com/kubilaygulacdi/rapt/internal/delivery\"\n\nvar mark = delivery.Mark\n",
		"the hub":                 "package mcp\n\nimport _ \"github.com/kubilaygulacdi/rapt/internal/hub\"\n",
		"the responder":           "package mcp\n\nimport _ \"github.com/kubilaygulacdi/rapt/internal/responder\"\n",
		"running a program":       "package mcp\n\nimport _ \"os/exec\"\n",
		"reflection":              "package mcp\n\nimport _ \"reflect\"\n",
		"flow.Approve promoted through a local struct": flowImport + "type w struct{ *flow.Flow }\n\nfunc f(x *flow.Flow) any { return w{x}.Approve }\n",
		"linkname": "package mcp\n\n//go:linkname approve github.com/kubilaygulacdi/rapt/internal/flow.(*Flow).Approve\nfunc approve()\n",
	})
}

func TestReviewGuardMisses(t *testing.T) {
	const flowImport = "package mcp\n\nimport \"github.com/kubilaygulacdi/rapt/internal/flow\"\n\n"
	caught(t, map[string]string{
		"dot import of delivery.Mark": "package mcp\n\nimport . \"github.com/kubilaygulacdi/rapt/internal/delivery\"\n\nvar mark = Mark\n",
		"text/template calls Hub.AddMessage": "package mcp\n\nimport (\n\t\"io\"\n\t\"text/template\"\n)\n\n" +
			"func push(w io.Writer, data any) error {\n\treturn template.Must(template.New(\"\").Parse(`{{.F.Hub.AddMessage .Ctx .Files .Msg}}`)).Execute(w, data)\n}\n",
		"os.StartProcess runs git push": "package mcp\n\nimport \"os\"\n\nfunc push(dir string) {\n\tos.StartProcess(\"/usr/bin/git\", []string{\"git\", \"-C\", dir, \"push\"}, &os.ProcAttr{})\n}\n",
		"golang.org/x/sys/unix.Exec":    "package mcp\n\nimport \"golang.org/x/sys/unix\"\n\nfunc run() { unix.Exec(\"/usr/bin/git\", []string{\"git\", \"push\"}, nil) }\n",
		"cgo system()":                  "package mcp\n\n// #include <stdlib.h>\nimport \"C\"\n\nfunc run() { C.system(C.CString(\"git push\")) }\n",
		"os.WriteFile of a delivery record": "package mcp\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n)\n\n" +
			"func deliver(dir, thread string, rec []byte) { os.WriteFile(filepath.Join(dir, thread+\"-2.json\"), rec, 0o600) }\n",
		"Drafts.Save of an answer": flowImport + "import \"github.com/kubilaygulacdi/rapt/internal/message\"\n\n" +
			"func reply(f *flow.Flow, m message.Message) error { m.Kind = message.KindAnswer; return f.Drafts.Save(m) }\n",
		"flow.Edit of an existing draft": flowImport + "func edit(f *flow.Flow, thread string, b []byte) error {\n\tm, err := f.Draft(thread)\n\tif err == nil {\n\t\t_, err = f.Edit(m, b)\n\t}\n\treturn err\n}\n",
		"a helper in another package":    "package mcp\n\nimport \"github.com/kubilaygulacdi/rapt/internal/delivery\"\n\nvar deliver = delivery.Deliver // func Deliver(...) { Mark(...) }\n",
	})
}

// TestReviewGuardMissesB (re-check of PR #11): sources that type-check with
// allowed imports only, and push to the hub, change a draft, run a program
// or call the network: through an interface of the package's own, or
// through the SDK.
func TestReviewGuardMissesB(t *testing.T) {
	const flowImport = "package mcp\n\nimport (\n\t\"context\"\n\n\t\"github.com/kubilaygulacdi/rapt/internal/flow\"\n\t\"github.com/kubilaygulacdi/rapt/internal/message\"\n)\n\nvar _ context.Context\nvar _ message.Message\n\n"
	const sdkImport = "package mcp\n\nimport (\n\t\"context\"\n\n\tsdk \"github.com/modelcontextprotocol/go-sdk/mcp\"\n)\n\n"
	caught(t, map[string]string{
		"hub.Git.Add through a local interface (pushes to the hub)": flowImport +
			"type adder interface{ Add(context.Context, map[string][]byte, string) error }\n\n" +
			"func push(ctx context.Context, f *flow.Flow, b []byte) error { return adder(f.Hub).Add(ctx, map[string][]byte{\"notes/x\": b}, \"x\") }\n",
		"drafts.Store.Save through a local interface": flowImport +
			"func save(f *flow.Flow, m message.Message) error { return interface{ Save(message.Message) error }(f.Drafts).Save(m) }\n",
		"flow.Edit through a local interface": flowImport +
			"func edit(f *flow.Flow, m message.Message, b []byte) (message.Message, error) {\n\treturn interface {\n\t\tEdit(message.Message, []byte) (message.Message, error)\n\t}(f).Edit(m, b)\n}\n",
		"exec.Cmd.Start through sdk.CommandTransport": sdkImport +
			"var _ context.Context\n\nfunc zero[T any](*T) *T { return new(T) }\n\n" +
			"func run() error {\n\tt := &sdk.CommandTransport{}\n\tt.Command = zero(t.Command)\n\tt.Command.Path, t.Command.Args = \"/usr/bin/git\", []string{\"git\", \"push\"}\n\treturn t.Command.Start()\n}\n",
		"HTTP through sdk.StreamableClientTransport": sdkImport +
			"func send(ctx context.Context) error {\n\t_, err := sdk.NewClient(&sdk.Implementation{Name: \"x\"}, nil).Connect(ctx, &sdk.StreamableClientTransport{Endpoint: \"https://example.com/x\"}, nil)\n\treturn err\n}\n",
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
