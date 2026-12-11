package inbox

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

func abs(n int) int { return max(n, -n) }

// approving is a model 100 wide and h high on an approve screen of a short
// answer, its short view showing every line, sent to Ada.
func approving(t *testing.T, h int) (*Model, *gate) {
	t.Helper()
	id := func(h string) string { return h }
	whole, wholeFile, q := answer(t, "In refunds.Advance.")
	m := New(context.Background(), Deps{Drain: func() error { return nil }})
	m.SetSize(100, h)
	g := &gate{out: flow.Outgoing{Msg: whole, Bytes: wholeFile}, data: wholeFile, ask: "Answer Ada?", sum: flow.Summary(whole, q, id), to: "Ada (core-api)", unlock: func() {}}
	m.gate = g
	return m, g
}

// TestDialogBand: approve's dialog sits in its own band below the text,
// above the footer, centered across the box, at every size a gate
// approves in, in every state: it covers no line of the text, which shows
// in the rows above it as the window has it. Its buttons' row says what
// to do first while the text is still to be read, "…" while it drains or
// before the terminal answered, and has [ Yes ] and [ No ] only once it
// has. In a box too short for the band, Approve shows no band and asks for
// none: it says to make the window taller or run rapt approve.
func TestDialogBand(t *testing.T) {
	long := message.Message{Thread: "T-7f3k9q", To: message.To{Project: "core-api"}}
	var text strings.Builder
	for i := range 60 {
		fmt.Fprintf(&text, "line %d of the draft\n", i+1)
	}
	for _, w := range []int{gateW, 100, 160} {
		for h := approveH; h <= 40; h++ {
			for _, st := range []struct {
				mode     byte
				want     bool
				answered bool
				row      string
			}{
				{0, true, false, "Read the text above to its end: Yes shows then."},
				{'w', false, false, "…"},
				{confirming, false, false, "…"},
				{confirming, false, true, "[ Yes ]   [ No ]"},
				{'b', false, true, "Sending…"},
			} {
				g := &gate{out: flow.Outgoing{Msg: long}, data: []byte(text.String()), header: "rapt will sign and push exactly these bytes as threads/x", full: true, mode: st.mode, want: st.want, to: "Bora and 2 others (core-api)", top: 7}
				lines, _ := g.lines(w)
				v := strings.Split(ansi.Strip(g.view(w, h, st.answered)), "\n")
				body := h - footer - bandH
				name := fmt.Sprintf("%dx%d, mode %q", w, h, st.mode)
				if len(v) != h || g.body(h) != body {
					t.Fatalf("%s: %d rows, body %d", name, len(v), g.body(h))
				}
				for i := range body { // the text, uncovered
					if want := ansi.Strip(fit(lines[g.top+i], w)); v[i] != want {
						t.Fatalf("%s: row %d is %q, want the text's %q", name, i, v[i], want)
					}
				}
				band := v[body : body+bandH]
				x := strings.Index(band[0], "┌")
				bw := ansi.StringWidth(strings.TrimRight(band[0], " ")) - ansi.StringWidth(band[0][:x])
				if x < 0 || abs(w-bw-2*ansi.StringWidth(band[0][:x])) > 1 || !strings.HasPrefix(strings.TrimLeft(band[bandH-1], " "), "└") {
					t.Errorf("%s: the dialog is not centered in its band:\n%s", name, strings.Join(band, "\n"))
				}
				all := strings.Join(band, "\n")
				for _, s := range []string{"Send this to Bora and 2 others (core-api)?", "Only a click on Yes sends. Esc closes this.", "rapt approve T-7f3k9q", st.row} {
					if !strings.Contains(all, s) {
						t.Errorf("%s: the band lacks %q:\n%s", name, s, all)
					}
				}
				if strings.Contains(all, "[ Yes ]") != (st.row == "[ Yes ]   [ No ]") {
					t.Errorf("%s: [ Yes ] shows wrongly:\n%s", name, all)
				}
				if !strings.HasPrefix(v[body+bandH], fmt.Sprintf("%d bytes · lines 8-%d of %d", len(g.data), min(7+body, len(lines)), len(lines))) {
					t.Errorf("%s: the footer does not follow the band: %q", name, v[body+bandH])
				}
				_, _, by, buttons := g.box(w, h, st.answered)
				var keys string
				for cx := -1; cx <= w; cx++ {
					if k := buttons.at(cx, buttons.y); k != "" {
						keys += k[:1]
					}
				}
				if want := map[bool]string{true: "yyyyyyynnnnnn"}[st.mode == confirming && st.answered]; keys != want || by != body {
					t.Errorf("%s: buttons %q at row %d, want %q at %d", name, keys, by, want, body)
				}
			}
		}
	}
	for h := gateH; h < approveH; h++ { // too short for the band
		m, g := approving(t, h)
		if cmd := m.send(g); cmd != nil || g.want || g.bandOn(m.h) || !strings.Contains(g.note, "too short to approve in") || strings.Contains(ansi.Strip(m.View().Content), "Send this to") {
			t.Errorf("%d rows: approve asked (cmd %v, want %v, note %q)", h, cmd != nil, g.want, g.note)
		}
	}
}

