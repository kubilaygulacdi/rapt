package inbox

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// pane is a thread's view at one width: the reading view, each message's
// full text as markdown (markdown), or, with full, their exact text as
// 'rapt show --full' shows it: each message checked, its body after the
// gutter through flow.Printable. My draft the row is about, not sent yet,
// comes last. An earlier message folded is its title alone (fold.go). It is
// laid out a message, or a line of a body, at a time, only as far as it is
// shown.
type pane struct {
	w     int
	room  int // how wide its first lines, what happens next, may be: a wide screen's, past w
	full  bool
	head  string // what happens next, for me, in plain words
	name  func(string) string
	refs  *flow.Numbers // the messages' numbers
	me    string        // my handle: mine say You
	lines []string
	fold  *folds     // what it was laid out for: nil, a preview
	gen   int        // fold.gen then
	keep  int        // how many earlier titles it shows (recent)
	msgs  []item     // not laid out yet
	all   []flow.Msg // the thread's messages, for what each replies to
	rest  string     // the part of a body not laid out yet
	src   int        // the line of its text rest starts at
	spots []spot     // where each heading and each line of a text starts, in order
	draft *message.Message
	// mine is the SHA-256 of message.Render of my draft the pane shows
	// last, when it has one and its lines show every character of its
	// body (whole): its last line on screen is a read approve's popup
	// counts (Model.reads).
	mine  [32]byte
	whole bool
	heads []head // the headings laid out, in order
	tight bool   // the last line is a title: the next one goes right under it
}

// find is the line of the heading key, laying the pane out as far as it
// must; ok false if it has none.
func (p *pane) find(key string) (line int, ok bool) {
	for {
		if i := slices.IndexFunc(p.heads, func(h head) bool { return h.key == key }); i >= 0 {
			return p.heads[i].line, true
		} else if p.done() {
			return 0, false
		}
		p.fill(len(p.lines) + 64)
	}
}

// done reports whether p is laid out to its end.
func (p *pane) done() bool { return p.rest == "" && len(p.msgs) == 0 && p.draft == nil }

// newPane is the pane of r's thread in s: its top line head, what happens
// next for me (its row's status in full), then, faint, its projects and its
// latest document's number (details); snapshot.earlier, if any, is the line
// under them on what my other threads to the project already got. its are
// the thread's messages as they show, the older titles as their count but
// for the last keep, or, with all, those too. draft, if not nil, is my
// draft r is about.
func newPane(s snapshot, r row, its []item, keep int, all bool, draft *message.Message, w, room int, full bool, next string) *pane {
	t, earlier := s.states[r.thread], s.earlier[r.thread]
	n, marked, shown := older(its, keep, all)
	p := &pane{w: w, room: room, full: full, head: next, name: s.name, refs: s.numbers, me: s.me, keep: keep, msgs: shown, all: s.views[r.thread], draft: draft}
	if draft != nil {
		b, err := message.Render(*draft)
		p.mine, p.whole = sha256.Sum256(b), err == nil && shows(draft.Body, w, full)
	}
	switch {
	case !full:
		p.lines = append(p.lines, fit(bold.Styled(next), room), faint.Styled(fit(details(r), room)))
		if earlier != "" {
			p.lines = append(p.lines, faint.Styled(fit(one(earlier), room)))
		}
	case len(t.Messages) > 0:
		verb := map[bool]string{true: "wrote to", false: "asked"}[t.Messages[0].Kind == message.KindDocument]
		p.lines = append(p.lines, fmt.Sprintf("%s  %s  %s %s %s", cmp.Or(p.refs.Ref(r.num), t.ID), t.State, t.Messages[0].From, verb, t.Messages[0].To.Project))
		for q := 1; q <= t.Asked; q++ {
			p.lines = append(p.lines, fmt.Sprintf("  Q%d  %s", q, cmp.Or(string(t.Status[q]), "not answered yet")))
		}
	}
	if n > 0 {
		noun := "document"
		if slices.ContainsFunc(its, func(it item) bool { return it.fold && (it.Err != nil || it.Msg.Msg.Kind != message.KindDocument) }) {
			noun = "message" // a note too
		}
		p.gap()
		p.startsHere(head{key: moreKey, fold: true})
		p.lines, p.tight = append(p.lines, more(n, noun, marked, all, w)), true
	}
	return p
}

// startsHere notes that the next line is h's.
func (p *pane) startsHere(h head) {
	h.line = len(p.lines)
	p.heads = append(p.heads, h)
	p.spots = append(p.spots, spot{h.line, h.key, -1, 1})
}

// docW is the widest a document is laid out: longer lines are hard to
// follow. Its exact text (f) takes the whole screen.
const docW = 92

// margin is the empty columns on each side of a document's text in a pane w
// columns wide.
func margin(w int) int {
	switch {
	case w >= 60:
		return 2
	case w >= 40:
		return 1
	}
	return 0
}

