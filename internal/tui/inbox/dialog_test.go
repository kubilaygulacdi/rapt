package inbox

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/scan"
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

// texted is a model 100 wide and h high on an approve screen of n lines
// of text, shown as they are, to Bora and 2 others.
func texted(h, n int) (*Model, *gate) {
	var text strings.Builder
	for i := range n {
		fmt.Fprintf(&text, "line %d of the draft\n", i+1)
	}
	m := New(context.Background(), Deps{Drain: func() error { return nil }})
	m.SetSize(100, h)
	g := &gate{out: flow.Outgoing{Msg: message.Message{Thread: "T-7f3k9q", To: message.To{Project: "core-api"}}}, data: []byte(text.String()), header: "rapt will sign and send this text as threads/x", full: true, to: "Bora and 2 others (core-api)", unlock: func() {}}
	m.gate = g
	return m, g
}

// buttonAt is where the popup in m has the button that presses key, as it
// shows now.
func buttonAt(t *testing.T, m *Model, key string) (x, y int) {
	t.Helper()
	_, _, _, b := m.gate.box(m.w, m.h, m.answers >= m.gate.fence)
	for x := b.x; x < b.x+b.w; x++ {
		if b.at(x, b.y) == key {
			return x, b.y
		}
	}
	t.Fatalf("no %q button in the popup: %q", key, b.bar.String())
	return 0, 0
}

// buttonsAt is where approve's popup has [ Yes ] and [ No ] in m once
// they show, whatever it shows now.
func buttonsAt(m *Model) (yes, no, y int) {
	c := *m.gate
	c.mode = confirming
	_, _, _, b := c.box(m.w, m.h, true)
	return b.x + strings.Index(b.bar.String(), "[ Yes ]") + 2, b.x + strings.Index(b.bar.String(), "[ No ]") + 2, b.y
}

// click is a left click at x, y on m.
func click(m *Model, x, y int) tea.Cmd {
	_, cmd := m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	return cmd
}

// yesShows is the terminal's answer to the query the popup on g sent once
// drawn with "…": its Yes shows, and does not count yet.
func yesShows(t *testing.T, m *Model, g *gate) {
	t.Helper()
	m.Update(asked{g, g.gen})
	if _, cmd := m.Update(uv.PrimaryDeviceAttributesEvent{62, 22}); cmd == nil || g.armed != -1 {
		t.Fatalf("Yes shows, and no query of its own follows (armed %d)", g.armed)
	}
}

// answered is yesShows, then armAfter later the query sent once Yes was
// drawn, and the terminal's answer to it: Yes counts.
func answered(t *testing.T, m *Model, g *gate) {
	t.Helper()
	yesShows(t, m, g)
	m.Update(arm{g, g.gen})
	m.Update(uv.PrimaryDeviceAttributesEvent{62, 22})
	if g.armed <= 0 || m.answers < g.armed {
		t.Fatalf("Yes's own query not answered: armed %d, answers %d", g.armed, m.answers)
	}
}