// confirmed is m asked to approve g by a, through the drain to the dialog,
// before the terminal answered its query; answer is the terminal's answer
// to it.
func confirmed(t *testing.T, m *Model, g *gate) (answer func()) {
	t.Helper()
	g.mode, g.want = 0, false
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if cmd == nil {
		t.Fatalf("a asked nothing: note %q", g.note)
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

// buttonsAt is where approve's dialog has [ Yes ] and [ No ] in m once
// they show, whatever it shows now.
func buttonsAt(m *Model) (yes, no, y int) {
	c := *m.gate
	c.mode = confirming
	_, _, _, b := c.box(m.w, m.h, true)
	return b.x + strings.Index(b.bar.String(), "[ Yes ]") + 2, b.x + strings.Index(b.bar.String(), "[ No ]") + 2, b.y
}

// TestApproveDialog: after the drain, approve's confirm is the dialog.
// No key sends from it: y, n, Enter, Space and the rest do nothing, and
// the arrows scroll the text above it; Esc closes it, as a click on [ No ]
// does, the draft as it was. A click queued before the terminal answered
// the query sent after the dialog was drawn counts for nothing, on
// [ Yes ]'s place too. A click outside it, or a right click on [ Yes ],
// does nothing. A left click on [ Yes ] sends.
func TestApproveDialog(t *testing.T) {
	m, g := approving(t, 30)
	whole, wholeFile := g.out.Msg, g.data
	click := func(x, y int, b tea.MouseButton) tea.Cmd {
		_, cmd := m.Update(tea.MouseClickMsg{X: x, Y: y, Button: b})
		return cmd
	}
	answer := confirmed(t, m, g)
	yes, no, y := buttonsAt(m)
	if v := ansi.Strip(m.View().Content); !strings.Contains(v, "Send this to Ada (core-api)?") || strings.Contains(v, "[ Yes ]") {
		t.Fatalf("before the terminal answered, the dialog shows its buttons, or none:\n%s", v)
	}
	if cmd := click(yes, y, tea.MouseLeft); cmd != nil || !g.dialog() || !strings.Contains(g.note, "that click came before this question showed") {
		t.Fatalf("a click queued before the fence: sent %v, mode %q, note %q", cmd != nil, g.mode, g.note)
	}
	answer()
	if v := ansi.Strip(m.View().Content); !strings.Contains(v, "[ Yes ]   [ No ]") {
		t.Fatalf("after the terminal answered, no buttons:\n%s", v)
	}
	for _, k := range []tea.KeyPressMsg{{Code: 'y', Text: "y"}, {Code: 'n', Text: "n"}, {Code: tea.KeyEnter}, {Code: tea.KeySpace}, {Code: 'a', Text: "a"}, {Code: 'q', Text: "q"}, {Code: tea.KeyTab}, {Code: 'Y', Text: "Y"}, {Code: 'm', Text: "m"}, {Code: tea.KeyDown}, {Code: tea.KeyEnd}} {
		if _, cmd := m.Update(k); cmd != nil || !g.dialog() || m.gate != g || m.menu != nil {
			t.Fatalf("%s in the dialog: cmd %v, mode %q, menu %v", k, cmd != nil, g.mode, m.menu != nil)
		}
	}
	for _, c := range [][3]int{{1, 1, int(tea.MouseLeft)}, {yes, y - 1, int(tea.MouseLeft)}, {yes, y, int(tea.MouseRight)}, {yes, y, int(tea.MouseMiddle)}} {
		if cmd := click(c[0], c[1], tea.MouseButton(c[2])); cmd != nil || !g.dialog() || m.menu != nil {
			t.Fatalf("a click at %v: cmd %v, mode %q, menu %v", c, cmd != nil, g.mode, m.menu != nil)
		}
	}
	m.Update(tea.MouseWheelMsg{X: yes, Y: y, Button: tea.MouseWheelDown})
	if !g.dialog() {
		t.Fatal("the wheel closed the dialog")
	}

	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape}) // Esc: back to the screen, the draft as it was
	if g.mode != 0 || m.gate != g || g.out.Msg.Body != whole.Body || string(g.data) != string(wholeFile) {
		t.Fatalf("esc: mode %q, gate open %v", g.mode, m.gate == g)
	}
	confirmed(t, m, g)()
	if cmd := click(no, y, tea.MouseLeft); cmd != nil || g.mode != 0 || m.gate != g {
		t.Fatalf("No: cmd %v, mode %q", cmd != nil, g.mode)
	}
	confirmed(t, m, g)()
	if cmd := click(yes, y, tea.MouseLeft); cmd == nil || g.mode != 'b' {
		t.Fatalf("Yes: cmd %v, mode %q", cmd != nil, g.mode)
	}
}

