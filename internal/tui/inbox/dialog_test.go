package inbox

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// TestDialogBox: approve's dialog is centered in the box, inside it at
// every size a gate screen works in, names who receives the draft and how
// to send it without a mouse, and has [ Yes ] and [ No ] only once the
// terminal answered its query; a box too small for all of it drops its
// blank lines first and keeps the buttons.
func TestDialogBox(t *testing.T) {
	for _, c := range []struct {
		w, h     int
		answered bool
	}{
		{160, 40, true}, {160, 40, false}, {gateW, gateH, true}, {gateW, gateH + 3, true}, {100, 30, true},
	} {
		g := &gate{mode: confirming, to: "Bora and 2 others (core-api)"}
		g.out.Msg.Thread = "T-7f3k9q"
		lines, x, y, buttons := g.box(c.w, c.h, c.answered)
		bw := ansi.StringWidth(lines[0])
		if x < 0 || y < 0 || x+bw > c.w || y+len(lines) > c.h || abs(c.w-bw-2*x) > 1 || abs(c.h-len(lines)-2*y) > 1 {
			t.Errorf("%dx%d: a %dx%d dialog at %d,%d is not centered inside", c.w, c.h, bw, len(lines), x, y)
		}
		text := strings.Join(lines, "\n")
		for _, w := range []string{"Send this to Bora and 2 others (core-api)?", "Only a click on Yes sends. Esc closes this."} {
			if !strings.Contains(text, w) {
				t.Errorf("%dx%d: the dialog lacks %q:\n%s", c.w, c.h, w, text)
			}
		}
		if c.h > gateH && !strings.Contains(text, "rapt approve T-7f3k9q") {
			t.Errorf("%dx%d: no word on rapt approve:\n%s", c.w, c.h, text)
		}
		row := lines[buttons.y-y]
		if c.answered != strings.Contains(row, "[ Yes ]   [ No ]") || !c.answered && !strings.Contains(row, "…") {
			t.Errorf("%dx%d, answered %v: the buttons' row %q", c.w, c.h, c.answered, row)
		}
		var keys string
		for cx := -1; cx <= c.w; cx++ {
			if k := buttons.at(cx, buttons.y); k != "" {
				keys += k[:1]
			}
			if k := buttons.at(cx, buttons.y+1); k != "" {
				t.Errorf("%dx%d: the row below the buttons has %q", c.w, c.h, k)
			}
		}
		if want := map[bool]string{true: "yyyyyyynnnnnn"}[c.answered]; keys != want {
			t.Errorf("%dx%d, answered %v: buttons %q, want %q", c.w, c.h, c.answered, keys, want)
		}
	}
}

func abs(n int) int { return max(n, -n) }

// confirmed is m asked to approve g, as the menu's Approve does, through
// the drain to the dialog, before the terminal answered its query; answer
// is the terminal's answer to it.
func confirmed(t *testing.T, m *Model, g *gate) (answer func()) {
	t.Helper()
	m.gate = g
	g.mode, g.want = 0, false
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if cmd == nil {
		t.Fatal("a asked nothing")
	}
	_, tick := m.Update(cmd()) // drained: the dialog shows, its query follows
	if !g.dialog() || tick == nil {
		t.Fatalf("no dialog after the drain: mode %q", g.mode)
	}
	return func() {
		m.Update(asked{g, g.gen})
		m.Update(uv.PrimaryDeviceAttributesEvent{62, 22})
	}
}