// TestPopupLayout: approve's popup is centered over the gate screen's
// text, at every size a gate approves in, in every state: the text shows
// in the rows around it as the window has it, and the footer below it,
// the last line naming no button but saying only Yes in the popup sends.
// It names who receives the draft and how to send it without a mouse. Its
// buttons' row has [ Go to the flag ] while a flag is left, [ Go to the
// end ] while lines are not seen yet (and says how many), "…" while it
// drains or before the terminal answered, [ Yes ] and [ No ] only once it
// has, and "Sending…" while it sends.
func TestPopupLayout(t *testing.T) {
	for _, w := range []int{gateW, 100, 160} {
		for h := approveH; h <= 40; h++ {
			body := h - footer
			for _, st := range []struct {
				mode     byte
				want     bool
				flags    int
				answered bool
				row      string
				keys     string
				reason   string
			}{
				{0, true, 0, false, "[ No ]   [ Go to the end ]", "no end", fmt.Sprintf("Read to the end first: %d lines not seen yet", 62-(body-popH))}, // 2 lines of header; lines 1-7 and those under the popup not seen
				{0, true, 2, false, "[ No ]   [ Go to the flag ]", "no flag", "2 scanner flags aren't acknowledged yet: acknowledge each first"},
				{0, true, 1, false, "[ No ]   [ Go to the flag ]", "no flag", "1 scanner flag isn't acknowledged yet: acknowledge it first"},
				{'w', false, 0, false, "…", "", ""},
				{confirming, false, 0, false, "…", "", ""},
				{confirming, false, 0, true, "[ Yes ]   [ No ]", "yes no", ""},
				{'b', false, 0, true, "Sending…", "", ""},
			} {
				m, g := texted(h, 60)
				m.SetSize(w, h)
				g.mode, g.want, g.top = st.mode, st.want, 7
				for i := range st.flags {
					g.flags, g.acked = append(g.flags, scan.Flag{Line: 50 + i, Rule: "r1"}), append(g.acked, false)
				}
				lines, _ := g.lines(w)
				v := strings.Split(ansi.Strip(g.view(w, h, st.answered)), "\n")
				name := fmt.Sprintf("%dx%d, mode %q, %d flags", w, h, st.mode, st.flags)
				if len(v) != h || g.body(h) != body {
					t.Fatalf("%s: %d rows, body %d", name, len(v), g.body(h))
				}
				py := popY(body)
				for i := range body { // the text, around the popup
					if want := ansi.Strip(fit(lines[g.top+i], w)); (i < py || i >= py+popH) && v[i] != want {
						t.Fatalf("%s: row %d is %q, want the text's %q", name, i, v[i], want)
					}
				}
				pop := v[py : py+popH]
				x := strings.Index(pop[0], "┌")
				bw := ansi.StringWidth(strings.TrimRight(pop[0][x:], " "))
				lead := ansi.StringWidth(pop[0][:x])
				if x < 0 || !strings.HasPrefix(pop[popH-1][x:], "└") || abs(w-bw-2*lead) > 1 || py < 1 || py+popH >= body || abs(body-popH-2*py) > 1 {
					t.Errorf("%s: the popup is not centered over the text:\n%s", name, strings.Join(v, "\n"))
				}
				all := strings.Join(pop, "\n")
				for _, s := range []string{"Send this to Bora and 2 others (core-api)?", "Only a click on Yes sends. Esc closes this.", "No mouse? Esc, then in a shell run: rapt approve T-7f3k9q", st.row, st.reason} {
					if !strings.Contains(all, s) {
						t.Errorf("%s: the popup lacks %q:\n%s", name, s, all)
					}
				}
				if strings.Contains(all, "[ Yes ]") != (st.keys == "yes no") {
					t.Errorf("%s: [ Yes ] shows wrongly:\n%s", name, all)
				}
				if !strings.HasPrefix(v[body], fmt.Sprintf("lines 8-%d of %d", 7+body, len(lines))) || v[h-1] != fit(popBar, w) {
					t.Errorf("%s: the footer is not below the text: %q … %q", name, v[body], v[h-1])
				}
				_, _, by, buttons := g.box(w, h, st.answered)
				var keys []string
				for cx := -1; cx <= w; cx++ {
					if k := buttons.at(cx, buttons.y); k != "" && (len(keys) == 0 || keys[len(keys)-1] != k) {
						keys = append(keys, k)
					}
				}
				if got := strings.Join(keys, " "); got != st.keys || by != py || !strings.Contains(pop[buttons.y-py], st.row) {
					t.Errorf("%s: buttons %q at row %d, want %q at %d", name, got, buttons.y, st.keys, py+3)
				}
			}
		}
	}
	for h := gateH; h < approveH; h++ { // too short for the popup
		m, g := approving(t, h)
		if cmd := m.send(g); cmd != nil || g.want || g.popOn(m.h) || !strings.Contains(g.note, "too short to approve in") || strings.Contains(ansi.Strip(m.View().Content), "Send this to") {
			t.Errorf("%d rows: approve asked (cmd %v, want %v, note %q)", h, cmd != nil, g.want, g.note)
		}
	}
}

