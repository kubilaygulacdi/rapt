package delivery

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestMarkOnlyInDeliver (review of PR #11): only 'rapt deliver' and the
// inbox TUI's deliver screen record a delivery, after their human typed the
// thread id on their terminal: Mark is used only in Deliver, and Deliver
// only in those two, tests aside, even as a value, and no file dot-imports
// this package. In internal/tui/inbox, confirm, which delivers the gate's
// bytes, is used only in gateKey, the key handler, which only Update calls;
// what lets its y count, the confirm line ('c' as a gate's mode), its
// query's number (fence) and the count of the terminal's answers, is set
// only in gateMsg, which only Update calls; nothing takes their address;
// and only gateMsg sends the query (RequestPrimaryDeviceAttributes).
func TestMarkOnlyInDeliver(t *testing.T) {
	root := filepath.Join("..", "..")
	got := map[string][]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() && (d.Name() == ".git" || d.Name() == "testdata") {
			if err == nil {
				err = filepath.SkipDir
			}
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
		if err != nil {
			return err
		}
		dir, _ := filepath.Rel(root, filepath.Dir(p))
		for _, imp := range f.Imports {
			if imp.Path.Value == `"github.com/kubilaygulacdi/rapt/internal/delivery"` && imp.Name != nil && imp.Name.Name == "." {
				got["."] = append(got["."], p+" dot-imports delivery")
			}
		}
		for _, decl := range f.Decls {
			where := filepath.ToSlash(dir) + ".(package level)"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				where = filepath.ToSlash(dir) + "." + fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				inbox := filepath.ToSlash(dir) == "internal/tui/inbox"
				if sel, ok := n.(*ast.SelectorExpr); ok && (inbox && slices.Contains([]string{"confirm", "gateKey", "gateMsg"}, sel.Sel.Name) || sel.Sel.Name == "RequestPrimaryDeviceAttributes") {
					got[sel.Sel.Name] = append(got[sel.Sel.Name], where)
				} else if u, ok := n.(*ast.UnaryExpr); ok && u.Op == token.AND && slices.Contains([]string{"mode", "fence", "answers"}, field(u.X)) {
					got["&"] = append(got["&"], where)
				}
				for _, set := range sets(n) {
					if inbox && !slices.Contains(got[set], where) {
						got[set] = append(got[set], where)
					}
				}
				for _, name := range []string{"Mark", "Deliver"} {
					if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == name {
						got[name] = append(got[name], where)
					} else if id, ok := n.(*ast.Ident); ok && id.Name == name && where != "internal/delivery."+name && filepath.ToSlash(dir) == "internal/delivery" {
						got[name] = append(got[name], where)
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"Mark": {"internal/delivery.Deliver"}, "Deliver": {"internal/cli.deliverCmd", "internal/tui/inbox.confirm"}, ".": nil,
		"confirm": {"internal/tui/inbox.gateKey"}, "gateKey": {"internal/tui/inbox.Update"}, "gateMsg": {"internal/tui/inbox.Update"},
		"mode='c'": {"internal/tui/inbox.gateMsg"}, "fence=": {"internal/tui/inbox.gateMsg"}, "answers=": {"internal/tui/inbox.gateMsg"},
		"RequestPrimaryDeviceAttributes": {"internal/tui/inbox.gateMsg"}, "&": nil}
	for name, w := range want {
		if !slices.Equal(got[name], w) {
			t.Errorf("%s is used in %v; only %v may record a delivery", name, got[name], w)
		}
	}
}

// field is the field e selects, or "".
func field(e ast.Expr) string {
	if s, ok := e.(*ast.SelectorExpr); ok {
		return s.Sel.Name
	}
	return ""
}

// sets names what n sets of an inbox gate's confirm state: "fence=" and
// "answers=" for any assignment, increment or composite literal field,
// "mode='c'" for 'c' (or a value it cannot pair).
func sets(n ast.Node) (out []string) {
	set := func(name string, v ast.Expr) {
		if l, ok := v.(*ast.BasicLit); name == "fence" || name == "answers" {
			out = append(out, name+"=")
		} else if name == "mode" && (v == nil || ok && l.Value == "'c'") {
			out = append(out, "mode='c'")
		}
	}
	switch n := n.(type) {
	case *ast.AssignStmt:
		for i, l := range n.Lhs {
			var v ast.Expr
			if len(n.Rhs) == len(n.Lhs) {
				v = n.Rhs[i]
			}
			set(field(l), v)
		}
	case *ast.IncDecStmt:
		set(field(n.X), nil)
	case *ast.KeyValueExpr:
		if k, ok := n.Key.(*ast.Ident); ok {
			set(k.Name, n.Value)
		}
	}
	return out
}
