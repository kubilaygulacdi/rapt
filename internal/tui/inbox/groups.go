package inbox

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
)

// The rows (docs/design.md §2.4) go by where each thread stands for me,
// not by who opened it: NEEDS YOU (my draft to approve, an answer to
// deliver, a document or reply not given to my agent yet, one it read
// before I opened it, one still held for me while it has the rest, or one
// whose delivery failed), WAITING (sent, the
// other side has it, or on its way to my agent and not read yet), WITH
// AGENT (my agent read it, rapt_read's receipt or trace, and I opened it or
// it was handed over), and CLOSED, folded until opened. Who opened a thread (row.out)
// still decides routing, notifications and what rapt tells my agent.
// Each group has its heading and count, its rows newest first.
//
// A thread's row is two lines: its glyph and title, then its latest
// document's number (flow.Number), what happens next for me and how long
// ago it last moved. A thread with my draft says that, with no number, and
// the other person:
//
//	NEEDS YOU (2)
//	 ● Refund events
//	   Emma #7 · replied · 2m
//	 ● Payment validation
//	   Approve draft · Alex · 5m
const (
	gNeeds = iota
	gWaiting
	gAgent
	gClosed
)

// groupNames are the groups' headings, by group.
var groupNames = [...]string{"NEEDS YOU", "WAITING", "WITH AGENT", "CLOSED"}

// group is r's group by its state now (state): what needs me, then a
// closed thread, then one on its way to my agent or my Claude, which
// waits, then one my agent read, else one waiting for the other side, a
// legacy thread I answered too.
func (m *Model) group(r row) int {
	switch r = m.state(r); {
	case r.glyph == needs:
		return gNeeds
	case r.status == "closed":
		return gClosed
	case moving(r): // on its way, not read yet
		return gWaiting
	case r.status == "with your agent" || r.status == "in your Claude" || r.status == "answered in part" && r.out:
		return gAgent
	}
	return gWaiting
}

// rows is the sidebar's rows: each group's heading, with how many rows it
// has ("NEEDS YOU (2)"), and its items, newest first (row.at), NEEDS YOU
// always, WAITING and WITH AGENT when they have any, then CLOSED's heading
// and, once opened, its items; then the Invalid group, and last the TEAM
// section.
func (m *Model) rows() []row {
	var groups [4][]row
	for i, sec := range m.snap.secs[:2] {
		for _, r := range sec {
			r.out = i == 0
			g := m.group(r)
			groups[g] = append(groups[g], r)
		}
	}
	var out []row
	for g, rs := range groups {
		slices.SortStableFunc(rs, func(a, b row) int { return b.at.Compare(a.at) })
		switch {
		case g == gClosed && len(rs) > 0:
			out = append(out, row{kind: 'z', seq: g, label: fmt.Sprintf("%s %s (%d)", map[bool]string{false: "▸", true: "▾"}[m.closed], groupNames[g], len(rs))})
			if m.closed {
				out = append(out, rs...)
			}
		case g == gNeeds || g != gClosed && len(rs) > 0:
			out = append(append(out, row{kind: 'h', seq: g, label: fmt.Sprintf("%s (%d)", groupNames[g], len(rs))}), rs...)
		}
	}
	if n := len(m.snap.secs[2]); n > 0 {
		out = append(out, row{kind: 'i', label: fmt.Sprintf("INVALID (%d), never acted on %s", n, map[bool]string{false: "▸", true: "▾"}[m.invalid])})
		if m.invalid {
			out = append(out, m.snap.secs[2]...)
		}
	}
	return append(out, m.snap.team.rows()...)
}

// folded reports whether thread's row is in the CLOSED group while it is
// folded: not among the rows.
func (m *Model) folded(thread string) bool {
	if m.closed || thread == "" {
		return false
	}
	for i, sec := range m.snap.secs[:2] {
		for _, r := range sec {
			if r.thread == thread {
				r.out = i == 0
				return m.group(r) == gClosed
			}
		}
	}
	return false
}

// height is how many lines r takes: a thread's two, any other row one.
func height(r row) int {
	if r.item() {
		return 2
	}
	return 1
}

