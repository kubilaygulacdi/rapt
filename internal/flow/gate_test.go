package flow

import (
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestOneWayOut guards the gate in the source: the one write that takes a
// message to the hub, hub.Git.AddMessage, is used only in (*Flow).Approve,
// and Approve only in the CLI's approve command and the inbox TUI's approve
// screen (inbox.approveGate), which show the draft and read the typed
// thread id, or a click on the dialog's [ Yes ], on the terminal they are
// the foreground job of. In
// internal/hub, the unexported add, which writes any path, is used only by
// Add (which refuses threads/) and AddMessage, and what add builds on, commit
// and a "push" git call, only by add. No package imports reflect
// (MethodByName("AddMessage")) or uses go:linkname. In internal/tui/inbox,
// approveGate, which sends the approve screen's bytes, is used only in the
// "yes" case of dialogClick, the approve dialog's click handler, which only
// Update calls; confirm, which delivers, only in the "y" case of
// gateKey, the key handler, which only Update calls, and only Update builds
// a key press and calls Update with it, a click on a button as its key
// (KeyPressMsg is named only by Update and gateKey, the mouse message types
// and click and wheel only by Update). What lets that y or click count is set only in gateMsg,
// which only Update calls: the confirm line (a gate's mode set to
// confirming; any other mode is set only to a literal, and the literal 'c'
// appears only where confirming is declared), its query's number (fence),
// the number of the query sent after the approve popup's Yes was drawn (armed),
// and the counts of queries sent and answers. Nothing takes their address,
// and across the module only gateMsg sends the query, DA1, by any of its
// names or as bytes. Any new use fails, even a method value.
func TestOneWayOut(t *testing.T) {
	root := filepath.Join("..", "..")
	want := map[string][]string{
		"AddMessage":  {"internal/flow.Approve"},
		"Approve":     {"internal/cli.approveCmd", "internal/tui/inbox.approveGate"},
		"add":         {"internal/hub.Add", "internal/hub.AddMessage"},
		"commit":      {"internal/hub.add"},
		`"push"`:      {"internal/hub.add"},
		"confirm":     {"internal/tui/inbox.gateKey (y)"},
		"approveGate": {"internal/tui/inbox.dialogClick (yes)"},
		"dialogClick": {"internal/tui/inbox.Update"},
		"gateKey":     {"internal/tui/inbox.Update"},
		"gateMsg":     {"internal/tui/inbox.Update"},
	}
	for k, v := range gateWant {
		want[k] = v
	}
	hubOnly := map[string]bool{"add": true, "commit": true, `"push"`: true}
	inboxOnly := map[string]bool{"confirm": true, "approveGate": true, "dialogClick": true, "gateKey": true, "gateMsg": true}
	gotGate := map[string][]string{}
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
			var yes, yesClick []ast.Node // the "y" cases, the "yes" cases
			ast.Inspect(decl, func(n ast.Node) bool {
				if c, ok := n.(*ast.CaseClause); ok && slices.ContainsFunc(c.List, func(e ast.Expr) bool { l, ok := e.(*ast.BasicLit); return ok && l.Value == `"y"` }) {
					yes = append(yes, c)
				}
				if c, ok := n.(*ast.CaseClause); ok && slices.ContainsFunc(c.List, func(e ast.Expr) bool { l, ok := e.(*ast.BasicLit); return ok && l.Value == `"yes"` }) {
					yesClick = append(yesClick, c)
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
					if name == "approveGate" && slices.ContainsFunc(yesClick, func(c ast.Node) bool { return c.Pos() <= sel.Pos() && sel.End() <= c.End() }) {
						at += " (yes)"
					}
				} else if lit, ok := n.(*ast.BasicLit); ok && lit.Value == `"push"` {
					name = lit.Value
				}
				for _, u := range gateUses(n) {
					if (dir == "internal/tui/inbox" || u == "DA1") && !slices.Contains(gotGate[u], where) { // each function once
						gotGate[u] = append(gotGate[u], where)
					}
				}
				switch {
				case want[name] == nil, hubOnly[name] && dir != "internal/hub", inboxOnly[name] && dir != "internal/tui/inbox":
				case gateWant[name] != nil: // gateUses counts these, in the inbox only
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
	for name, w := range gotGate {
		got[name] = w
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

// gateWant is where internal/tui/inbox may do what gateUses names (DA1:
// anywhere in the module).
var gateWant = map[string][]string{
	"mode=confirming": {"internal/tui/inbox.gateMsg"},
	"mode=?":          nil,
	"'c'":             {"internal/tui/inbox.(package level)"},
	"fence=":          {"internal/tui/inbox.gateMsg"},
	"armed=":          {"internal/tui/inbox.gateMsg"},
	"queries=":        {"internal/tui/inbox.gateMsg"},
	"answers=":        {"internal/tui/inbox.gateMsg"},
	"&":               nil,
	"DA1":             {"internal/tui/inbox.gateMsg"},
	"KeyPressMsg":     {"internal/tui/inbox.gateKey", "internal/tui/inbox.Update"},
	"MouseMsg":        {"internal/tui/inbox.Update"}, // the mouse types, named only where Update takes them
	"click":           {"internal/tui/inbox.Update"},
	"wheel":           {"internal/tui/inbox.Update"},
	"Update":          {"internal/tui/inbox.Update"}, // a click on a button is its key press
}

// gateUses names what n does that a y on an inbox gate's confirm line rests
// on: "fence=", "armed=", "queries=" or "answers=" for any write to them;
// "mode=confirming", or "mode=?" for a mode that is neither confirming nor
// a literal other than 'c'; "'c'" for a literal of that value; "&" for the
// address of one of them; "DA1" for the query by name or as bytes;
// "KeyPressMsg", "Update", "click" and "wheel" by name; and "MouseMsg" for
// any of the mouse message types by name.
func gateUses(n ast.Node) (out []string) {
	set := func(name string, v ast.Expr) {
		switch c := charOf(v); {
		case name == "fence" || name == "armed" || name == "queries" || name == "answers":
			out = append(out, name+"=")
		case name != "mode":
		case isIdent(v, "confirming"):
			out = append(out, "mode=confirming")
		case c < 0 || c == 'c':
			out = append(out, "mode=?")
		}
	}
	switch n := n.(type) {
	case *ast.AssignStmt:
		for i, l := range n.Lhs {
			var v ast.Expr // nil: not paired, so it may be anything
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
	case *ast.UnaryExpr:
		if n.Op == token.AND && slices.Contains([]string{"mode", "fence", "armed", "queries", "answers"}, field(n.X)) {
			out = append(out, "&")
		}
	case *ast.BasicLit, *ast.BinaryExpr:
		if charOf(n.(ast.Expr)) == 'c' {
			out = append(out, "'c'")
		}
		if s, ok := stringOf(n.(ast.Expr)); ok && slices.ContainsFunc([]string{"\x1b[c", "\x1b[0c", "\u009bc", "\u009b0c", "\x9bc", "\x9b0c"}, func(q string) bool { return strings.Contains(s, q) }) {
			out = append(out, "DA1")
		}
	case *ast.SelectorExpr:
		switch n.Sel.Name {
		case "RequestPrimaryDeviceAttributes", "PrimaryDeviceAttributes", "DA1":
			out = append(out, "DA1")
		case "KeyPressMsg", "Update", "click", "wheel":
			out = append(out, n.Sel.Name)
		case "MouseClickMsg", "MouseReleaseMsg", "MouseMotionMsg", "MouseWheelMsg", "MouseMsg":
			out = append(out, "MouseMsg")
		}
	}
	return out
}

// field is the field e selects, or "".
func field(e ast.Expr) string {
	if s, ok := e.(*ast.SelectorExpr); ok {
		return s.Sel.Name
	}
	return ""
}

func isIdent(e ast.Expr, name string) bool { id, ok := e.(*ast.Ident); return ok && id.Name == name }

// charOf is the value of e, a char or int literal, or -1.
func charOf(e ast.Expr) int64 {
	if l, ok := e.(*ast.BasicLit); ok && (l.Kind == token.CHAR || l.Kind == token.INT) {
		if v, ok := constant.Int64Val(constant.MakeFromLiteral(l.Value, l.Kind, 0)); ok {
			return v
		}
	}
	return -1
}

// stringOf is the value of e, a string literal or a sum of them.
func stringOf(e ast.Expr) (string, bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, err := strconv.Unquote(e.Value)
			return s, err == nil
		}
	case *ast.BinaryExpr:
		a, ok1 := stringOf(e.X)
		b, ok2 := stringOf(e.Y)
		return a + b, ok1 && ok2 && e.Op == token.ADD
	case *ast.ParenExpr:
		return stringOf(e.X)
	}
	return "", false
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

// TestOrig17Guards (reviews of PRs #17 and #28): the guards allow Approve
// in inbox.approveGate and Deliver in inbox.confirm, which send the gate's
// bytes. Each bypass, a new caller of either, of the approve dialog's click
// handler, of the key handler or of Update with a y of its
// own, a mouse event of its own (a click on [ y ], a wheel to the last
// line), a confirm line shown without the drain (by a literal, an
// expression or the constant), a count of queries or answers changed, through a
// pointer too, or a second query (by any name, as bytes, in pieces) whose
// answer could stand in for the fence's, must fail both TestOneWayOut and
// TestMarkOnlyInDeliver.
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
`, "y through Update (review of #28)": `package inbox

import tea "charm.land/bubbletea/v2"

// autoSend presses y through Update, as the click path does.
func (m *Model) autoSend() tea.Cmd { _, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"}); return cmd }
`, "mode from an expression (review of #28)": `package inbox

// ask shows the confirm line at once, with a value that is not a literal.
func (m *Model) ask() { m.gate.mode = byte('c') }
`, "mode set to confirming elsewhere": `package inbox

// ask shows the confirm line at once.
func (m *Model) ask() { m.gate.mode = confirming }
`, "queries reset (review of #28)": `package inbox

// reset makes the next fence one the terminal has answered already.
func (m *Model) reset() { m.queries = 0 }
`, "DA1 by its alias (review of #28)": `package inbox

import (
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// probe asks the terminal too, through the alias.
func (m *Model) probe() tea.Cmd { return tea.Raw(ansi.DA1()) }
`, "DA1 as bytes (review of #28)": `package inbox

import tea "charm.land/bubbletea/v2"

// probe asks the terminal too, as a literal.
func (m *Model) probe() tea.Cmd { return tea.Raw("\x1b[c") }
`, "DA1 spelled apart": `package inbox

import tea "charm.land/bubbletea/v2"

// probe asks the terminal too, in two pieces.
func (m *Model) probe() tea.Cmd { return tea.Raw("\x1b[" + "c") }
`, "a synthetic click (re-check of #29)": `package inbox

import tea "charm.land/bubbletea/v2"

// autoClick clicks [ y ] once the confirm line is answered: a Cmd whose
// message Update turns into the y key.
func (m *Model) autoClick() tea.Cmd {
	x := len(m.gate.bar(true, m.w).String()) - 8
	return func() tea.Msg { return tea.MouseClickMsg{X: x, Y: m.h - 1, Button: tea.MouseLeft} }
}
`, "approve without the dialog": `package inbox

import tea "charm.land/bubbletea/v2"

// autoSend sends the open approve screen's bytes.
func (m *Model) autoSend() tea.Cmd { return m.approveGate(m.gate) }
`, "a synthetic click on the dialog": `package inbox

import tea "charm.land/bubbletea/v2"

// autoClick clicks the dialog's [ Yes ] once the terminal answered.
func (m *Model) autoClick() tea.Cmd {
	_, _, _, b := m.gate.box(m.w, m.h, true)
	return m.dialogClick(tea.Mouse{X: b.x + 10, Y: b.y, Button: tea.MouseLeft})
}
`, "a synthetic wheel": `package inbox

import tea "charm.land/bubbletea/v2"

// skim scrolls a gate to its last line, which then counts as read.
func (m *Model) skim() {
	for range 1000 {
		m.wheel(tea.Mouse{Button: tea.MouseWheelDown})
	}
}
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
