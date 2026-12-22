package cli

// Regression tests from the independent review of PR #29 (the clickable
// inbox): each states a property the inbox claims.

import (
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
		before, taken, gated := u.view(), u.m.Wide(), u.m.Gated()
		for _, c := range outside {
			if _, cmd := u.m.Update(c); cmd != nil {
				t.Fatalf("%s: a click at %v did something", where, c)
			}
		}
		if u.view() != before || u.m.Wide() != taken || u.m.Gated() != gated {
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
	u.pick(thread, "○ ")
	u.keys("enter")
	u.want("── #1 · Ada · request · ")
	still("the reading screen")
	u = ada
	u.pick(thread, "· deliver answer")
	u.menu(1)
	u.want("[ Short view ] [ Back ]", "Read the full text to its end")
	still("the deliver screen")
	ask := "Deliver this answer from Bora to your Claude? y / n  [ Yes ] [ No ]"
	u.keys("end")
	u.want(ask)
	still("the confirm line")
}