// confirmed is m asked to approve g by a, its text read, through the
// drain to the popup with Yes, before the terminal answered its query;
// answer is the terminal's answer to it.
func confirmed(t *testing.T, m *Model, g *gate) (answer func()) {
	t.Helper()
	g.mode, g.want = 0, false
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if cmd == nil {
		t.Fatalf("a asked nothing: note %q", g.note)
	}
	_, tick := m.Update(cmd()) // drained: Yes shows, its query follows
	if !g.dialog() || tick == nil {
		t.Fatalf("no Yes after the drain: mode %q", g.mode)
	}
	return func() { answered(t, m, g) }
}

// TestApproveDialog: once read, Approve opens the popup and, after the
// drain, it has Yes. No key sends from it: y, n, Enter, Space and the rest
// do nothing, and the arrows scroll the text under it; Esc closes it, as a
// click on [ No ] does, the draft as it was. A click queued before the
// terminal answered the query sent after Yes was drawn counts for nothing,
// on [ Yes ]'s place too. A click outside it, on the last line's buttons'
// place too, or a right click on [ Yes ], does nothing. A left click on
// [ Yes ] sends.
func TestApproveDialog(t *testing.T) {
	m, g := approving(t, 30)
	whole, wholeFile := g.out.Msg, g.data
	answer := confirmed(t, m, g)
	yes, no, y := buttonsAt(m)
	if v := ansi.Strip(m.View().Content); !strings.Contains(v, "Send this to Ada (core-api)?") || strings.Contains(v, "[ Yes ]") {
		t.Fatalf("before the terminal answered, the popup shows its buttons, or none:\n%s", v)
	}
	if cmd := click(m, yes, y); cmd != nil || !g.dialog() || !strings.Contains(g.note, "that click came before this question showed") {
		t.Fatalf("a click queued before the fence: sent %v, mode %q, note %q", cmd != nil, g.mode, g.note)
	}
	answer()
	if v := ansi.Strip(m.View().Content); !strings.Contains(v, "[ Yes ]   [ No ]") {
		t.Fatalf("after the terminal answered, no buttons:\n%s", v)
	}
	for _, k := range []tea.KeyPressMsg{{Code: 'y', Text: "y"}, {Code: 'n', Text: "n"}, {Code: tea.KeyEnter}, {Code: tea.KeySpace}, {Code: 'a', Text: "a"}, {Code: 'q', Text: "q"}, {Code: tea.KeyTab}, {Code: 'Y', Text: "Y"}, {Code: 'm', Text: "m"}, {Code: tea.KeyDown}, {Code: tea.KeyEnd}} {
		if _, cmd := m.Update(k); cmd != nil || !g.dialog() || m.gate != g || m.menu != nil {
			t.Fatalf("%s in the popup: cmd %v, mode %q, menu %v", k, cmd != nil, g.mode, m.menu != nil)
		}
	}
	for _, c := range [][3]int{{1, 1, int(tea.MouseLeft)}, {yes, y - 1, int(tea.MouseLeft)}, {yes, y, int(tea.MouseRight)}, {yes, y, int(tea.MouseMiddle)}, {3, m.h - 1, int(tea.MouseLeft)}, {yes, m.h - 1, int(tea.MouseLeft)}} {
		if _, cmd := m.Update(tea.MouseClickMsg{X: c[0], Y: c[1], Button: tea.MouseButton(c[2])}); cmd != nil || !g.dialog() || m.menu != nil || m.gate != g {
			t.Fatalf("a click at %v: cmd %v, mode %q, menu %v", c, cmd != nil, g.mode, m.menu != nil)
		}
	}
	m.Update(tea.MouseWheelMsg{X: yes, Y: y, Button: tea.MouseWheelDown})
	if !g.dialog() {
		t.Fatal("the wheel closed the popup")
	}

	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape}) // Esc: back to the screen, the draft as it was
	if g.mode != 0 || g.popOn(m.h) || m.gate != g || g.out.Msg.Body != whole.Body || string(g.data) != string(wholeFile) {
		t.Fatalf("esc: mode %q, popup %v, gate open %v", g.mode, g.popOn(m.h), m.gate == g)
	}
	confirmed(t, m, g)()
	if cmd := click(m, no, y); cmd != nil || g.mode != 0 || g.popOn(m.h) || m.gate != g {
		t.Fatalf("No: cmd %v, mode %q", cmd != nil, g.mode)
	}
	confirmed(t, m, g)()
	if cmd := click(m, yes, y); cmd == nil || g.mode != 'b' {
		t.Fatalf("Yes: cmd %v, mode %q", cmd != nil, g.mode)
	}
}

