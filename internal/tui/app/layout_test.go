package app

import "testing"

func TestLayout(t *testing.T) {
	tests := []struct {
		name        string
		w, h        int
		sidebar     bool
		wantSidebar rect
		want        rect // the pane; zero: not shown
	}{
		{"one pane", 100, 30, true, rect{0, 1, 24, 28}, rect{24, 1, 76, 28}},
		{"no sidebar", 100, 30, false, rect{}, rect{0, 1, 100, 28}},
		{"too narrow for the sidebar", 43, 10, true, rect{}, rect{0, 1, 43, 8}},
		{"smallest window", 20, 5, true, rect{}, rect{0, 1, 20, 3}},
		{"window too small", 19, 10, true, rect{}, rect{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := &node{}
			f := layout(&tab{root: n, focus: n}, tt.w, tt.h, tt.sidebar)
			if f.sidebar != tt.wantSidebar {
				t.Errorf("sidebar %v, want %v", f.sidebar, tt.wantSidebar)
			}
			if f.small != (tt.w < minW || tt.h < minH) {
				t.Errorf("small = %v", f.small)
			}
			if got := f.panes[n]; got != tt.want {
				t.Errorf("pane at %v, want %v", got, tt.want)
			}
		})
	}
}
