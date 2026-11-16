package cli

import (
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
)

// at is the cell in the middle of label on the screen: on the last line
// holding it if last, else on the first.
func (u *tui) at(label string, last bool) (x, y int) {
	u.t.Helper()
	lines := strings.Split(u.view(), "\n")
	for i := range lines {
		if last {
			i = len(lines) - 1 - i
		}
		if j := strings.Index(lines[i], label); j >= 0 {
			return ansi.StringWidth(lines[i][:j]) + ansi.StringWidth(label)/2, i
		}
	}
	u.t.Fatalf("the screen lacks %q:\n%s", label, u.view())
	return 0, 0
}

// selected is the selected row, as shown.
func (u *tui) selected() string {
	for l := range strings.Lines(u.m.View().Content) {
		if strings.HasPrefix(l, "\x1b[7m") {
			return ansi.Strip(l)
		}
	}
	return ""
}

func click(x, y int) tea.Msg { return tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft} }

// click clicks label, as at finds it.
func (u *tui) click(label string, last bool) {
	u.t.Helper()
	u.send(click(u.at(label, last)))
}

func (u *tui) wheel(x, y int, b tea.MouseButton) { u.send(tea.MouseWheelMsg{X: x, Y: y, Button: b}) }

// approvals counts the message.approved entries of Ada's audit for thread.
func approvals(t *testing.T, r *review, thread string) int {
	t.Helper()
	es, err := audit.New(audit.Path(config.Paths{Data: filepath.Join(r.tm.homes["ada"], "data")})).Read()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range es {
		if e.Thread == thread && e.Event == audit.MessageApproved {
			n++
		}
	}
	return n
}

// TestTUIClickApprove: on the approve screen, a click on [ Send ] does
// what a does: before the last line was on screen it goes there, after it
// shows the confirm line and sends nothing. [ y ] shows only once the
// terminal answered the line's query, so a click there before does
// nothing; [ n ] stops the line; a double click on [ y ] sends once.
func TestTUIClickApprove(t *testing.T) {
	r := newReview(t)
	thread := r.ask(strings.Replace(reqBody, "One section per question.\n", "One section per question.\n"+strings.Repeat("\n", 60)+"LAST-LINE.\n", 1))
	ask := "Send " + thread + " to core-api? "
	u := newTUI(t, r.tm, "ada")
	u.m.SetSize(120, 40)
	u.pick("approve " + thread)
	u.keys("enter")
	u.want("[ Send ] [ Back ] a approve", "more below")
	u.not("LAST-LINE")
	u.click("[ Send ]", true)
	u.want("Read to the end first", "LAST-LINE")
	u.not(ask)
	u.wheel(60, 10, tea.MouseWheelUp)
	u.not("LAST-LINE")
	u.wheel(60, 10, tea.MouseWheelDown)
	u.want("LAST-LINE")

	// Send shows the confirm line; nothing is sent.
	u.click("[ Send ]", true)
	u.want(ask + "[ y ] [ n ]")
	if files := hubFiles(t, r.tm); strings.Contains(files, "threads/") || u.drains != 1 {
		t.Fatalf("a click on Send sent (%d drains):\n%s", u.drains, files)
	}
	u.click("[ n ]", true)
	u.not(ask)
	u.want("[ Send ] [ Back ]")

	// A click where [ y ] goes, before the terminal answered, does nothing.
	_, drain := u.m.Update(click(u.at("[ Send ]", true)))
	y := click(ansi.StringWidth(ask)+2, 39)
	if _, cmd := u.m.Update(y); cmd != nil {
		t.Fatal("a click while the drain ran did something")
	}
	_, fence := u.m.Update(drain())
	u.want(ask + "…")
	if _, cmd := u.m.Update(y); cmd != nil {
		t.Fatal("a click before the terminal answered did something")
	}
	u.send(fence())
	u.want(ask + "[ y ] [ n ]")

	// Only the press acts: a release, or a drag (which selects text in the
	// shell), over [ y ] does nothing.
	for _, m := range []tea.Msg{tea.MouseReleaseMsg{X: y.(tea.MouseClickMsg).X, Y: 39, Button: tea.MouseLeft}, tea.MouseMotionMsg{X: y.(tea.MouseClickMsg).X, Y: 39, Button: tea.MouseLeft}} {
		if _, cmd := u.m.Update(m); cmd != nil {
			t.Fatalf("%T over [ y ] did something", m)
		}
	}
	u.want(ask + "[ y ] [ n ]")

	// A double click on [ y ] sends once.
	_, first := u.m.Update(y)
	_, second := u.m.Update(y)
	if first == nil || second != nil {
		t.Fatalf("a double click on [ y ]: first %v, second %v", first != nil, second != nil)
	}
	u.send(first())
	u.want("Sent threads/")
	u.send(y)
	if n := approvals(t, r, thread); n != 1 {
		t.Errorf("%d approvals, want 1", n)
	}
}

