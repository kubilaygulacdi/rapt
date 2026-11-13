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

// TestMarkOnlyInDeliver (review of PR #11): only 'poke deliver' and the
// inbox TUI's deliver screen record a delivery, after their human typed the
// thread id on their terminal: Mark is used only in Deliver, and Deliver
// only in those two, tests aside, even as a value, and no file dot-imports
// this package. In internal/tui/inbox, confirm, which delivers to whatever
// the gate's typed holds, is used only in gateKey; typed is set only in
// gateKey and gateMsg, the key and paste handlers, which only Update calls;
// and nothing anywhere takes the address of a typed.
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
			if imp.Path.Value == `"github.com/kubilaygulacdi/poke/internal/delivery"` && imp.Name != nil && imp.Name.Name == "." {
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
				if sel, ok := n.(*ast.SelectorExpr); ok && inbox && slices.Contains([]string{"confirm", "gateKey", "gateMsg"}, sel.Sel.Name) {
					got[sel.Sel.Name] = append(got[sel.Sel.Name], where)
				} else if u, ok := n.(*ast.UnaryExpr); ok && u.Op == token.AND {
					if s, ok := u.X.(*ast.SelectorExpr); ok && s.Sel.Name == "typed" {
						got["&typed"] = append(got["&typed"], where)
					}
				} else if as, ok := n.(*ast.AssignStmt); ok && inbox && !slices.Contains(got["typed="], where) &&
					slices.ContainsFunc(as.Lhs, func(e ast.Expr) bool { s, ok := e.(*ast.SelectorExpr); return ok && s.Sel.Name == "typed" }) {
					got["typed="] = append(got["typed="], where)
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
		"confirm": {"internal/tui/inbox.gateKey"}, "typed=": {"internal/tui/inbox.gateMsg", "internal/tui/inbox.gateKey"},
		"gateKey": {"internal/tui/inbox.Update"}, "gateMsg": {"internal/tui/inbox.Update"}, "&typed": nil}
	for name, w := range want {
		if !slices.Equal(got[name], w) {
			t.Errorf("%s is used in %v; only %v may record a delivery", name, got[name], w)
		}
	}
}
