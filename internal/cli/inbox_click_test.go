package cli

import (
	"os"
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

// selected is the selected row's lines, as shown: those reversed, above
// the last line, whose buttons may be.
func (u *tui) selected() string {
	var out []string
	lines := strings.Split(u.m.View().Content, "\n")
	for _, l := range lines[:len(lines)-1] {
		if strings.HasPrefix(l, "\x1b[7m") {
			out = append(out, ansi.Strip(l))
		}
	}
	return strings.Join(out, "\n")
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

// TestTUIClickApprove: on the approve screen's exact bytes, a click on
// [ Send ] does what a does: before the last line was on screen it goes there, after it
// shows the confirm line and sends nothing. [ y ] shows only once the
// terminal answered the line's query, so a click there before does
// nothing; [ n ] stops the line; a double click on [ y ] sends once.
func TestTUIClickApprove(t *testing.T) {
	r := newReview(t)
	thread := r.ask(strings.Replace(reqBody, "One section per question.\n", "One section per question.\n"+strings.Repeat("More.\n", 60)+"LAST-LINE.\n", 1))
	ask := "Send " + thread + " to core-api? "
	u := newTUI(t, r.tm, "ada")
	u.m.SetSize(120, 40)
	u.pick(thread, "! core-api")
	u.keys("enter")
	u.want("[ Send ] [ Full text ] [ Back ] [ ? keys ]", "context: 65 lines")
	u.not("more below")
	u.click("[ Full text ]", true)
	u.want("[ Send ] [ Short view ] [ Back ] [ ? keys ]", "more below")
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
	u.want("[ Send ] [ Short view ] [ Back ] [ ? keys ]")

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

// TestTUIClickRows: a release or a drag does nothing. A click on a row
// selects it; a click on the selected row opens it as Enter does, here the
// deliver screen. The wheel moves the selection over the rows and scrolls
// the thread beside them.
func TestTUIClickRows(t *testing.T) {
	tm, thread, _, _ := reviewThread(t)
	req := filepath.Join(t.TempDir(), "req.md")
	if err := os.WriteFile(req, []byte(reqBody), 0o600); err != nil {
		t.Fatal(err)
	}
	tm.run("ada", "", exitOK, "Drafted the request", "", "ask", "--file", req, "core-api")
	u := newTUI(t, tm, "ada")
	u.m.SetSize(160, 20) // the rows have room for their status
	u.pick("", "check and send")
	x, y := u.at("  deliver", false)
	u.send(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft}, tea.MouseMotionMsg{X: x, Y: y, Button: tea.MouseLeft})
	if sel := u.selected(); !strings.Contains(sel, "check and send") {
		t.Fatalf("a release or a drag selected %q", sel)
	}
	u.send(click(x, y))
	if sel := u.selected(); !strings.Contains(sel, "  deliver") || u.m.Wide() || u.m.Gated() {
		t.Fatalf("a click on a row selected %q; opened: %v", sel, u.m.Wide() || u.m.Gated())
	}
	u.want("│Answer arrived: deliver it to your Claude · " + thread)
	u.keys("f") // the exact text, longer than the screen
	head := thread + "  partly_answered  ada asked core-api"
	u.want(head)
	u.wheel(80, 5, tea.MouseWheelDown)
	u.not(head)
	u.wheel(80, 5, tea.MouseWheelUp)
	u.want(head)
	u.keys("f")
	u.wheel(x, y, tea.MouseWheelUp)
	if sel := u.selected(); !strings.Contains(sel, "check and send") {
		t.Fatalf("the wheel up selected %q", sel)
	}
	u.wheel(x, y, tea.MouseWheelDown)

	u.send(click(x, y)) // the selected row
	u.want("Deliver Bora's answer", "[ Deliver ] [ Full text ] [ Back ]")
	for !strings.Contains(u.view(), "to your agent? [ y ] [ n ]") {
		u.click("[ Deliver ]", true) // the first goes to the last line
	}
	u.click("[ y ]", true)
	u.want("Delivered seq 2 of " + thread)
	u.not("  deliver")
}

// TestTUIThreadButtons: Enter on a request to answer opens its screen,
// whose last line has [ Draft answer ] and [ Back ]: Tab moves the focus,
// Enter presses the focused one. A typed letter presses none, here or on
// the rows.
func TestTUIThreadButtons(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	thread := ask(reqBody)
	u := newTUI(t, tm, "bora")
	u.pick(thread, "new")
	focused := func(b string) bool {
		lines := strings.Split(u.m.View().Content, "\n")
		return strings.Contains(lines[len(lines)-1], "\x1b[7m"+b)
	}
	letters := strings.Split("g r x i a d", " ")
	u.keys(letters...)
	u.keys("enter")
	u.want("[ Draft answer ] [ Full text ] [ Back ] [ ? keys ]")
	u.keys(letters...)
	if u.m.Running() > 0 || u.m.Gated() || !u.m.Wide() || !focused("[ Draft answer ]") {
		t.Fatalf("a letter acted: %d agents, gated %v, on the screen %v:\n%s", u.m.Running(), u.m.Gated(), u.m.Wide(), u.view())
	}
	u.keys("tab")
	if !focused("[ Full text ]") {
		t.Fatal("tab did not move the focus to [ Full text ]")
	}
	u.keys("tab")
	if !focused("[ Back ]") {
		t.Fatal("tab did not move the focus to [ Back ]")
	}
	u.keys("tab", "tab", "tab", "tab", "enter")
	if u.m.Wide() {
		t.Fatal("enter on the focused [ Back ] left the screen open")
	}
}

// TestTUINewRows: what the first sync lists is not new to me. A draft that
// comes later is bold, selected or not, until it has been opened; no row
// has a mark before its glyph.
func TestTUINewRows(t *testing.T) {
	r := newReview(t)
	first := r.ask(reqBody)
	u := newTUI(t, r.tm, "ada")
	u.want("OUTBOX", " ! core-api · Refund")
	bold := func() int { // bold rows, selected (reversed) or not
		v := u.m.View().Content
		return strings.Count(v, "\x1b[1m core-api · Refund webhook") + strings.Count(v, "\x1b[1;7m core-api · Refund webhook")
	}
	if n := bold(); n != 0 {
		t.Fatalf("%d rows bold after the first sync:\n%q", n, u.m.View().Content)
	}

	second := r.ask(reqBody)
	u.poll()
	if n := strings.Count(u.view(), "· Bora"); n != 2 {
		t.Fatalf("%d rows, want 2:\n%s", n, u.view())
	}
	if n := bold(); n != 1 {
		t.Fatalf("%d rows bold, want 1:\n%q", n, u.m.View().Content)
	}
	u.pick(first, " ! core-api")
	u.pick(second, " ! core-api")
	if n := bold(); n != 1 {
		t.Fatalf("selected, %d rows bold, want 1", n)
	}
	u.keys("enter", "q") // its approve screen, and back
	if n := bold(); n != 0 || strings.Contains(u.view(), "●") {
		t.Fatalf("opened: %d rows bold, want 0:\n%s", n, u.view())
	}
}