// TestTUIClickRows: a click on a row selects it (a release or a drag does
// not), a click on the selected
// row opens it, the wheel moves the selection over the rows and scrolls
// the thread beside them. The thread screen's [ Deliver ] opens the
// answer of its thread waiting under Needs me, and [ Back ] closes it.
func TestTUIClickRows(t *testing.T) {
	tm, thread, _, _ := reviewThread(t)
	u := newTUI(t, tm, "ada")
	u.m.SetSize(120, 20)
	u.pick("deliver " + thread)
	x, y := u.at(thread+" partly_answered", false)
	u.send(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft}, tea.MouseMotionMsg{X: x, Y: y, Button: tea.MouseLeft})
	if sel := u.selected(); !strings.Contains(sel, "deliver "+thread) {
		t.Fatalf("a release or a drag selected %q", sel)
	}
	u.click(thread+" partly_answered", false)
	u.pick(thread + " partly_answered") // selected now, not opened
	if u.m.Takeover() || u.m.Gated() {
		t.Fatal("a click on a row that was not selected opened it")
	}
	head := thread + "  partly_answered  ada asked core-api"
	u.want(head)
	u.wheel(80, 5, tea.MouseWheelDown)
	u.not(head)
	u.wheel(80, 5, tea.MouseWheelUp)
	u.want(head)
	u.wheel(x, y, tea.MouseWheelUp)
	u.pick("deliver " + thread)
	u.wheel(x, y, tea.MouseWheelDown)

	u.click(thread+" partly_answered", false)
	if !u.m.Takeover() || u.m.Gated() {
		t.Fatalf("a click on the selected row did not open the thread:\n%s", u.view())
	}
	u.want("[ Deliver ] [ Back ]")
	u.click("[ Back ]", true)
	if u.m.Takeover() {
		t.Fatal("[ Back ] left the thread open")
	}
	u.keys("enter")
	u.click("[ Deliver ]", true)
	u.want("rapt will deliver exactly these bytes", "[ Deliver ] [ Back ]")
	for !strings.Contains(u.view(), "to your agent? [ y ] [ n ]") {
		u.click("[ Deliver ]", true) // the first goes to the last line
	}
	u.click("[ y ]", true)
	u.want("Delivered seq 2 of "+thread, "NEEDS ME (0)")
}

// TestTUINewRows: what the first sync lists is not new. A draft that comes
// later shows ● and counts in its heading until it has been selected for
// a second while the inbox has the focus, or opened.
func TestTUINewRows(t *testing.T) {
	r := newReview(t)
	first := r.ask(reqBody)
	u := newTUI(t, r.tm, "ada")
	u.want("NEEDS ME (1)")
	u.not("●", " new")

	second := r.ask(reqBody)
	u.keys("g")
	u.want("NEEDS ME (2) · 1 new", "● approve "+second)
	u.not("● approve " + first)
	u.pick("approve " + second)
	stay := u.looks[len(u.looks)-1]
	u.pick("approve " + first)
	u.send(stay(clock)) // it did not stay selected
	u.want("● approve " + second)
	u.pick("approve " + second)
	stay = u.looks[len(u.looks)-1]
	u.m.Focus(false) // still selected, but the selection does not show
	u.send(stay(clock))
	u.m.Focus(true)
	u.want("● approve " + second)
	u.pick("approve " + second)
	u.send(u.looks[len(u.looks)-1](clock))
	u.want("NEEDS ME (2)", "approve "+second)
	u.not("●", " new")

	third := r.ask(reqBody)
	u.keys("g")
	u.want("NEEDS ME (3) · 1 new", "● approve "+third)
	u.pick("approve " + third)
	u.keys("enter", "q")
	u.not("●", " new")
}
