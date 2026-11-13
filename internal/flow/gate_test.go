package flow

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestOneWayOut guards the gate in the source: the one write that takes a
// message to the hub, hub.Git.AddMessage, is used only in (*Flow).Approve,
// and Approve only in the CLI's approve command and the inbox TUI's approve
// screen (inbox.confirm), which show the draft and read the typed thread id
// on the terminal they are the foreground job of. In
// internal/hub, the unexported add, which writes any path, is used only by
// Add (which refuses threads/) and AddMessage, and what add builds on, commit
// and a "push" git call, only by add. No package imports reflect
// (MethodByName("AddMessage")) or uses go:linkname. Any new use fails, even
// a method value.
func TestOneWayOut(t *testing.T) {
	root := filepath.Join("..", "..")
	want := map[string][]string{
		"AddMessage": {"internal/flow.Approve"},
		"Approve":    {"internal/cli.approveCmd", "internal/tui/inbox.confirm"},
		"add":        {"internal/hub.Add", "internal/hub.AddMessage"},
		"commit":     {"internal/hub.add"},
		`"push"`:     {"internal/hub.add"},
	}
	hubOnly := map[string]bool{"add": true, "commit": true, `"push"`: true}
	got := map[string][]string{}
	var banned []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() && (d.Name() == "testdata" || d.Name() == ".git") {
			return cmpSkip(err)
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		dir, _ := filepath.Rel(root, filepath.Dir(p))
		dir = filepath.ToSlash(dir)
		for _, imp := range f.Imports {
			if imp.Path.Value == `"reflect"` {
				banned = append(banned, p+" imports reflect")
			}
		}
		for _, g := range f.Comments {
			for _, c := range g.List {
				if strings.Contains(c.Text, "go:linkname") {
					banned = append(banned, p+" uses go:linkname")
				}
			}
		}
		for _, decl := range f.Decls {
			where := dir + ".(package level)"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				where = dir + "." + fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				name := ""
				if sel, ok := n.(*ast.SelectorExpr); ok {
					name = sel.Sel.Name
				} else if lit, ok := n.(*ast.BasicLit); ok && lit.Value == `"push"` {
					name = lit.Value
				}
				if want[name] != nil && (!hubOnly[name] || dir == "internal/hub") {
					got[name] = append(got[name], where)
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
		if !slices.Equal(got[name], w) {
			t.Errorf("%s is used in %v; the gate allows only %v", name, got[name], w)
		}
	}
	for _, b := range banned {
		t.Errorf("%s; the gate allows neither", b)
	}
}

func cmpSkip(err error) error {
	if err != nil {
		return err
	}
	return filepath.SkipDir
}

// TestOneWayOutCatchesBypasses (review of PR #10): each bypass is added to
// a copy of the module, and TestOneWayOut must fail on it.
func TestOneWayOutCatchesBypasses(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil || testing.Short() {
		t.Skip("needs go on PATH, and not -short")
	}
	bypasses := map[string][2]string{
		"hub.add from a new hub helper": {"internal/hub/zz_publish.go", `package hub

import "context"

// Publish writes any files, messages included.
func (g *Git) Publish(ctx context.Context, files map[string][]byte, msg string) error {
	return g.add(ctx, files, msg)
}
`},
		"AddMessage by reflection": {"internal/cli/zz_send.go", `package cli

import (
	"context"
	"reflect"

	"github.com/kubilaygulacdi/poke/internal/hub"
)

func send(ctx context.Context, g *hub.Git, files map[string][]byte) {
	reflect.ValueOf(g).MethodByName("Add" + "Message").Call([]reflect.Value{reflect.ValueOf(ctx), reflect.ValueOf(files), reflect.ValueOf("m")})
}
`},
		"commit and push from a new hub helper": {"internal/hub/zz_publish.go", `package hub

import "context"

// Publish commits blobs (paths to blob ids), messages included, and pushes.
func (g *Git) Publish(ctx context.Context, blobs map[string]string, msg string) error {
	tip, err := g.tip(ctx)
	if err != nil {
		return err
	}
	c, err := g.commit(ctx, tip, blobs, msg)
	if err == nil {
		_, err = g.git(ctx, "push", g.cfg.URL, c+":refs/heads/"+branch)
	}
	return err
}
`},
		"commit from a new hub helper, push spelled apart": {"internal/hub/zz_publish.go", `package hub

import "context"

func (g *Git) Publish(ctx context.Context, blobs map[string]string, msg string) error {
	tip, err := g.tip(ctx)
	c, cerr := g.commit(ctx, tip, blobs, msg)
	if err = cmpErr(err, cerr); err == nil {
		_, err = g.git(ctx, "pu"+"sh", g.cfg.URL, c+":refs/heads/"+branch)
	}
	return err
}

func cmpErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}
`},
		"push from a new hub helper, commit by hand": {"internal/hub/zz_publish.go", `package hub

import "context"

func (g *Git) Publish(ctx context.Context, tree, tip, msg string) error {
	c, err := g.git(ctx, "commit-tree", tree, "-p", tip, "-m", msg)
	if err == nil {
		_, err = g.git(ctx, "push", g.cfg.URL, c+":refs/heads/"+branch)
	}
	return err
}
`},
		"add by linkname": {"internal/cli/zz_link.go", `package cli

import (
	"context"
	_ "unsafe"

	"github.com/kubilaygulacdi/poke/internal/hub"
)

//go:linkname add github.com/kubilaygulacdi/poke/internal/hub.(*Git).add
func add(g *hub.Git, ctx context.Context, files map[string][]byte, msg string) error
`},
	}
	for name, b := range bypasses {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			src := filepath.Join("..", "..")
			err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				rel, _ := filepath.Rel(src, p)
				if d.IsDir() {
					if d.Name() == ".git" {
						return filepath.SkipDir
					}
					return os.MkdirAll(filepath.Join(root, rel), 0o700)
				}
				if !strings.HasSuffix(p, ".go") && d.Name() != "go.mod" && d.Name() != "go.sum" {
					return nil
				}
				data, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(root, rel), data, 0o600)
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, b[0]), []byte(b[1]), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(gobin, "test", "-count=1", "-run", "^TestOneWayOut$", "./internal/flow/")
			cmd.Dir = root
			if out, err := cmd.CombinedOutput(); err == nil {
				t.Errorf("TestOneWayOut passes with %s added:\n%s", b[0], out)
			} else if !strings.Contains(string(out), "the gate allows") {
				t.Fatalf("the copy did not build or test:\n%s", out)
			}
		})
	}
}