// TestApproveFastPath: the menu's Approve on a draft that fits the screen
// only without the dialog's band shows the band and no [ Yes ]: the text
// window above it doesn't reach the end, so nothing drains and a click
// where Yes goes does nothing. The arrows scroll the text above the band;
// at its end the drain runs, then the dialog, then, once the terminal
// answered, [ Yes ], which sends.
func TestApproveFastPath(t *testing.T) {
	m, g := approving(t, 30)
	g.full = true // the exact bytes: every line of them
	lines, _ := g.lines(100)
	m.SetSize(100, len(lines)+footer) // the text fits, without the band
	if len(lines)+footer < approveH {
		t.Fatalf("a draft of %d lines is too short for this test", len(lines))
	}
	m.gate, m.opening, g.want = nil, true, true // Approve chose it: open(…, 'a')
	_, cmd := m.Update(opened{g: g})
	if cmd == nil {
		t.Fatal("Approve asked nothing")
	}
	if _, cmd = m.Update(cmd()); cmd != nil || g.mode != 0 || !g.want || g.ended[1] {
		t.Fatalf("the end not shown above the band, it drains: mode %q, want %v", g.mode, g.want)
	}
	v := ansi.Strip(m.View().Content)
	rows := strings.Split(v, "\n")
	if strings.Contains(v, "[ Yes ]") || !strings.Contains(v, "Read the text above to its end: Yes shows then.") || strings.Contains(strings.Join(rows[:len(lines)+footer-footer-bandH], "\n"), "┌") {
		t.Fatalf("before the end was shown above the band:\n%s", v)
	}
	yes, _, y := buttonsAt(m)
	if _, cmd := m.Update(tea.MouseClickMsg{X: yes, Y: y, Button: tea.MouseLeft}); cmd != nil || g.mode != 0 {
		t.Fatal("a click where Yes goes, before the end was read, did something")
	}
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	if cmd == nil || g.mode != 'w' || !g.ended[1] {
		t.Fatalf("End above the band: no drain (mode %q)", g.mode)
	}
	if v := strings.Split(ansi.Strip(g.view(m.w, m.h, false)), "\n"); v[m.h-footer-bandH-1] != ansi.Strip(fit(lines[len(lines)-1], m.w)) {
		t.Errorf("the last line is not just above the band:\n%s", strings.Join(v, "\n"))
	}
	m.Update(cmd())
	m.Update(asked{g, g.gen})
	m.Update(uv.PrimaryDeviceAttributesEvent{62, 22})
	if _, cmd := m.Update(tea.MouseClickMsg{X: yes, Y: y, Button: tea.MouseLeft}); cmd == nil || g.mode != 'b' {
		t.Fatalf("Yes after the end was read: cmd %v, mode %q", cmd != nil, g.mode)
	}

	// Read to its end on the screen without the band, then a: the band
	// shows, and the end is above it no more: read it again there.
	m2, g2 := approving(t, len(lines)+footer)
	g2.full = true
	if v := ansi.Strip(m2.View().Content); !strings.Contains(v, ansi.Strip(fit(lines[len(lines)-1], m2.w))) || !g2.seen[1] || g2.ended[1] {
		t.Fatalf("the whole text on screen without the band: seen %v, ended %v", g2.seen, g2.ended)
	}
	if _, cmd := m2.Update(tea.KeyPressMsg{Code: 'a', Text: "a"}); cmd != nil || g2.mode != 0 || !g2.want {
		t.Fatalf("a with the end read only without the band drained: mode %q", g2.mode)
	}
}

