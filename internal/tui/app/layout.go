package app

// Sizes, in cells.
const (
	sidebarW = 24 // the sidebar slot, border included
	// A window smaller than minW × minH shows only a message.
	minW, minH = 20, 5
)

type rect struct{ x, y, w, h int }

func (r rect) has(x, y int) bool { return x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h }

// inner is the rect inside the border.
func (r rect) inner() rect { return rect{r.x + 1, r.y + 1, r.w - 2, r.h - 2} }

// node is a pane. Splits make it a tree.
type node struct {
	p *tile // nil only in tests
}

func (n *node) leaves() []*node { return []*node{n} }

// tab is one project: its panes run in dir.
type tab struct {
	dir, name   string
	root, focus *node // focus is a leaf
}

// frame is where everything goes in a window: the title bar is the top
// row, the status bar the bottom one.
type frame struct {
	small   bool // below minW × minH: only a message
	sidebar rect // w 0: hidden
	main    rect
	panes   map[*node]rect // the visible panes, border included
}

func layout(t *tab, w, h int, sidebar bool) frame {
	f := frame{small: w < minW || h < minH, panes: map[*node]rect{}}
	if f.small {
		return f
	}
	f.main = rect{0, 1, w, h - 2}
	if sidebar && w >= sidebarW+minW {
		f.sidebar = rect{0, 1, sidebarW, h - 2}
		f.main = rect{sidebarW, 1, w - sidebarW, h - 2}
	}
	f.panes[t.focus] = f.main
	return f
}