// TestApproveReadBefore: text read to its end on the approve screen before
// Approve counts: scrolled back to its top, Approve opens the popup and
// drains at once, and Yes shows once the terminal answered.
func TestApproveReadBefore(t *testing.T) {
	m, g := texted(30, 60)
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	m.Update(tea.KeyPressMsg{Code: tea.KeyHome})
	if v := ansi.Strip(m.View().Content); !g.seen[1] || g.top != 0 || strings.Contains(v, "line 60 of") {
		t.Fatalf("End, then Home: seen %v, top %d", g.seen, g.top)
	}
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if cmd == nil || g.mode != 'w' || !strings.Contains(ansi.Strip(m.View().Content), "Send this to") {
		t.Fatalf("Approve with the end read before: cmd %v, mode %q", cmd != nil, g.mode)
	}
	m.Update(cmd())
	answered(t, m, g)
	if v := ansi.Strip(m.View().Content); !strings.Contains(v, "[ Yes ]   [ No ]") || g.top != 0 {
		t.Fatalf("no Yes, or the text moved (top %d):\n%s", g.top, v)
	}
	if yes, _, y := buttonsAt(m); click(m, yes, y) == nil || g.mode != 'b' {
		t.Fatalf("Yes: mode %q", g.mode)
	}
}

// TestApproveGoToEnd: Approve with lines not seen yet opens the popup at
// once, saying how many, with [ Go to the end ] in Yes's place, and no
// Yes. Go to the end scrolls the text to its end,
// its last line in a row the popup leaves uncovered (the bottom one, or,
// for a short text whose end the popup covers, the one just above it);
// then the drain, then "…" until the terminal answered the query sent
// after that frame, then Yes, which sends. Rows under the popup never
// count as seen.
func TestApproveGoToEnd(t *testing.T) {
	const body = 30 - footer
	for _, c := range []struct {
		name    string
		n       int // lines of text
		unseen  int
		lastRow int // where Go to the end puts the last line
	}{
		{"long", 60, 62 - (body - popH), body - 1}, // 2 lines of header; those under the popup not seen
		{"short, its end under the popup", 12, 14 - popY(body), popY(body) - 1},
	} {
		m, g := texted(30, c.n)
		m.gate, m.opening, g.want = nil, true, true // Approve chose it: open(…, 'a')
		_, cmd := m.Update(opened{g: g})
		m.View() // drawn with the popup: the rows under it count for nothing
		if _, cmd = m.Update(cmd()); cmd != nil || g.mode != 0 || !g.want || g.seen[1] {
			t.Fatalf("%s: drained with the end unseen: mode %q, seen %v", c.name, g.mode, g.seen)
		}
		v := ansi.Strip(m.View().Content)
		if !strings.Contains(v, fmt.Sprintf("Read to the end first: %d lines not seen yet", c.unseen)) || strings.Contains(v, "[ Yes ]") {
			t.Fatalf("%s: the popup before the end:\n%s", c.name, v)
		}
		yes, _, y := buttonsAt(m)
		x, y := buttonAt(t, m, "end")
		if cmd = click(m, x, y); cmd == nil || g.mode != 'w' || !g.seen[1] {
			t.Fatalf("%s: Go to the end: no drain (mode %q)", c.name, g.mode)
		}
		lines, _ := g.lines(m.w)
		rows := strings.Split(ansi.Strip(m.View().Content), "\n")
		if rows[c.lastRow] != ansi.Strip(fit(lines[len(lines)-1], m.w)) || c.lastRow >= popY(body) && c.lastRow < popY(body)+popH {
			t.Fatalf("%s: the last line is not at row %d:\n%s", c.name, c.lastRow, strings.Join(rows, "\n"))
		}
		if click(m, x, y) != nil || g.mode != 'w' { // a double click's second, while it drains
			t.Fatalf("%s: a second click on Go to the end did something", c.name)
		}
		m.Update(cmd())
		if v := ansi.Strip(m.View().Content); strings.Contains(v, "[ Yes ]") || click(m, yes, y) != nil || g.mode != confirming {
			t.Fatalf("%s: Yes before the terminal answered:\n%s", c.name, v)
		}
		yesShows(t, m, g)
		if v := ansi.Strip(m.View().Content); !strings.Contains(v, "[ Yes ]") {
			t.Fatalf("%s: no Yes once the terminal answered:\n%s", c.name, v)
		}
		if click(m, x, y) != nil || g.mode != confirming { // a double click's second, as Yes shows: where Go to the end was
			t.Fatalf("%s: a second click on Go to the end, as Yes showed, did something", c.name)
		}
		if click(m, yes, y) != nil || g.mode != confirming || !strings.Contains(g.note, "that click came as Yes showed") {
			t.Fatalf("%s: a click on Yes before its own query was answered: mode %q, note %q", c.name, g.mode, g.note)
		}
		m.Update(arm{g, g.gen})
		if click(m, yes, y) != nil || g.mode != confirming {
			t.Fatalf("%s: a click on Yes before the terminal answered its own query did something", c.name)
		}
		m.Update(uv.PrimaryDeviceAttributesEvent{62, 22})
		if cmd := click(m, yes, y); cmd == nil || g.mode != 'b' {
			t.Fatalf("%s: Yes after the end was read: cmd %v, mode %q", c.name, cmd != nil, g.mode)
		}
	}
}

