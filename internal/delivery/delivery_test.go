package delivery

import (
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestMarkOnlyInDeliver (review of PR #11): a delivery is recorded in two
// ways only. 'rapt deliver' and the inbox TUI's deliver screen record one
// after their human typed the thread id on their terminal (Deliver); rapt
// ui's session router records one for an answer it hands to the
// requester's own session waiting for it, which the scanner flags nothing
// in (Arrive). A document is recorded as given to the person's agent only
// by the inbox's give, on their choice of Give to agent (Give); a reply to
// my document by rapt ui's reply router, to the session that drafted in
// the thread, when the scanner flags nothing in it (ArriveDocument). Mark
// is used only in hand, Give and ArriveDocument, hand only in Deliver and
// Arrive, Deliver only in those two, Arrive only in that router, Give only
// in the inbox's give, and ArriveDocument only in sessionReply; a receipt
// (Ack) or a trace (Trace), which deliver nothing, only in rapt_read's
// readDocuments, tests aside, even as a value, and no file dot-imports this package. In internal/tui/inbox, confirm, which delivers the gate's
// bytes, is used only in gateKey, the key handler, which only Update calls,
// and only Update builds a key press, a click on a button as its key, and
// calls Update with it; what lets
// its y count (the confirm line, its fence, the counts of queries and
// answers) is set only in gateMsg, which only Update calls; nothing takes
// their address; and only gateMsg sends the query, DA1 (gateUses, as
// TestOneWayOut checks it).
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
				if sel, ok := n.(*ast.SelectorExpr); ok && inbox && slices.Contains([]string{"confirm", "approveGate", "dialogClick", "gateKey", "gateMsg"}, sel.Sel.Name) {
					got[sel.Sel.Name] = append(got[sel.Sel.Name], where)
				}
				for _, u := range gateUses(n) {
					if (inbox || u == "DA1") && !slices.Contains(got[u], where) {
						got[u] = append(got[u], where)
					}
				}
				for _, name := range []string{"Mark", "hand", "Deliver", "Arrive", "Give", "ArriveDocument", "Ack", "Trace"} {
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
	want := map[string][]string{"Mark": {"internal/delivery.hand", "internal/delivery.Give", "internal/delivery.ArriveDocument"}, "hand": {"internal/delivery.Deliver", "internal/delivery.Arrive"},
		"Give": {"internal/tui/inbox.give"}, "ArriveDocument": {"internal/cli.sessionReply"},
		"Deliver": {"internal/cli.deliverCmd", "internal/tui/inbox.confirm"}, "Arrive": {"internal/cli.sessionAnswer"}, "Ack": {"internal/mcp.readDocuments"}, "Trace": {"internal/mcp.readDocuments"}, ".": nil,
		"confirm": {"internal/tui/inbox.gateKey"}, "approveGate": {"internal/tui/inbox.dialogClick"}, "dialogClick": {"internal/tui/inbox.Update"},
		"gateKey": {"internal/tui/inbox.Update"}, "gateMsg": {"internal/tui/inbox.Update"}}
	for k, v := range gateWant {
		want[k] = v
	}
	for name, w := range want {
		if !slices.Equal(got[name], w) {
			t.Errorf("%s is used in %v; only %v may record a delivery", name, got[name], w)
		}
	}
}

// gateWant is where internal/tui/inbox may do what gateUses names (DA1:
// anywhere in the module).
var gateWant = map[string][]string{
	"mode=confirming": {"internal/tui/inbox.gateMsg"},
	"mode=?":          nil,
	"'c'":             {"internal/tui/inbox.(package level)"},
	"fence=":          {"internal/tui/inbox.gateMsg"},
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
// on: "fence=", "queries=" or "answers=" for any write to them;
// "mode=confirming", or "mode=?" for a mode that is neither confirming nor
// a literal other than 'c'; "'c'" for a literal of that value; "&" for the
// address of one of them; "DA1" for the query by name or as bytes;
// "KeyPressMsg", "Update", "click" and "wheel" by name; and "MouseMsg" for
// any of the mouse message types by name.
func gateUses(n ast.Node) (out []string) {
	set := func(name string, v ast.Expr) {
		switch c := charOf(v); {
		case name == "fence" || name == "queries" || name == "answers":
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
		if n.Op == token.AND && slices.Contains([]string{"mode", "fence", "queries", "answers"}, field(n.X)) {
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
