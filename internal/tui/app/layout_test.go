package app

import (
	"fmt"
	"strings"
	"testing"
)

func split(vertical bool, kids ...*node) *node {
	n := &node{vertical: vertical, kids: kids}
	for _, k := range kids {
		k.parent = n
	}
	return n
}

func v(kids ...*node) *node { return split(true, kids...) }
func h(kids ...*node) *node { return split(false, kids...) }
func leaf() *node           { return &node{} }

func TestLayout(t *testing.T) {
	tests := []struct {
		name        string
		root        *node
		focus       int // index into root.leaves()
		zoom        bool
		w, h        int
		sidebar     bool
		wantSidebar rect
		want        []rect // per leaf; zero: not shown
	}{
		{"one pane", leaf(), 0, false, 100, 30, true,
			rect{0, 1, 32, 28}, []rect{{32, 1, 68, 28}}},
		{"side by side", v(leaf(), leaf()), 0, false, 100, 30, true,
			rect{0, 1, 32, 28}, []rect{{32, 1, 34, 28}, {66, 1, 34, 28}}},
		{"nested", v(leaf(), h(leaf(), leaf())), 0, false, 100, 30, true,
			rect{0, 1, 32, 28}, []rect{{32, 1, 34, 28}, {66, 1, 34, 14}, {66, 15, 34, 14}}},
		{"three even, no sidebar", v(leaf(), leaf(), leaf()), 0, false, 100, 30, false,
			rect{}, []rect{{0, 1, 33, 28}, {33, 1, 33, 28}, {66, 1, 34, 28}}},
		{"zoom", v(leaf(), leaf()), 1, true, 100, 30, true,
			rect{0, 1, 32, 28}, []rect{{}, {32, 1, 68, 28}}},
		{"too narrow for the sidebar", v(leaf(), leaf()), 0, false, 43, 10, true,
			rect{}, []rect{{0, 1, 21, 8}, {21, 1, 22, 8}}},
		{"panes too small: the focus fills", h(leaf(), leaf(), leaf(), leaf()), 2, false, 60, 10, false,
			rect{}, []rect{{}, {}, {0, 1, 60, 8}, {}}},
		{"smallest window", leaf(), 0, false, 20, 5, true,
			rect{}, []rect{{0, 1, 20, 3}}},
		{"window too small", leaf(), 0, false, 19, 10, true,
			rect{}, []rect{{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			leaves := tt.root.leaves()
			f := layout(&tab{root: tt.root, focus: leaves[tt.focus], zoom: tt.zoom}, tt.w, tt.h, map[bool]int{true: sidebarW}[tt.sidebar], false)
			if f.sidebar != tt.wantSidebar {
				t.Errorf("sidebar %v, want %v", f.sidebar, tt.wantSidebar)
			}
			if f.small != (tt.w < minW || tt.h < minH) {
				t.Errorf("small = %v", f.small)
			}
			for i, n := range leaves {
				if got := f.panes[n]; got != tt.want[i] {
					t.Errorf("pane %d at %v, want %v", i, got, tt.want[i])
				}
			}
		})
	}
}

// shape writes the tree with leaves named by names.
func shape(n *node, names map[*node]string) string {
	if len(n.kids) == 0 {
		return names[n]
	}
	var kids []string
	for _, k := range n.kids {
		if k.parent != n {
			return "broken parent"
		}
		kids = append(kids, shape(k, names))
	}
	return fmt.Sprintf("%s[%s]", map[bool]string{true: "v", false: "h"}[n.vertical], strings.Join(kids, " "))
}

func TestSplitRemove(t *testing.T) {
	a, b, c, d := leaf(), leaf(), leaf(), leaf()
	names := map[*node]string{a: "a", b: "b", c: "c", d: "d"}
	tb := &tab{root: a, focus: a}
	steps := []struct {
		do        func() bool
		want      string
		wantFocus *node
	}{
		{func() bool { tb.split(b, true); return false }, "v[a b]", b},
		{func() bool { tb.split(c, true); return false }, "v[a b c]", c},
		{func() bool { tb.split(d, false); return false }, "v[a b h[c d]]", d},
		{func() bool { return tb.remove(d) }, "v[a b c]", c},
		{func() bool { return tb.remove(a) }, "v[b c]", b},
		{func() bool { return tb.remove(b) }, "c", c},
		{func() bool { return !tb.remove(c) }, "c", c},
	}
	for i, s := range steps {
		if s.do() {
			t.Fatalf("step %d: wrong emptiness", i)
		}
		if got := shape(tb.root, names); got != s.want || tb.focus != s.wantFocus || tb.root.parent != nil {
			t.Fatalf("step %d: %s focused on %s, want %s focused on %s", i, got, names[tb.focus], s.want, names[s.wantFocus])
		}
	}
}

func TestNeighbour(t *testing.T) {
	a, b, c := leaf(), leaf(), leaf()
	tb := &tab{root: v(a, h(b, c)), focus: a}
	panes := layout(tb, 100, 30, 0, false).panes
	tests := []struct {
		from   *node
		dx, dy int
		want   *node
	}{
		{a, 1, 0, b}, {a, -1, 0, nil}, {a, 0, 1, nil},
		{b, 0, 1, c}, {b, -1, 0, a}, {b, 1, 0, nil},
		{c, 0, -1, b}, {c, -1, 0, a}, {c, 0, 1, nil},
	}
	for i, tt := range tests {
		if got := neighbour(panes, tb.root.leaves(), tt.from, tt.dx, tt.dy); got != tt.want {
			t.Errorf("%d: neighbour %v of %p = %p, want %p", i, [2]int{tt.dx, tt.dy}, tt.from, got, tt.want)
		}
	}
}

// TestLayoutPanel: while the sidebar shows a panel its slot is 3/5 of the
// window, wide enough for a gate screen and never past 152 columns, and
// the panes keep at least 20 columns beside it. A sidebar that takes over
// with no room beside the panes gets the whole area; one that does not
// is hidden.
func TestLayoutPanel(t *testing.T) {
	for _, c := range []struct {
		w, wide int
	}{{52, 32}, {90, 70}, {95, 75}, {100, 75}, {120, 75}, {160, 96}, {200, 120}, {300, 152}} {
		if got := wideW(c.w); got != c.wide {
			t.Errorf("wideW(%d) = %d, want %d", c.w, got, c.wide)
		}
	}
	tb := &tab{root: leaf()}
	tb.focus = tb.root
	for _, c := range []struct {
		name          string
		w, side       int
		taken         bool
		sidebar, pane rect
	}{
		{"a panel beside the pane", 120, wideW(120), false, rect{0, 1, 75, 28}, rect{75, 1, 45, 28}},
		{"a gate beside the pane", 120, wideW(120), true, rect{0, 1, 75, 28}, rect{75, 1, 45, 28}},
		{"no room: a gate gets the area", 40, wideW(40), true, rect{0, 1, 40, 28}, rect{}},
		{"no room: a panel hides", 40, wideW(40), false, rect{}, rect{0, 1, 40, 28}},
		{"a gate in a window too small", 19, wideW(19), true, rect{0, 1, 19, 28}, rect{}},
	} {
		f := layout(tb, c.w, 30, c.side, c.taken)
		if f.sidebar != c.sidebar || f.panes[tb.root] != c.pane {
			t.Errorf("%s: sidebar %v, pane %v; want %v, %v", c.name, f.sidebar, f.panes[tb.root], c.sidebar, c.pane)
		}
	}
}