// TestApproveDialog: after the drain, approve's confirm is the dialog.
// No key sends from it: y, n, Enter, Space and the rest do nothing; Esc
// closes it, as a click on [ No ] does, the draft as it was. A click
// queued before the terminal answered the query sent after the dialog was
// drawn counts for nothing, on [ Yes ]'s place too. A click outside it, or
// a right click on [ Yes ], does nothing. A left click on [ Yes ] sends.
func TestApproveDialog(t *testing.T) {
	id := func(h string) string { return h }
	whole, wholeFile, q := answer(t, "In refunds.Advance.")
	m := New(context.Background(), Deps{Drain: func() error { return nil }})
	m.SetSize(100, 30)
	g := &gate{out: flow.Outgoing{Msg: whole, Bytes: wholeFile}, data: wholeFile, ask: "Answer Ada?", sum: flow.Summary(whole, q, id), to: "Ada (core-api)", unlock: func() {}}
	click := func(x, y int, b tea.MouseButton) tea.Cmd {
		_, cmd := m.Update(tea.MouseClickMsg{X: x, Y: y, Button: b})
		return cmd
	}
	_, _, _, buttons := g.box(m.w, m.h, true)
	yes := buttons.x + strings.Index(buttons.bar.String(), "[ Yes ]") + 2
	no := buttons.x + strings.Index(buttons.bar.String(), "[ No ]") + 2

	answer := confirmed(t, m, g)
	if v := ansi.Strip(m.View().Content); !strings.Contains(v, "Send this to Ada (core-api)?") || strings.Contains(v, "[ Yes ]   [ No ]") {
		t.Fatalf("before the terminal answered, the dialog shows its buttons, or none:\n%s", v)
	}
	if cmd := click(yes, buttons.y, tea.MouseLeft); cmd != nil || !g.dialog() || !strings.Contains(g.note, "that click came before this question showed") {
		t.Fatalf("a click queued before the fence: sent %v, mode %q, note %q", cmd != nil, g.mode, g.note)
	}
	answer()
	if v := ansi.Strip(m.View().Content); !strings.Contains(v, "[ Yes ]   [ No ]") {
		t.Fatalf("after the terminal answered, no buttons:\n%s", v)
	}
	for _, k := range []tea.KeyPressMsg{{Code: 'y', Text: "y"}, {Code: 'n', Text: "n"}, {Code: tea.KeyEnter}, {Code: tea.KeySpace}, {Code: 'a', Text: "a"}, {Code: 'q', Text: "q"}, {Code: tea.KeyTab}, {Code: 'Y', Text: "Y"}} {
		if _, cmd := m.Update(k); cmd != nil || !g.dialog() || m.gate != g {
			t.Fatalf("%s in the dialog: cmd %v, mode %q", k, cmd != nil, g.mode)
		}
	}
	for _, c := range [][3]int{{1, 1, int(tea.MouseLeft)}, {yes, buttons.y - 2, int(tea.MouseLeft)}, {yes, buttons.y, int(tea.MouseRight)}, {yes, buttons.y, int(tea.MouseMiddle)}} {
		if cmd := click(c[0], c[1], tea.MouseButton(c[2])); cmd != nil || !g.dialog() {
			t.Fatalf("a click at %v: cmd %v, mode %q", c, cmd != nil, g.mode)
		}
	}
	m.Update(tea.MouseWheelMsg{X: yes, Y: buttons.y, Button: tea.MouseWheelDown})
	if !g.dialog() {
		t.Fatal("the wheel closed the dialog")
	}

	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape}) // Esc: back to the screen, the draft as it was
	if g.mode != 0 || m.gate != g || g.out.Msg.Body != whole.Body || string(g.data) != string(wholeFile) {
		t.Fatalf("esc: mode %q, gate open %v", g.mode, m.gate == g)
	}
	confirmed(t, m, g)()
	if cmd := click(no, buttons.y, tea.MouseLeft); cmd != nil || g.mode != 0 || m.gate != g {
		t.Fatalf("No: cmd %v, mode %q", cmd != nil, g.mode)
	}
	confirmed(t, m, g)()
	if cmd := click(yes, buttons.y, tea.MouseLeft); cmd == nil || g.mode != 'b' {
		t.Fatalf("Yes: cmd %v, mode %q", cmd != nil, g.mode)
	}
}

// TestDeliverConfirmKeys: deliver's confirm stays the last line: y there
// delivers.
func TestDeliverConfirmKeys(t *testing.T) {
	id := func(h string) string { return h }
	whole, wholeFile, q := answer(t, "In refunds.Advance.")
	m := New(context.Background(), Deps{Drain: func() error { return nil }})
	m.SetSize(100, 30)
	g := &gate{deliver: true, ans: flow.Msg{Msg: whole}, data: wholeFile, sum: flow.Summary(whole, q, id), unlock: func() {}}
	m.gate = g
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	m.Update(cmd())
	m.Update(asked{g, g.gen})
	m.Update(uv.PrimaryDeviceAttributesEvent{62, 22})
	if g.dialog() || g.mode != confirming {
		t.Fatalf("deliver: mode %q, dialog %v", g.mode, g.dialog())
	}
	if _, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"}); cmd == nil || g.mode != 'b' {
		t.Fatalf("y on deliver's confirm line: cmd %v, mode %q", cmd != nil, g.mode)
	}
}

// TestMenuHover: the pointer over the open menu's items selects the one
// under it; off them, the selection stays; the menu asks for every motion
// of the pointer while it is open, and only then. A click chooses the item.
func TestMenuHover(t *testing.T) {
	m := sidebar()
	m.snap.drafts = map[string]message.Message{"T-3": {Thread: "T-3", Seq: 1}}
	m.SetSize(60, 20)
	if m.View().MouseMode == tea.MouseModeAllMotion {
		t.Fatal("every motion asked for with no menu open")
	}
	m.Update(tea.MouseClickMsg{X: 4, Y: 7, Button: tea.MouseRight}) // Payment retries, my draft: Open Approve Edit Delete, from line 8
	if m.menu == nil || m.View().MouseMode != tea.MouseModeAllMotion {
		t.Fatalf("menu %+v, mouse mode %v", m.menu, m.View().MouseMode)
	}
	for _, c := range []struct{ x, y, sel int }{
		{6, 9, 1}, {8, 11, 3}, {6, 7, 3}, {30, 2, 3}, {6, 8, 0}, {6, 10, 2},
	} {
		m.Update(tea.MouseMotionMsg{X: c.x, Y: c.y})
		if m.menu.sel != c.sel {
			t.Errorf("the pointer at %d,%d: item %d selected, want %d", c.x, c.y, m.menu.sel, c.sel)
		}
	}
	if v := m.View().Content; !strings.Contains(v, rev.Styled(" Edit    ")) {
		t.Errorf("the hovered item is not reversed:\n%q", v)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyUp}) // the keys go on from there
	if m.menu.sel != 1 {
		t.Errorf("up after the hover: item %d", m.menu.sel)
	}
	m.Update(tea.MouseClickMsg{X: 6, Y: 8, Button: tea.MouseLeft}) // Open
	if m.menu != nil || !m.thread || m.View().MouseMode == tea.MouseModeAllMotion {
		t.Fatalf("a click on Open: menu %+v, reading screen %v", m.menu, m.thread)
	}
}