// offsets is the first line of each of rows, and, last, how many lines
// they take.
func offsets(rows []row) []int {
	off := make([]int, len(rows)+1)
	for i, r := range rows {
		off[i+1] = off[i] + height(r)
	}
	return off
}

// top is the first line shown in a body of n lines: the selected row and
// the one after it whole on screen, the selected row's first line never
// above it.
func (m *Model) top(n int) int {
	rows := m.rows()
	off := offsets(rows)
	cur := min(m.cur, len(rows)-1)
	if cur < 0 {
		return 0
	}
	return max(min(off[min(cur+2, len(rows))]-n, off[cur]), 0)
}

// rowAt is the row at line y of a body whose first line is top, and the
// line of that row it is on (0 or 1); -1 if none.
func rowAt(rows []row, top, y int) (n, sub int) {
	off := offsets(rows)
	l := top + y
	if y < 0 || l >= off[len(rows)] {
		return -1, 0
	}
	n, _ = slices.BinarySearch(off, l+1)
	return n - 1, l - off[n-1]
}

// age is how long ago at was, at now, in a few columns: "now", "5m", "3h",
// "2d", "1y"; "" for no time.
func age(at, now time.Time) string {
	if at.IsZero() {
		return ""
	}
	switch d := now.Sub(at); {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	case d < 365*24*time.Hour:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	default:
		return fmt.Sprintf("%dy", int(d/(365*24*time.Hour)))
	}
}

// next is what happens next for me on r, as r's second line says it:
// "Approve draft"; or, when it names a person, the words around their
// name: "Waiting for " Emma, Emma " replied".
func next(r row) (text, name, after string) {
	lead := r.lead
	if lead == "" {
		lead = r.who
	}
	switch s := r.status; {
	case s == "not sent yet" || s == "check and send":
		return "Approve draft", "", ""
	case s == "delete it":
		return "Older draft: delete it", "", ""
	case s == "can't check":
		return "Can't check draft", "", ""
	case s == "deliver":
		return "Deliver answer", "", ""
	case s == "deliver correction":
		return "Deliver correction", "", ""
	case s == "asked":
		return "Old format", "", ""
	case s == "new":
		return "New document", "", ""
	case s == "replied" && lead != "":
		return "", lead, " replied"
	case s == "note" && lead != "":
		return "", lead, " wrote a note"
	case s == "with your agent" || s == "in your Claude":
		return "With agent", "", ""
	case s == "agent read it":
		return "Agent read it", "", ""
	case s == "connecting":
		return "Connecting to agent…", "", ""
	case s == "agent to read":
		return "Waiting for agent…", "", ""
	case s == "delivery failed":
		return "Delivery failed · Retry", "", ""
	case s == "held document" || s == "held documents":
		return "Give " + s, "", ""
	case s == "to your Claude":
		return "Going to your Claude", "", ""
	case s == "answered in part" && r.out:
		return "Partly answered", "", ""
	case s == "answered in part":
		return "You answered part", "", ""
	case s == "answered":
		return "You answered", "", ""
	case strings.HasPrefix(s, "waiting for "):
		return "Waiting for ", strings.TrimPrefix(s, "waiting for "), ""
	case s == "":
		return "", "", ""
	}
	return strings.ToUpper(r.status[:1]) + r.status[1:], "", ""
}

// number is the number r shows: of its thread's latest document, or, where
// its words are about one on its way to my agent, read by it, held for me
// or an answer to deliver, that one's. ok is false for none: a thread with a draft of mine is
// about that, which has none.
func number(r row) (x flow.Number, ok bool) {
	x = r.num
	switch r.status {
	case "connecting", "agent to read", "delivery failed", "agent read it", "with your agent", "held document", "held documents", "deliver", "deliver correction", "to your Claude":
		if r.about.N > 0 {
			x = r.about
		}
	}
	return x, x.N > 0 && r.kind != 'D'
}

// hash is number as a second line has it after the name: " #7", "" for
// none.
func hash(r row) string {
	x, ok := number(r)
	if !ok {
		return ""
	}
	return fmt.Sprintf(" #%d", x.N)
}