// TestPopupYesApart: at every width a gate approves in, no cell where the
// popup shows [ Go to the end ] or [ Go to the flag ] is ever one of
// [ Yes ]'s, so no click aimed at those lands on Yes.
func TestPopupYesApart(t *testing.T) {
	for w := gateW; w <= 200; w++ {
		m, g := texted(30, 60)
		m.SetSize(w, 30)
		cells := func(key string) map[int]bool {
			_, _, _, b := g.box(m.w, m.h, true)
			out := map[int]bool{}
			for x := -1; x <= w; x++ {
				if b.at(x, b.y) == key {
					out[x] = true
				}
			}
			return out
		}
		g.mode, g.want = confirming, false
		yes := cells("yes")
		g.mode, g.want = 0, true
		end := cells("end")
		g.flags, g.acked = []scan.Flag{{Line: 5, Rule: "r1"}}, []bool{false}
		flag := cells("flag")
		if len(yes) != 7 || len(end) == 0 || len(flag) == 0 {
			t.Fatalf("%d wide: yes %d cells, end %d, flag %d", w, len(yes), len(end), len(flag))
		}
		for x := range yes {
			if end[x] || flag[x] {
				t.Fatalf("%d wide: column %d is Yes's and a Go to button's", w, x)
			}
		}
	}
}

