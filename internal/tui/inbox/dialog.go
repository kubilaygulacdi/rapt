package inbox

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// Approve's confirm is a popup, centered over the gate screen, that
// opens at once (gate.want): who receives the draft, what is left to do,
// its buttons, and how to send it without a mouse. With every flag
// acknowledged and the text read to its end (gate.read: on this screen,
// or on the reading screen, the same bytes), its buttons are [ Yes ] and
// [ No ]; with a flag left, [ Go to the flag ], which closes it on the
// first one; with lines not seen yet, [ Go to the end ], which scrolls
// there. The rows it covers count as not seen (gate.window), and the end
// of the text is never under it (gate.end). Only a left click on its
// [ Yes ] sends: no key does, so a key typed ahead or by accident never
// sends. Esc, or a click on [ No ], closes it and leaves the draft as it
// was; a click elsewhere does nothing; the arrows and the wheel scroll the
// text under it. Like the confirm line it replaces, Yes shows only after
// the drain, and only once the terminal has answered the query sent after
// it was drawn (gate.fence): a click read before that answer was made
// before Yes was on screen, and counts for nothing. A change of the box's
// size closes it (Model.SetSize): a click aimed at a button before it must
// not land on another after.
//
// A click is a mouse report on the terminal's input, as a key is a byte
// there: a process that can write to that input (a multiplexer's
// send-keys, for one) can forge either. rapt ui's own panes can't: rapt
// reads only the person's terminal, and draws its panes' output from its
// emulator, never passing it on.

// popH is how many rows approve's popup takes; approveH the smallest box
// a gate screen approves in: a row of text above and below the popup.
const popH, approveH = 7, footer + popH + 2

// popBar is the gate's last line while approve's popup shows.
const popBar = "Approve: only a click on Yes in the popup sends · esc closes it"

// popY is the first row of approve's popup over body rows of text:
// centered on them.
func popY(body int) int { return max((body-popH)/2, 0) }

// popOn reports whether g shows approve's popup in a box h high: on the
// approve screen asked to confirm (want) while it reads, draining,
// confirming or busy sending, in a box tall enough.
func (g *gate) popOn(h int) bool {
	return !g.deliver && h >= approveH && (g.want && g.mode == 0 || g.mode == 'w' || g.mode == confirming || g.mode == 'b')
}

// dialog reports whether g shows approve's popup with Yes live once the
// terminal answered: confirming, on the approve screen.
func (g *gate) dialog() bool { return g.mode == confirming && !g.deliver }

// box is g's popup in a box w by h: its lines, its top-left cell and its
// buttons' row. While the text is still to be read, it says what to do
// first and has the button that goes there; Yes shows once the terminal
// answered a confirming popup (answered); before, "…"; while it sends,
// "Sending…". Its size and place don't change with what it says, and its
// buttons keep their columns: [ No ] in the middle, Yes's left of it,
// [ Go to the end ] or [ Go to the flag ] right of it, so Yes never shows
// where a click aimed at one of those could land.
func (g *gate) box(w, h int, answered bool) (lines []string, x, y int, buttons dialogRow) {
	ask := one(fmt.Sprintf("Send this to %s?", cmp.Or(g.to, g.out.Msg.To.Project)))
	left, reason := "", ""
	if g.mode == 0 { // what is left to do, while it reads
		left, reason = g.left(w)
	}
	yes := part{"       ", ""} // Yes's columns: blank but when it shows
	var rest bar
	switch {
	case g.dialog() && answered:
		yes = part{"[ Yes ]", "yes"}
	case g.mode == 'b':
		yes = part{"Sending…", ""}
	case g.mode == 0 && left != "":
		rest = bar{{"   ", ""}, {left, map[string]string{"[ Go to the flag ]": "flag", "[ Go to the end ]": "end"}[left]}}
	default:
		yes = part{"   …   ", ""}
	}
	btn := append(bar{yes, {"   ", ""}, {"[ No ]", "no"}}, rest...)
	if g.mode == 'b' || g.dialog() && !answered || g.mode == 'w' {
		btn = bar{yes} // no button while it drains, waits or sends
	}
	text := []string{ask, reason, "\x00", "Only a click on Yes sends. Esc closes this.", "No mouse? Esc, then in a shell run: rapt approve " + one(g.out.Msg.Thread)}
	inner := popReason // the widest reason, so it never changes size
	for _, t := range text {
		inner = max(inner, ansi.StringWidth(t))
	}
	inner = min(inner+4, w-2)
	x, y = max((w-inner-2)/2, 0), popY(g.body(h))
	lead := max((inner-popRow)/2, 0) // the same for every row of buttons
	lines = []string{"┌" + strings.Repeat("─", inner) + "┐"}
	for i, t := range text {
		if t == "\x00" {
			buttons = dialogRow{bar: append(bar{{strings.Repeat(" ", lead), ""}}, btn...), y: y + 1 + i, x: x + 1, w: inner}
			t = buttons.bar.String()
		} else if t != "" {
			t = "  " + t
		}
		lines = append(lines, "│"+pad(t, inner)+"│")
	}
	return append(lines, "└"+strings.Repeat("─", inner)+"┘"), x, y, buttons
}