// numbered is s, or the longest of the shorter forms after it that fits, in
// w columns after r's name (at most 14) and number: "Emma #7 · replied · 2m".
// Too narrow for the last, its name is cut, never the number.
func numbered(r row, w int, s ...string) string {
	n := hash(r)
	for _, t := range s {
		if l := fit(r.with, 14) + n + " · " + t; ansi.StringWidth(l) <= w {
			return l
		}
	}
	t := n + " · " + s[len(s)-1]
	return fit(fit(r.with, max(w-ansi.StringWidth(t), 2))+t, w)
}

// shortWords are the words of a numbered row (words) in a narrow sidebar.
var shortWords = map[string]string{"waiting for reply": "waiting", "new document": "new", "going to your Claude": "to your Claude"}

// words is what happens next for me on r after its number, which names the
// other person already: "replied", "waiting for reply", "new document". In
// a project's count it still says who: "Emma replied".
func (r row) words() string {
	text, name, after := next(r)
	switch {
	case strings.HasPrefix(r.status, "waiting for "):
		return "waiting for reply"
	case name != "" && name == r.with:
		return strings.TrimSpace(after)
	case name != "":
		return text + name + after
	}
	return lower(text)
}

// lower is s, rapt's words, going on after a number: its first letter small.
func lower(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// second is r's second line, w columns wide: its number, what happens next
// and its age: "Emma #7 · replied · 2m"; in a narrow sidebar its words
// take their short form, "Emma #7 · waiting · 2m", then the name is cut,
// never the number. With no number, what happens next, the other
// person unless it named them, and its age: "Approve draft · Alex · 5m", a
// name in the words cut first, to leave them whole.
func (m *Model) second(r row, w int) string {
	if s, ok := m.transition(r, w); ok {
		return s
	}
	text, name, after := next(r)
	tail := ""
	if a := age(r.at, m.now()); a != "" {
		tail = " · " + a
	}
	if hash(r) != "" {
		words := r.words()
		short := cmp.Or(shortWords[words], words)
		if name != "" && name != r.with { // a project's count: its name goes with the number, so who wrote goes first
			short = strings.TrimSpace(after)
		}
		return numbered(r, w, words+tail, short+tail)
	}
	s := text
	switch who := fit(r.who, 14); {
	case name != "":
		room := w - ansi.StringWidth(text+after+tail)
		s = text + fit(name, max(room, 2)) + after
	case who != "" && text != "":
		s = text + " · " + who
	case who != "":
		s = who
	}
	if s == "" {
		return fit(strings.TrimPrefix(tail, " · "), w)
	}
	if room := w - ansi.StringWidth(tail); ansi.StringWidth(s) > room && room >= 6 {
		return fit(s, room) + tail
	}
	return fit(s+tail, w)
}

// details is r's projects and its latest document's number, for its
// details: "merchant-ui → payments-api · Emma #7".
func details(r row) string {
	d := repos(r)
	if n := hash(r); n != "" {
		d += " · " + r.with + n
	}
	return strings.TrimPrefix(d, " · ")
}

// repos is r's projects for its details: "checkout-web → core-api", the
// project that opened its thread and the one asked, or the one asked.
func repos(r row) string {
	if r.origin != "" && r.origin != r.project {
		return r.origin + " → " + r.project
	}
	return r.project
}

// glyph is r's glyph and its style, r as state has it: a spinner while it
// goes to my agent or my Claude, else its group's: ● what needs me
// (yellow), ○ waiting, ◉ with my agent (green), ✓ closed.
func (m *Model) glyph(r row, g int) (string, ansi.Style) {
	switch {
	case moving(r):
		return string(spin[m.spin%len(spin)]), ansi.Style{}
	case g == gNeeds:
		return "●", yellow
	case g == gAgent:
		return "◉", green
	case g == gClosed:
		return "✓", ansi.Style{}
	}
	return "○", ansi.Style{}
}

// moving reports whether r, as state has it, goes to my agent or my Claude
// now, or waits for my agent to read it: its glyph spins.
func moving(r row) bool {
	return r.status == "connecting" || r.status == "agent to read" || r.status == "to your Claude"
}

// btnW is how wide the selected row's actions button is, " ⋯" at the end
// of its first line: every item leaves it room, so no column moves with
// the selection.
const btnW = 2

// line is what r shows, w columns wide, its one or two lines: a heading
// ("NEEDS YOU (2)", its count yellow while above 0), CLOSED's or Invalid's
// heading, an invalid message, a TEAM row; a thread as its glyph after a
// blank column, then its title, and below them what happens next for me,
// the other person and its age (second). Its title is bold while its
// latest state is new to me (unseen), its second line faint once seen; a
// closed thread seen is faint. sel: r is the selected row, shown reversed,
// its actions button ⋯ last on its first line.
func (m *Model) line(r row, w int, sel bool) []string {
	if strings.IndexByte("-Tp", r.kind) >= 0 {
		return []string{teamLine(r, w)}
	} else if !r.item() {
		l := fit(r.label, w)
		i := strings.LastIndex(l, " (")
		switch {
		case sel:
			return []string{rev.Styled(pad(l, w))}
		case r.kind == 'x':
			return []string{l}
		case r.kind == 'h' && r.seq == gNeeds && i > 0 && !strings.HasPrefix(l[i:], " (0)"):
			return []string{bold.Styled(l[:i+1]) + yellow.Bold().Styled(l[i+1:])}
		}
		return []string{bold.Styled(l)}
	}
	raw := r
	r = m.state(r)
	g := m.group(raw)
	ts, ss := ansi.Style{}, faint
	if m.unseen(r) {
		ts, ss = bold, ansi.Style{}
	} else if g == gClosed {
		ts = faint
	}
	mark, gs := m.glyph(r, g)
	cw, tail := w, ""
	if w >= 4+btnW {
		cw, tail = w-btnW, strings.Repeat(" ", btnW)
	}
	first := pad(" "+fit(r.title, max(cw-3, 1)), max(cw-2, 0))
	sec := pad("   "+m.second(r, max(w-3, 1)), w)
	if sel {
		if tail != "" && r.thread != "" {
			tail = rev.Styled(" ") + slices.Clone(bold).Reverse(true).Styled("⋯")
		}
		return []string{
			rev.Styled(" ") + slices.Clone(gs).Reverse(true).Styled(mark) + slices.Clone(ts).Reverse(true).Styled(first) + tail,
			slices.Clone(ss).Reverse(true).Styled(sec),
		}
	}
	return []string{" " + gs.Styled(mark) + ts.Styled(first) + tail, ss.Styled(sec)}
}

// button reports whether x, on the selected row r's first line, is on its
// actions button ⋯, drawn in a sidebar side columns wide (its last column,
// the gap before the reading screen, and the one before the button count
// too).
func (m *Model) button(r row, x int) bool {
	side := m.side()
	return m.focused && r.item() && r.thread != "" && side-1 >= 4+btnW && x >= side-1-btnW
}

// shortNext is what happens next for a document on its way to my agent,
// waiting for its read, or whose delivery failed, or for one held for me,
// in a narrow sidebar, by status.
var shortNext = map[string]string{"connecting": "Connecting…", "agent to read": "Waiting…", "delivery failed": "Failed · Retry", "held document": "Give held", "held documents": "Give held"}

// transition is r's second line, w columns wide, while its document is on
// its way to my agent, waits for its read, or failed, or one is held for
// me: its words come
// whole, after its number or before the other person, never cut, and its
// age if there is room; a narrower line takes their short form, then the
// number alone before it, then no number. ok is false for any other row.
func (m *Model) transition(r row, w int) (s string, ok bool) {
	short, ok := shortNext[r.status]
	if !ok {
		return "", false
	}
	text, _, _ := next(r)
	join := func(parts ...string) string {
		return strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), " · ")
	}
	a := age(r.at, m.now())
	if n := hash(r); n != "" {
		if ansi.StringWidth("E…"+n+" · "+short) > w { // no room for a name and the number
			if s := strings.TrimSpace(n) + " · " + short; ansi.StringWidth(s) <= w {
				return s, true
			}
			return fit(short, w), true
		}
		return numbered(r, w, join(lower(text), a), lower(text), join(lower(short), a), lower(short)), true
	}
	for _, c := range []string{join(text, r.who, a), join(text, a), text, join(short, a), short} {
		if ansi.StringWidth(c) <= w {
			return c, true
		}
	}
	return fit(short, w), true
}