// TestPopupFlags: with a flag not acknowledged, Approve opens the popup
// saying so, with [ Go to the flag ] and no Yes, however the text was
// read; the button closes it on the first flag left. Once every flag is,
// Approve goes on to Yes.
func TestPopupFlags(t *testing.T) {
	m, g := texted(30, 20)
	g.flags, g.acked = []scan.Flag{{Line: 2, Rule: "r1"}, {Line: 15, Rule: "r2"}}, []bool{true, false}
	m.View() // every line seen
	if _, cmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"}); cmd != nil || !g.want || g.mode != 0 {
		t.Fatalf("a with a flag left: cmd %v, mode %q", cmd != nil, g.mode)
	}
	v := ansi.Strip(m.View().Content)
	if !strings.Contains(v, "1 scanner flag isn't acknowledged yet") || strings.Contains(v, "[ Yes ]") {
		t.Fatalf("the popup with a flag left:\n%s", v)
	}
	x, y := buttonAt(t, m, "flag")
	if cmd := click(m, x, y); cmd != nil || g.want || g.popOn(m.h) || g.sel != 1 || !strings.Contains(g.note, "Acknowledge each flag") {
		t.Fatalf("Go to the flag: want %v, flag %d, note %q", g.want, g.sel, g.note)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeySpace})
	if _, cmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"}); cmd == nil || g.mode != 'w' {
		t.Fatalf("a with every flag acknowledged: mode %q", g.mode)
	}
}

// TestPopupCoveredFlag: with the popup open, space acknowledges no flag
// unless the flag and the line it is on show whole, uncovered; it brings
// them just above the popup, where space acknowledges it. In a window with
// no room for them beside the popup, space acknowledges nothing.
func TestPopupCoveredFlag(t *testing.T) {
	m, g := texted(30, 40)
	g.flags, g.acked = []scan.Flag{{Line: 20, Rule: "r1"}}, []bool{false}
	m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	_, at := g.lines(m.w)
	py := popY(g.body(m.h))
	g.top = at[0] - py - 2 // the flag's line under the popup
	if m.View(); !g.popOn(m.h) || g.shown(at[0], m.h) {
		t.Fatalf("the flag is not under the popup: popup %v, top %d", g.popOn(m.h), g.top)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeySpace})
	if g.acked[0] || at[0]-g.top != py-1 {
		t.Fatalf("space on a covered flag: acked %v, its row %d, want %d", g.acked[0], at[0]-g.top, py-1)
	}
	if m.Update(tea.KeyPressMsg{Code: tea.KeySpace}); !g.acked[0] {
		t.Fatal("space on the flag above the popup acknowledged nothing")
	}

	// 12 rows: no room above or below the popup for the flagged line and
	// its flag together, so space acknowledges nothing; Esc closes the
	// popup, and then it does.
	m, g = texted(approveH, 40)
	g.flags, g.acked = []scan.Flag{{Line: 20, Rule: "r1"}}, []bool{false}
	m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	for range 3 {
		m.Update(tea.KeyPressMsg{Code: tea.KeySpace})
		if m.View(); g.acked[0] || !g.popOn(m.h) {
			t.Fatalf("12 rows: space acknowledged a flag not shown whole (popup %v, top %d)", g.popOn(m.h), g.top)
		}
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab}) // to it: tab moves on from one flag to itself
	if m.Update(tea.KeyPressMsg{Code: tea.KeySpace}); !g.acked[0] {
		t.Fatal("12 rows, the popup closed: space on the flag shown whole acknowledged nothing")
	}
}

