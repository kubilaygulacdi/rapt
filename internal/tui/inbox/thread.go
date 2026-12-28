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
func newPane(s snapshot, r row, its []item, keep int, all bool, draft *message.Message, w int, full bool, next string) *pane {
	t, earlier := s.states[r.thread], s.earlier[r.thread]
	n, marked, shown := older(its, keep, all)
	p := &pane{w: w, full: full, head: next, name: s.name, refs: s.numbers, me: s.me, keep: keep, msgs: shown, all: s.views[r.thread], draft: draft}
	if draft != nil {
		b, err := message.Render(*draft)
		p.mine, p.whole = sha256.Sum256(b), err == nil && shows(draft.Body, w, full)
	}
	switch {
	case !full:
		p.lines = append(p.lines, fit(bold.Styled(next), w), faint.Styled(fit(details(r), w)))
		if earlier != "" {
			p.lines = append(p.lines, faint.Styled(fit(one(earlier), w)))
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
			p.lines = append(p.lines, strings.Split(strings.TrimSuffix(flow.Screen(flow.Printable(line+"\n"), p.w), "\n"), "\n")...)
			continue
		}
		if len(p.msgs) == 0 { // my draft, last
			d := *p.draft
			p.draft, p.tight = nil, false
			p.gap()
			p.startsHere(draftHead)
			if p.full {
				p.lines = append(p.lines, "== your draft, not sent", string(d.Kind))
				p.rest = d.Body
				continue
			}
			p.lines = append(append(p.lines, p.rule("── ", "", "draft · Your "+what(d, p.all)+", not sent yet · "+when(d))), markdown(flow.Tabs(flow.Printable(d.Body)), p.w)...)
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
			p.rest = x.Msg.Msg.Body
		case x.Err != nil:
			p.lines = append(p.lines, bold.Styled(mark+hash+"INVALID, never acted on"), fit("  "+one(x.Err.Error()), p.w), fit("  "+one(x.Path), p.w))
		default:
			text := hash + p.who(x.Msg.Msg) + " · " + what(x.Msg.Msg, p.all) + " · " + when(x.Msg.Msg)
			p.lines = append(append(p.lines, p.rule(lead, held, text)), markdown(flow.Tabs(flow.Printable(x.Msg.Msg.Body)), p.w)...)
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
	_, hides := layout(flow.Tabs(flow.Printable(body)), w)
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
			m.anchor = anchor{r.thread, h.key, 0, -1}
		}
	}
	m.full = map[bool]string{false: r.thread}[m.full == r.thread]
	m.scroll = 0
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
