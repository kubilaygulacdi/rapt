package cli

// Regression tests from the independent review of PR #29 (the clickable
// inbox): each states a property the inbox claims.

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// TestReview29OutsideClicks: the shell passes a click on the inbox's border,
// or beyond, with coordinates outside its box (Y=-1 on its top border or on
// the title bar of a thread screen, X=-1 left of the gate's last line). On
// the rows, the thread screen and a gate, such a click does nothing, and
// never panics.
func TestReview29OutsideClicks(t *testing.T) {
	tm, thread, _, _ := reviewThread(t)
	u := newTUI(t, tm, "ada")
	u.m.SetSize(120, 20)
	outside := []tea.Msg{click(3, -1), click(-1, 3), click(120, 3), click(3, 20), click(-1, 19), click(120, 19), click(-5, -5)}
	still := func(where string) {
		t.Helper()
		before, taken, gated := u.view(), u.m.Takeover(), u.m.Gated()
		for _, c := range outside {
			if _, cmd := u.m.Update(c); cmd != nil {
				t.Fatalf("%s: a click at %v did something", where, c)
			}
		}
		if u.view() != before || u.m.Takeover() != taken || u.m.Gated() != gated {
			t.Fatalf("%s: a click outside the box changed it:\n%s", where, u.view())
		}
	}
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("a click outside the box panics: %v", p)
		}
	}()
	still("the rows")
	ada := u
	u = newTUI(t, tm, "bora") // Ada's one row opens a gate: Bora's opens the thread screen
	u.m.SetSize(120, 20)
	u.pick(thread, "answered in part")
	u.keys("enter")
	u.want("[ Back ]")
	still("the thread screen")
	u = ada
	u.pick(thread, "answer ready")
	u.keys("enter", "pgdown", "pgdown", "pgdown")
	u.want("[ Deliver ] [ Full text ] [ Back ]")
	still("the deliver screen")
	ask := fmt.Sprintf("Deliver %s answer 2 from bora to your agent? [ y ] [ n ]", thread)
	for i := 0; i < 3 && !strings.Contains(u.view(), ask); i++ {
		u.keys("d") // the first goes to the last line
	}
	u.want(ask)
	still("the confirm line")
}
