package app

import "slices"

// Sizes, in cells.
const (
	sidebarW = 32 // the sidebar slot, border included
	// While the sidebar shows a panel beside its rows (Sidebar.Wide), its
	// slot is 3/5 of the window, at least panelMin, so a gate screen's 71
	// columns fit inside the border, and at most sidebarW+panelMax.
	panelMin, panelMax = 75, 120
	// A window smaller than minW × minH shows only a message.
	minW, minH = 20, 5
	// When the splits would make a pane smaller than minPaneW × minPaneH
	// (border included), the focused pane fills the area as if zoomed.
	minPaneW, minPaneH = 8, 3
)

type rect struct{ x, y, w, h int }

func (r rect) has(x, y int) bool { return x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h }

// inner is the rect inside the border.
func (r rect) inner() rect { return rect{r.x + 1, r.y + 1, r.w - 2, r.h - 2} }

// node is a pane (a leaf) or a split whose kids share its space evenly:
// side by side if vertical, else stacked.
type node struct {
	p        *tile // a leaf's pane; nil only in tests
	vertical bool
	kids     []*node
	parent   *node
}

func (n *node) leaves() []*node {
	if len(n.kids) == 0 {
		return []*node{n}
	}
	var out []*node
	for _, k := range n.kids {
		out = append(out, k.leaves()...)
	}
	return out
}

func (n *node) place(r rect, out map[*node]rect) {
	k := len(n.kids)
	if k == 0 {
		out[n] = r
		return
	}
	for i, c := range n.kids {
		if n.vertical {
			a, b := i*r.w/k, (i+1)*r.w/k
			c.place(rect{r.x + a, r.y, b - a, r.h}, out)
		} else {
			a, b := i*r.h/k, (i+1)*r.h/k
			c.place(rect{r.x, r.y + a, r.w, b - a}, out)
		}
	}
}

// tab is one project: a tree of panes running in dir.
type tab struct {
	id          int
	dir, name   string
	root, focus *node // focus is a leaf
	zoom        bool
}

// replace puts n where old is in the tree.
func (t *tab) replace(old, n *node) {
	n.parent = old.parent
	if old.parent == nil {
		t.root = n
	} else {
		old.parent.kids[slices.Index(old.parent.kids, old)] = n
	}
}

// split puts leaf after the focused pane and focuses it: into the focus's
// parent if that splits the same way, else into a new split in its place.
func (t *tab) split(leaf *node, vertical bool) {
	f := t.focus
	if par := f.parent; par != nil && par.vertical == vertical {
		par.kids = slices.Insert(par.kids, slices.Index(par.kids, f)+1, leaf)
		leaf.parent = par
	} else {
		s := &node{vertical: vertical}
		t.replace(f, s)
		s.kids, f.parent, leaf.parent = []*node{f, leaf}, s, s
	}
	t.focus, t.zoom = leaf, false
}

// remove takes a leaf out of the tree and focuses its neighbour. It reports
// whether the tab is empty now.
func (t *tab) remove(leaf *node) (empty bool) {
	par := leaf.parent
	if par == nil {
		return true
	}
	i := slices.Index(par.kids, leaf)
	par.kids = slices.Delete(par.kids, i, i+1)
	next := par.kids[min(i, len(par.kids)-1)]
	if len(par.kids) == 1 {
		t.replace(par, next)
	}
	t.focus, t.zoom = next.leaves()[0], false
	return false
}

// frame is where everything goes in a window: the title bar is the top
// row, the status bar the bottom one.
type frame struct {
	small   bool // below minW × minH: only a message
	sidebar rect // w 0: hidden
	main    rect
	panes   map[*node]rect // the visible panes, border included
}

// wideW is the sidebar slot's width in a w-column window while it shows a
// panel: never so wide the panes get fewer than minW columns, nor narrower
// than sidebarW.
func wideW(w int) int { return max(min(max(w*3/5, panelMin), sidebarW+panelMax, w-minW), sidebarW) }

// layout places the sidebar, side columns wide (0: hidden), and t's panes
// in a w×h window. Where the sidebar takes over (a gate screen) and has no
// room beside the panes, it gets the whole area and the panes none.
func layout(t *tab, w, h, side int, taken bool) frame {
	f := frame{small: w < minW || h < minH, panes: map[*node]rect{}}
	all := rect{0, 1, w, h - 2}
	if f.small {
		if taken {
			f.sidebar = all
		}
		return f
	}
	f.main = all
	switch {
	case side > 0 && w-side >= minW:
		f.sidebar, f.main = rect{0, 1, side, h - 2}, rect{side, 1, w - side, h - 2}
	case taken:
		f.sidebar, f.main = all, rect{}
		return f
	}
	if !t.zoom {
		t.root.place(f.main, f.panes)
	}
	for _, r := range f.panes {
		if r.w < minPaneW || r.h < minPaneH {
			clear(f.panes)
		}
	}
	if len(f.panes) == 0 {
		f.panes[t.focus] = f.main
	}
	return f
}

// neighbour is the visible pane in the direction (dx, dy) from from whose
// corner is nearest, or nil. Panes tile, so that one borders from.
func neighbour(panes map[*node]rect, order []*node, from *node, dx, dy int) *node {
	a := panes[from]
	var best *node
	bestD := 0
	for _, n := range order {
		b, ok := panes[n]
		ahead := dx > 0 && b.x >= a.x+a.w || dx < 0 && b.x+b.w <= a.x ||
			dy > 0 && b.y >= a.y+a.h || dy < 0 && b.y+b.h <= a.y
		d := abs(b.x-a.x) + abs(b.y-a.y)
		if ok && ahead && (best == nil || d < bestD) {
			best, bestD = n, d
		}
	}
	return best
}

func abs(n int) int { return max(n, -n) }