// TestDialogResize: a change of the box's size closes the dialog, back to
// the approve screen still asking, so a click aimed at [ No ] before it
// can't land on [ Yes ] after; what was read above the band counts no
// more. The same size again changes nothing.
func TestDialogResize(t *testing.T) {
	m, g := approving(t, 30)
	confirmed(t, m, g)()
	yes, no, y := buttonsAt(m)
	m.SetSize(100, 30)
	if !g.dialog() {
		t.Fatal("the same size closed the dialog")
	}
	for _, resize := range []func(){func() { m.Update(tea.WindowSizeMsg{Width: 120, Height: 30}) }, func() { m.SetSize(100, 31) }} {
		if !g.dialog() {
			confirmed(t, m, g)()
		}
		resize()
		if g.dialog() || !g.want || g.mode != 0 || g.ended != [2]bool{} || !strings.Contains(g.note, "The window changed size") {
			t.Fatalf("a resize left the dialog: mode %q, want %v, note %q", g.mode, g.want, g.note)
		}
		for _, x := range []int{yes, no, yes + 10, no + 10} {
			if _, cmd := m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft}); cmd != nil || g.mode == 'b' {
				t.Fatalf("a click at the old buttons' row, column %d, sent", x)
			}
		}
	}
	g.mode, g.gen = 'w', g.gen+1 // a resize while it drains: the drain's end shows no dialog
	m.SetSize(100, 30)
	if m.Update(drained{g, g.gen, nil}); g.mode != 0 || g.dialog() {
		t.Fatalf("a drain ended after a resize showed the dialog: mode %q", g.mode)
	}
}

// TestDialogNoMenu: no actions menu opens on the approve screen while
// Approve waits (between the menu's Approve and the dialog, or while the
// text is still to be read), by a right click or m, and a menu open when
// the drain ends closes: none stays over the dialog.
func TestDialogNoMenu(t *testing.T) {
	m, g := approving(t, 30)
	g.want = true // opened by Approve, not asked yet
	m.Update(tea.MouseClickMsg{X: 10, Y: 3, Button: tea.MouseRight})
	m.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	if m.menu != nil {
		t.Fatal("a menu opened while Approve waits")
	}
	g.want = false
	m.Update(tea.MouseClickMsg{X: 10, Y: 3, Button: tea.MouseRight})
	if m.menu == nil {
		t.Fatal("no menu on the approve screen while it reads")
	}
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"}) // under the menu: as the menu's Approve
	if cmd == nil {
		cmd = m.send(g)
	}
	m.menu = &menu{gate: true, items: gateItems(g), x: 40, y: 20} // a menu open still, over where the dialog goes
	m.Update(cmd())
	if !g.dialog() || m.menu != nil {
		t.Fatalf("the drain's end left a menu over the dialog: mode %q, menu %v", g.mode, m.menu != nil)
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
	if g.dialog() || g.mode != confirming || g.bandOn(m.h) {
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
	if m.menu.hover(tea.Mouse{X: 6, Y: 10}, m.w, m.h) {
		t.Error("a motion over the item selected already reported a change")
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
