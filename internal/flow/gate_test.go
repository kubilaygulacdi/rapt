package flow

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

// TestOneWayOut guards the gate in the source: the one write that takes a
// message to the hub, hub.Git.AddMessage, is used only in (*Flow).Approve,
// and Approve only in the CLI's approve command, which refuses to run but on
// a terminal and asks for the typed thread id. (hub.Git.Add refuses
// threads/, see the hub tests.) Any new use, even a method value, fails.
func TestOneWayOut(t *testing.T) {
	root := filepath.Join("..", "..")
	want := map[string]string{"AddMessage": "internal/flow.Approve", "Approve": "internal/cli.approveCmd"}
	got := map[string][]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() && d.Name() == "testdata" {
			return cmpSkip(err)
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
		if err != nil {
			return err
		}
		dir, _ := filepath.Rel(root, filepath.Dir(p))
		for _, decl := range f.Decls {
			where := filepath.ToSlash(dir) + ".(package level)"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				where = filepath.ToSlash(dir) + "." + fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && want[sel.Sel.Name] != "" {
					got[sel.Sel.Name] = append(got[sel.Sel.Name], where)
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, w := range want {
		if !slices.Equal(got[name], []string{w}) {
			t.Errorf("%s is used in %v; the gate allows only %s", name, got[name], w)
		}
	}
}

func cmpSkip(err error) error {
	if err != nil {
		return err
	}
	return filepath.SkipDir
}
