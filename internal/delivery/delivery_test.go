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

// TestMarkOnlyInDeliver (review of PR #11): only 'poke deliver' records a
// delivery, after its human typed the thread id on their terminal. Mark is
// used nowhere else in the module, tests aside, even as a value, and no
// file dot-imports this package.
func TestMarkOnlyInDeliver(t *testing.T) {
	root := filepath.Join("..", "..")
	var got []string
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
				got = append(got, p+" dot-imports delivery")
			}
		}
		for _, decl := range f.Decls {
			where := filepath.ToSlash(dir) + ".(package level)"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				where = filepath.ToSlash(dir) + "." + fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Mark" {
					got = append(got, where)
				} else if id, ok := n.(*ast.Ident); ok && id.Name == "Mark" && where != "internal/delivery.Mark" && filepath.ToSlash(dir) == "internal/delivery" {
					got = append(got, where)
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"internal/cli.deliverCmd"}; !slices.Equal(got, want) {
		t.Errorf("Mark is used in %v; only %v may record a delivery", got, want)
	}
}