// body adds text, the last heading's, laid out for reading.
func (p *pane) body(text string) {
	in := margin(p.w)
	if in > 0 { // a small box has no line to spare
		p.lines = append(p.lines, "")
	}
	g := typeset(tabbed(text), p.w-2*in)
	key := p.heads[len(p.heads)-1].key
	for i, l := range g.out {
		if i == 0 || g.from[i] != g.from[i-1] {
			p.spots = append(p.spots, spot{len(p.lines), key, g.from[i], 0})
		}
		p.spots[len(p.spots)-1].n++
		if l != "" {
			l = strings.Repeat(" ", in) + l
		}
		p.lines = append(p.lines, l)
	}
}

// tabbed is text as the reading screen lays it out: printable, each line's
// tabs from its own start.
func tabbed(text string) string {
	ls := strings.Split(flow.Printable(text), "\n")
	for i, l := range ls {
		ls[i] = flow.Tabs(l)
	}
	return strings.Join(ls, "\n")
}

// spot is where line src of the text under the heading key starts in the
// pane, and how many lines it takes; src -1 is the heading itself.
type spot struct {
	line   int
	key    string
	src, n int
}

// place is a line of a pane whatever its width: the k-th of the n lines
// that line src of the text under the heading key took.
type place struct {
	key       string
	src, k, n int
}

// placeOf is the place of line, laid out already or not; ok false above the
// first heading.
func (p *pane) placeOf(line int) (pl place, ok bool) {
	p.fill(line + 1)
	for i := len(p.spots) - 1; i >= 0; i-- {
		if s := p.spots[i]; s.line <= line {
			return place{s.key, s.src, line - s.line, s.n}, true
		}
	}
	return place{}, false
}

// lineOf is the line of pl in p, laid out as far as it must: a line past
// the n of its source line, a blank one, stays as far past them. A source
// line with no line of its own at this width, as a stacked table's names,
// is where the next one with some starts.
func (p *pane) lineOf(pl place) (line int, ok bool) {
	for i := 0; ; {
		for ; i < len(p.spots); i++ {
			if s := p.spots[i]; s.key != pl.key || s.src < pl.src {
				continue
			} else if s.src > pl.src {
				return s.line, true
			} else if pl.k < pl.n {
				return s.line + pl.k*s.n/pl.n, true
			} else {
				return s.line + s.n + pl.k - pl.n, true
			}
		}
		if p.done() {
			return p.find(pl.key)
		}
		p.fill(len(p.lines) + 64)
	}
}

// far says how far down p its first last lines go: "42%". While p is not
// laid out to its end it guesses the rest from its size: "~42%".
func (p *pane) far(last int) string {
	if p.done() {
		return fmt.Sprintf("%d%%", last*100/max(len(p.lines), 1))
	}
	left := len(p.rest)
	for _, it := range p.msgs {
		if it.open {
			left += len(it.Msg.Msg.Body)
		}
	}
	if p.draft != nil {
		left += len(p.draft.Body)
	}
	return fmt.Sprintf("~%d%%", last*100/(len(p.lines)+left/max(p.w/2, 1)+1)) // never 100%
}

// gap puts a blank line before what comes next in the reading view, but
// under a title or another blank line.
func (p *pane) gap() {
	if n := len(p.lines); !p.full && !p.tight && (n == 0 || p.lines[n-1] != "") {
		p.lines = append(p.lines, "")
	}
	p.tight = false
}

// fill lays out the pane until it has n lines or ends.
func (p *pane) fill(n int) {
	for len(p.lines) < n && (p.rest != "" || len(p.msgs) > 0 || p.draft != nil) {
		if p.rest != "" {
			line, rest, _ := strings.Cut(p.rest, "\n")
			p.rest = rest
			ls := strings.Split(strings.TrimSuffix(flow.Screen(flow.Printable(line+"\n"), p.w), "\n"), "\n")
			p.spots = append(p.spots, spot{len(p.lines), p.heads[len(p.heads)-1].key, p.src, len(ls)})
			p.src++
			p.lines = append(p.lines, ls...)
			continue
		}
		if len(p.msgs) == 0 { // my draft, last
			d := *p.draft
			p.draft, p.tight = nil, false
			p.gap()
			p.startsHere(draftHead)
			if p.full {
				p.lines = append(p.lines, "== your draft, not sent", string(d.Kind))
				p.rest, p.src = d.Body, 0
				continue
			}
			p.lines = append(p.lines, p.rule("── ", "", "draft · Your "+what(d, p.all)+", not sent yet · "+when(d)))
			p.body(d.Body)
			continue
		}
		x := p.msgs[0]
		p.msgs = p.msgs[1:]
		if p.tight = p.tight && x.fold; !p.tight { // titles go one under the other
			p.gap()
		}
		n, hash, lead := p.refs.Of(x.Path), p.hash(x.Msg), "── "
		p.startsHere(p.headOf(x))
		if p.tight = !x.open; p.tight {
			p.lines = append(p.lines, p.folded(x))
			continue
		}
		held := "" // an earlier one says so until it is given; the latest is new enough by itself (holding)
		if x.fold && x.mark == heldMark {
			held = " · " + heldMark
		}
		mark := "" // an exact text's or an invalid message's heading that folds
		if x.fold {
			lead, mark = "▾ ", "▾ "
		}
		switch {
		case p.full && x.Err != nil:
			p.lines = append(p.lines, mark+"== "+one(x.Path), "INVALID, never acted on: "+one(x.Err.Error()))
		case p.full:
			p.lines = append(p.lines, mark+"== "+cmp.Or(p.refs.Ref(n), x.Msg.Msg.Kind.A()), fmt.Sprintf("valid, signed by %s: %s", x.Msg.Msg.From, x.Msg.Msg.Kind))
			p.rest, p.src = x.Msg.Msg.Body, 0
		case x.Err != nil:
			p.lines = append(p.lines, bold.Styled(mark+hash+"INVALID, never acted on"), fit("  "+one(x.Err.Error()), p.w), fit("  "+one(x.Path), p.w))
		default:
			text := hash + p.who(x.Msg.Msg) + " · " + what(x.Msg.Msg, p.all) + " · " + when(x.Msg.Msg)
			p.lines = append(p.lines, p.rule(lead, held, text))
			p.body(x.Msg.Msg.Body)
		}
	}
}

