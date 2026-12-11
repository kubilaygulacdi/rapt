package inbox

import (
	"cmp"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// Approve's confirm is a small dialog, centered across the gate screen in
// its own band at the bottom, between the text and the footer: who receives
// the draft, [ Yes ] and [ No ], and how to send it without a mouse. The
// band shows from the ask to confirm on (gate.want), and the text window
// above it is that much shorter: the dialog covers no line of the text,
// and reading to the end counts in that window (gate.ended). Only a left
// click on its [ Yes ] sends: no key does, so a key typed ahead or by
// accident never sends. Esc, or a click on [ No ], closes it and leaves
// the draft as it was; a click elsewhere does nothing; the arrows and the
// wheel scroll the text above it. Like the confirm line it replaces, its
// buttons show only after the drain, and only once the terminal has
// answered the query sent after it was drawn (gate.fence): a click read
// before that answer was made before the dialog was on screen, and counts
// for nothing. A change of the box's size closes it (Model.SetSize): a
// click aimed at a button before it must not land on another after.
//
// A click is a mouse report on the terminal's input, as a key is a byte
// there: a process that can write to that input (a multiplexer's
// send-keys, for one) can forge either. rapt ui's own panes can't: rapt
// reads only the person's terminal, and draws its panes' output from its
// emulator, never passing it on.

// dialog reports whether g shows approve's dialog with its buttons' row
// live: confirming, on the approve screen.
func (g *gate) dialog() bool { return g.mode == confirming && !g.deliver }

// box is g's dialog in a box w by h: its band rows lines, its top-left
// cell and its buttons' row. The buttons show once the terminal answered
// a confirming dialog (answered); before, "…"; while the text above is
// still to be read, what to do first; while it sends, "Sending…".
func (g *gate) box(w, h int, answered bool) (lines []string, x, y int, buttons dialogRow) {
	ask := one(fmt.Sprintf("Send this to %s?", cmp.Or(g.to, g.out.Msg.To.Project)))
	var btn bar
	switch {
	case g.dialog() && answered:
		btn = bar{{"[ Yes ]", "yes"}, {"   ", ""}, {"[ No ]", "no"}}
	case g.mode == 'b':
		btn = bar{{"Sending…", ""}}
	case g.mode == 0:
		btn = bar{{"Read the text above to its end: Yes shows then.", ""}}
	default:
		btn = bar{{"…", ""}}
	}
	text := []string{ask, "\x00", "Only a click on Yes sends. Esc closes this.", "No mouse? Esc, then in a shell run: rapt approve " + one(g.out.Msg.Thread)}
	inner := 0
	for _, t := range append(text, btn.String()) {
		inner = max(inner, ansi.StringWidth(t)+4)
	}
	inner = min(inner, w-2)
	x, y = max((w-inner-2)/2, 0), h-footer-bandH
	lines = []string{"┌" + strings.Repeat("─", inner) + "┐"}
	for i, t := range text {
		if t == "\x00" { // the buttons, centered
			lead := max((inner-ansi.StringWidth(btn.String()))/2, 0)
			buttons = dialogRow{bar: append(bar{{strings.Repeat(" ", lead), ""}}, btn...), y: y + 1 + i, x: x + 1, w: inner}
			t = buttons.bar.String()
		} else {
			t = "  " + t
		}
		lines = append(lines, "│"+pad(t, inner)+"│")
	}
	return append(lines, "└"+strings.Repeat("─", inner)+"┘"), x, y, buttons
}

// band is the rows of approve's band in a box w by h: the dialog, centered.
func (g *gate) band(w, h int, answered bool) []string {
	lines, x, _, _ := g.box(w, h, answered)
	for i, l := range lines {
		lines[i] = strings.Repeat(" ", x) + l
	}
	return lines
}

// dialogRow is the dialog's row of buttons: bar, drawn from column x of
// row y of the box, w columns wide.
type dialogRow struct {
	bar     bar
	x, y, w int
}

// at is the key of the button at x, y in the box, or "".
func (r dialogRow) at(x, y int) string {
	if y != r.y || r.bar == nil {
		return ""
	}
	return r.bar.at(x-r.x, r.w)
}

// dialogClick handles a click while approve's dialog shows: a left click on
// [ Yes ] sends the bytes the gate showed (approveGate), on [ No ] closes the
// dialog; anything else does nothing. A click on the dialog before the
// terminal answered its query is too early: it says so, and counts for
// nothing.
func (m *Model) dialogClick(c tea.Mouse) tea.Cmd {
	g := m.gate
	if c.Button != tea.MouseLeft || m.w < gateW || m.h < gateH {
		return nil
	}
	answered := m.answers >= g.fence
	if m.h < approveH {
		return nil
	}
	box, x, y, buttons := g.box(m.w, m.h, answered)
	on := c.X >= x && c.X < x+ansi.StringWidth(box[0]) && c.Y >= y && c.Y < y+len(box)
	switch buttons.at(c.X, c.Y) {
	case "yes":
		if answered { // as drawn: Yes shows only then
			g.mode = 'b'
			return m.approveGate(g)
		}
	case "no":
		g.mode = 0
	default:
		if on && !answered {
			g.note = "Nothing was sent: that click came before this question showed. Click Yes again."
		}
	}
	return nil
}