// TestPopupClose: Esc, or a click on [ No ], closes the popup before Yes
// too, the approve screen open, the draft as it was; a click elsewhere,
// on the last line's buttons too, does nothing.
func TestPopupClose(t *testing.T) {
	m, g := texted(30, 60)
	data := string(g.data)
	open := func() {
		if m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"}); !g.popOn(m.h) {
			t.Fatal("a opened no popup")
		}
	}
	open()
	for _, at := range [][2]int{{1, 1}, {2, m.h - 1}, {12, m.h - 1}, {50, 28}} {
		if cmd := click(m, at[0], at[1]); cmd != nil || !g.popOn(m.h) || m.gate != g {
			t.Fatalf("a click at %v outside the popup: cmd %v, popup %v", at, cmd != nil, g.popOn(m.h))
		}
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if g.popOn(m.h) || m.gate != g || string(g.data) != data {
		t.Fatalf("esc: popup %v, gate open %v", g.popOn(m.h), m.gate == g)
	}
	open()
	if x, y := buttonAt(t, m, "no"); click(m, x, y) != nil || g.popOn(m.h) || m.gate != g {
		t.Fatalf("No: popup %v, gate open %v", g.popOn(m.h), m.gate == g)
	}
}

// TestDialogResize: a change of the box's size closes the popup, so a
// click aimed at [ No ] before it can't land on [ Yes ] after; what was
// read counts no more, on the approve screen or the reading screen. The
// same size again changes nothing.
func TestDialogResize(t *testing.T) {
	m, g := approving(t, 30)
	confirmed(t, m, g)()
	yes, no, y := buttonsAt(m)
	m.SetSize(100, 30)
	if !g.dialog() {
		t.Fatal("the same size closed the popup")
	}
	for _, resize := range []func(){func() { m.Update(tea.WindowSizeMsg{Width: 120, Height: 30}) }, func() { m.SetSize(100, 31) }} {
		if !g.dialog() {
			confirmed(t, m, g)()
		}
		m.reads = map[string][32]byte{"T-7f3k9q": sha256.Sum256(g.data)}
		resize()
		if g.dialog() || g.want || g.popOn(m.h) || g.mode != 0 || g.seen != [2]bool{} || g.prior || m.reads != nil || !strings.Contains(g.note, "The window changed size") {
			t.Fatalf("a resize left the popup: mode %q, want %v, note %q", g.mode, g.want, g.note)
		}
		for _, x := range []int{yes, no, yes + 10, no + 10} {
			if cmd := click(m, x, y); cmd != nil || g.mode == 'b' {
				t.Fatalf("a click at the old buttons' row, column %d, sent", x)
			}
		}
	}
	g.mode, g.gen = 'w', g.gen+1 // a resize while it drains: the drain's end shows no Yes
	m.SetSize(100, 30)
	if m.Update(drained{g, g.gen, nil}); g.mode != 0 || g.dialog() {
		t.Fatalf("a drain ended after a resize showed Yes: mode %q", g.mode)
	}
}