// shows reports whether the reading screen, w columns wide, shows every
// character of body that is not one of markdown's plain marks: as
// markdown (layout), or with full as its exact text, each line wrapped
// after the gutter, never cut (cols).
func shows(body string, w int, full bool) bool {
	if full {
		for _, l := range strings.Split(flow.Screen(flow.Printable(body), w), "\n") {
			if cols(l) > w {
				return false
			}
		}
		return true
	}
	_, hides := layout(tabbed(body), w-2*margin(w))
	return !hides
}

// rule is a message's heading line in the reading view, w columns wide:
// "── #7 · Emma · document · 3 Dec 10:04 ─────", its text, rapt's words
// and a name, in bold; mine say You, and a note or a close has no number.
// Its lead is "▾ " instead for one that folds; its mark, if any, comes after.
func (p *pane) rule(lead, mark, text string) string {
	lw := ansi.StringWidth(lead + mark)
	text = fit(one(text), max(p.w-lw-1, 1))
	st := faint
	if lead != "── " {
		st = bold // it can be clicked
	}
	return st.Styled(lead) + bold.Styled(text) + asks(mark) + faint.Styled(" "+strings.Repeat("─", max(p.w-lw-1-ansi.StringWidth(text), 0)))
}

// what is what x, a message of the thread msgs, is, in plain words.
func what(x message.Message, msgs []flow.Msg) string {
	var valid []message.Message
	for _, m := range msgs {
		if m.Err == nil {
			valid = append(valid, m.Msg)
		}
	}
	if _, ok := flow.Corrects(x, valid); ok && x.Kind == message.KindAnswer {
		return "corrected answer"
	}
	return cmp.Or(map[message.Kind]string{message.KindFollowup: "follow-up", message.KindClose: "closing note"}[x.Kind], string(x.Kind))
}

// when is when x was written, in local time: "3 Dec 10:04".
func when(x message.Message) string { return x.Created.Local().Format("2 Jan 15:04") }

// fullText switches the selected thread between a person's view of its
// messages and their exact text, the f key. It stays at the message at the
// top of the screen; what is folded stays so.
func (m *Model) fullText() {
	r := m.selected()
	if r.thread == "" {
		return
	}
	m.anchor = anchor{}
	for _, h := range m.pane(r, m.paneW()).heads {
		if m.scroll > 0 && h.line <= m.scroll {
			m.anchor = anchor{thread: r.thread, key: h.key, at: -1}
		}
	}
	m.full = map[bool]string{false: r.thread}[m.full == r.thread]
	m.scroll = 0
}

// setZoom shows the reading screen alone in the whole box, or beside the
// rows again, the z key: in rapt ui over the panes too (Full). The text at
// the top of the screen stays there, and an open or a title not scrolled
// since is found again as at first. What was read at the other width
// counts no more, as after a resize (SetSize).
func (m *Model) setZoom(on bool) {
	if m.zoom == on {
		return
	}
	r := m.selected()
	if a := m.anchor; a.thread != "" && a.thread == r.thread && (a.at < 0 || a.at == m.scroll) {
		m.anchor.at = -1
	} else if m.anchor = (anchor{}); r.thread != "" && m.scroll > 0 {
		if pl, ok := m.pane(r, m.paneW()).placeOf(m.scroll); ok {
			m.anchor = anchor{thread: r.thread, key: pl.key, at: -1, place: pl}
		}
	}
	m.zoom, m.reads = on, nil
}

// lay is flow.Lay with each head, rapt's own words, in bold.
func lay(lines []flow.Line, w int) (out []string) {
	for _, l := range lines {
		s := flow.Lay([]flow.Line{l}, w)
		if l.Head {
			s[0] = bold.Styled(s[0])
		}
		out = append(out, s...)
	}
	return out
}