// popReason is the widest line saying what is left to do that the popup
// leaves room for; popRow its widest row of buttons, "[ Yes ]   [ No ]   [ Go to the flag ]".
const popReason, popRow = 66, 7 + 3 + 6 + 3 + 18

// left is what approve's popup on g, w columns wide, says is left to do
// before Yes, and its button: a flag to acknowledge, or lines not seen
// yet, or not in the short view; "" when nothing is.
func (g *gate) left(w int) (button, reason string) {
	switch n := len(g.acked) - strings.Count(fmt.Sprint(g.acked), "true"); {
	case n == 1:
		return "[ Go to the flag ]", "1 scanner flag isn't acknowledged yet: acknowledge it first"
	case n > 1:
		return "[ Go to the flag ]", fmt.Sprintf("%d scanner flags aren't acknowledged yet: acknowledge each first", n)
	case g.untold(w) > 0: // the short view shows, after f
		return "[ Go to the end ]", why(g.untold(w))
	case g.read():
		return "", ""
	}
	lines, _ := g.lines(w)
	if n := g.unseen(len(lines)); n != 1 {
		return "[ Go to the end ]", fmt.Sprintf("Read to the end first: %d lines not seen yet", n)
	}
	return "[ Go to the end ]", "Read to the end first: 1 line not seen yet"
}

// dialogRow is the popup's row of buttons: bar, drawn from column x of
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

// dialogClick handles a click while approve's popup shows: a left click
// on [ Yes ] sends the bytes the gate showed (approveGate), on [ No ]
// closes the popup, on [ Go to the end ] scrolls the text there, so the
// drain, then Yes, follow (wanted), on [ Go to the flag ] closes it on the
// first flag not acknowledged; anything else does nothing. A click on the
// popup before the terminal answered its query is too early: it says so,
// and counts for nothing.
func (m *Model) dialogClick(c tea.Mouse) tea.Cmd {
	g := m.gate
	if c.Button != tea.MouseLeft || m.w < gateW || m.h < approveH {
		return nil
	}
	answered := m.answers >= g.fence
	box, x, y, buttons := g.box(m.w, m.h, answered)
	on := c.X >= x && c.X < x+ansi.StringWidth(box[0]) && c.Y >= y && c.Y < y+len(box)
	switch buttons.at(c.X, c.Y) {
	case "yes":
		if g.dialog() && answered && g.armed > 0 && m.answers >= g.armed { // drawn a double click's interval ago, and answered since
			g.mode = 'b'
			return m.approveGate(g)
		}
		g.note = "Nothing was sent: that click came as Yes showed. Click Yes again."
	case "no":
		g.mode, g.want = 0, false
	case "end":
		if g.untold(m.w) > 0 { // the full text, as Approve opens it
			g.full = true
		}
		lines, _ := g.lines(m.w)
		g.top = g.end(len(lines), m.h)
		return m.wanted(g, false)
	case "flag":
		lines, at, from := g.flagged(m.w)
		g.want, g.sel = false, max(slices.Index(g.acked, false), 0)
		g.top = max(min(g.place(from[g.sel], at[g.sel], m.h), g.end(len(lines), m.h)), 0)
		g.note = "Acknowledge each flag: space on it, tab to the next, A for all. Then choose Approve again."
	default:
		if on && g.dialog() && !answered {
			g.note = "Nothing was sent: that click came before this question showed. Click Yes again."
		}
	}
	return nil
}
