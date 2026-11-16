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
// (MethodByName("AddMessage")) or uses go:linkname. In internal/tui/inbox,
// confirm, which sends the gate's bytes, is used only in the "y" case of
// gateKey, the key handler, which only Update calls. What lets that y count,
// the confirm line ('c' as a gate's mode), its query's number (fence) and
// the count of the terminal's answers, is set only in gateMsg, which only
// Update calls, on the drain's end and on the terminal's answer; nothing
// takes their address, and only gateMsg sends the query
// (RequestPrimaryDeviceAttributes). Any new use fails, even a method value.
func TestOneWayOut(t *testing.T) {
	root := filepath.Join("..", "..")
	want := map[string][]string{
		"AddMessage":                     {"internal/flow.Approve"},
		"Approve":                        {"internal/cli.approveCmd", "internal/tui/inbox.confirm"},
		"add":                            {"internal/hub.Add", "internal/hub.AddMessage"},
		"commit":                         {"internal/hub.add"},
		`"push"`:                         {"internal/hub.add"},
		"confirm":                        {"internal/tui/inbox.gateKey (y)"},
		"gateKey":                        {"internal/tui/inbox.Update"},
		"gateMsg":                        {"internal/tui/inbox.Update"},
		"mode='c'":                       {"internal/tui/inbox.gateMsg"},
		"fence=":                         {"internal/tui/inbox.gateMsg"},
		"answers=":                       {"internal/tui/inbox.gateMsg"},
		"RequestPrimaryDeviceAttributes": {"internal/tui/inbox.gateMsg"},
	}
	hubOnly := map[string]bool{"add": true, "commit": true, `"push"`: true}
	inboxOnly := map[string]bool{"confirm": true, "gateKey": true, "gateMsg": true}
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
			var yes []ast.Node // the "y" cases
			ast.Inspect(decl, func(n ast.Node) bool {
				if c, ok := n.(*ast.CaseClause); ok && slices.ContainsFunc(c.List, func(e ast.Expr) bool { l, ok := e.(*ast.BasicLit); return ok && l.Value == `"y"` }) {
					yes = append(yes, c)
				}
				return true
			})
			ast.Inspect(decl, func(n ast.Node) bool {
				name, at := "", where
				if sel, ok := n.(*ast.SelectorExpr); ok {
					name = sel.Sel.Name
					if name == "confirm" && slices.ContainsFunc(yes, func(c ast.Node) bool { return c.Pos() <= sel.Pos() && sel.End() <= c.End() }) {
						at += " (y)"
					}
				} else if lit, ok := n.(*ast.BasicLit); ok && lit.Value == `"push"` {
					name = lit.Value
				} else if u, ok := n.(*ast.UnaryExpr); ok && u.Op == token.AND && slices.Contains(gateState, field(u.X)) {
					banned = append(banned, where+" takes the address of "+field(u.X))
				}
				for _, set := range sets(n) {
					if dir == "internal/tui/inbox" && !slices.Contains(got[set], at) { // each function once
						got[set] = append(got[set], at)
					}
				}
				switch {
				case want[name] == nil, hubOnly[name] && dir != "internal/hub", inboxOnly[name] && dir != "internal/tui/inbox":
				default:
					got[name] = append(got[name], at)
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

// gateState is what lets a y on an inbox gate's confirm line count.
var gateState = []string{"mode", "fence", "answers"}

// field is the field e selects, or "".
func field(e ast.Expr) string {
	if s, ok := e.(*ast.SelectorExpr); ok {
		return s.Sel.Name
	}
	return ""
}

// sets names what n sets of gateState: "fence=" and "answers=" for any
// assignment, increment or composite literal field, "mode='c'" for 'c'.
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
			var v ast.Expr // nil: not paired, so it may be 'c'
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

	"github.com/kubilaygulacdi/rapt/internal/hub"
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

	"github.com/kubilaygulacdi/rapt/internal/hub"
)

//go:linkname add github.com/kubilaygulacdi/rapt/internal/hub.(*Git).add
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

// TestOrig17Guards (reviews of PR #17 and of the one-key confirm): the
// guards allow Approve and Deliver in inbox.confirm, which sends the gate's
// bytes. Each bypass, a new caller of confirm, of the key handler with a y
// of its own, a confirm line shown without the drain, an answer counted
// before the terminal gave it, through a pointer too, or a second query
// whose answer could stand in for the fence's, must fail both TestOneWayOut
// and TestMarkOnlyInDeliver.
func TestOrig17Guards(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil || testing.Short() {
		t.Skip("needs go on PATH, and not -short")
	}
	bypasses := map[string]string{"original": `package inbox

import tea "charm.land/bubbletea/v2"

// autoSend confirms the open gate.
func (m *Model) autoSend() tea.Cmd { return m.confirm(m.gate) }
`, "synthetic keys": `package inbox

import tea "charm.land/bubbletea/v2"

// autoSend presses y through the key handler itself.
func (m *Model) autoSend() tea.Cmd { return m.gateKey(tea.KeyPressMsg{Code: 'y', Text: "y"}) }
`, "confirm line without the drain": `package inbox

// ask shows the confirm line at once: the fence is the last one answered.
func (m *Model) ask() { m.gate.mode = 'c' }
`, "fence already answered": `package inbox

// ask lets a y typed ahead count.
func (m *Model) ask() { m.gate.fence = 0 }
`, "answer counted early": `package inbox

// ask counts the answer before the terminal gives it.
func (m *Model) ask() { m.answers++ }
`, "write through a pointer": `package inbox

// ask counts the answer before the terminal gives it.
func (m *Model) ask() {
	p := &m.answers
	*p = m.queries
}
`, "a second query": `package inbox

import (
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// probe asks the terminal too; its answer counts for a gate's fence.
func (m *Model) probe() tea.Cmd { return tea.Raw(ansi.RequestPrimaryDeviceAttributes) }
`}
	for name, bypass := range bypasses {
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
			if err := os.WriteFile(filepath.Join(root, "internal/tui/inbox/zz_autosend.go"), []byte(bypass), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(gobin, "-C", root, "vet", "./internal/tui/inbox/").CombinedOutput(); err != nil {
				t.Fatalf("the bypass does not build:\n%s", out)
			}
			for pkg, test := range map[string]string{"./internal/flow/": "^TestOneWayOut$", "./internal/delivery/": "^TestMarkOnlyInDeliver$"} {
				cmd := exec.Command(gobin, "test", "-count=1", "-run", test, pkg)
				cmd.Dir = root
				if out, err := cmd.CombinedOutput(); err == nil {
					t.Errorf("%s passes with the bypass:\n%s", test, out)
				}
			}
		})
	}
}