// TestReadingScreenRead: my draft read to its last line on the reading
// screen counts at approve's popup when the bytes it sends are the ones
// the reading screen had, and its rendering showed every character: the
// popup has Yes after the drain, the approve screen unread. It does not
// count when the end was not on screen, a menu was open over it, the
// bytes differ (renumbered, or changed since), the rendering hides
// something (a heading ending in #), or the box changed size since.
func TestReadingScreenRead(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 4, 0, 0, time.UTC)
	base := message.Message{ID: message.NewID(now), Thread: "T-7f3k9q", Kind: message.KindDocument, Seq: 1, Version: 1, From: "ada", To: message.To{Project: "core-api", Owners: []string{"bora"}}, Created: now,
		Body: "# Refund states\n\n" + strings.Repeat("A line of the document.\n", 60)}
	with := func(f func(*message.Message)) message.Message {
		d := base
		f(&d)
		return d
	}
	hides := with(func(d *message.Message) { d.Body = "# Use C#\n" + d.Body })
	turkishDoc := with(func(d *message.Message) {
		d.Body = "# İade durumları\n\n" + turkish + "\n\n" + turkish + "\n" + d.Body
	})
	for _, c := range []struct {
		name  string
		draft message.Message // the reading screen's
		sent  message.Message // the gate's
		end   bool            // the reading screen scrolled to its end
		menu  bool
		size  bool
		count bool
	}{
		{"read, the same bytes", base, base, true, false, false, true},
		{"Turkish, wrapped", turkishDoc, turkishDoc, true, false, false, true},
		{"not to the end", base, base, false, false, false, false},
		{"a menu over it", base, base, true, true, false, false},
		{"renumbered", base, with(func(d *message.Message) { d.Seq, d.InReplyTo = 2, d.ID }), true, false, false, false},
		{"changed", base, with(func(d *message.Message) { d.Body += "One more.\n" }), true, false, false, false},
		{"hides a character", hides, hides, true, false, false, false},
		{"resized since", base, base, true, false, true, false},
	} {
		m := New(context.Background(), Deps{Drain: func() error { return nil }, Now: func() time.Time { return clock }})
		m.synced, m.focused = true, true
		m.snap.secs[0] = []row{{kind: 'D', thread: "T-7f3k9q", seq: 1, title: "Refund states", project: "core-api", who: "Bora", glyph: needs, full: "Your document, not sent yet"}}
		m.snap.drafts = map[string]message.Message{"T-7f3k9q": c.draft}
		m.SetSize(100, 30)
		m.cur = 2
		m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if c.end {
			m.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
		}
		if c.menu {
			m.menu = &menu{items: []part{{"Open", "o"}}, x: 1, y: 1}
		}
		m.View()
		m.menu = nil
		if c.size {
			m.SetSize(100, 31)
		}
		b, err := message.Render(c.sent)
		if err != nil {
			t.Fatal(err)
		}
		g := &gate{out: flow.Outgoing{Msg: c.sent, Bytes: b}, data: b, ask: "Send this document?", sum: flow.Summary(c.sent, message.Message{}, func(h string) string { return h }), to: "Bora (core-api)", want: true, unlock: func() {}}
		m.opening = true
		_, cmd := m.Update(opened{g: g})
		_, cmd = m.Update(cmd())
		if g.prior != c.count || (cmd != nil) != c.count || (g.mode == 'w') != c.count {
			t.Errorf("%s: counted %v (drain %v, mode %q), want %v", c.name, g.prior, cmd != nil, g.mode, c.count)
		}
		if v := ansi.Strip(m.View().Content); !c.count && !strings.Contains(v, "[ Go to the end ]") {
			t.Errorf("%s: no Go to the end:\n%s", c.name, v)
		}
	}
}

// TestDialogNoMenu: no actions menu opens on the approve screen while
// Approve waits (between the menu's Approve and the popup, or while the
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
	if g.dialog() || g.mode != confirming || g.popOn(m.h) {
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

// TestPopupCoversFlag: while approve's popup is open, space acknowledges
// no flag it covers; it, or tab, shows the flag just above the popup,
// where space does.
func TestPopupCoversFlag(t *testing.T) {
	m, g := texted(30, 60)
	g.flags, g.acked = []scan.Flag{{Line: 20, Rule: "r1"}}, []bool{false}
	m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	_, at := g.lines(m.w)
	for _, k := range []rune{tea.KeySpace, tea.KeyTab} {
		g.top = at[0] - popY(g.body(m.h)) - 2 // the flag's line under the popup
		if g.shown(at[0], m.h) {
			t.Fatal("the flag's line shows under the popup")
		}
		if m.Update(tea.KeyPressMsg{Code: k}); g.acked[0] || !g.shown(at[0], m.h) || at[0]-g.top != popY(g.body(m.h))-1 {
			t.Fatalf("%q on a flag under the popup: acknowledged %v, the flag now at row %d", k, g.acked[0], at[0]-g.top)
		}
	}
	if m.Update(tea.KeyPressMsg{Code: tea.KeySpace}); !g.acked[0] {
		t.Fatal("space on a flag shown above the popup acknowledged nothing")
	}
}
