package inbox

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// pane is a thread's view at one width: the reading view, each message's
// full text as markdown (markdown), or, with full, their exact text as
// 'rapt show --full' shows it: each message checked, its body after the
// gutter through flow.Printable. My draft the row is about, not sent yet,
// comes last. It is laid out a message, or a line of a body, at a time,
// only as far as it is shown.
type pane struct {
	w     int
	full  bool
	head  string // what happens next, for me, in plain words
	name  func(string) string
	refs  *flow.Numbers // the messages' numbers
	me    string        // my handle: mine say You
	lines []string
	msgs  []flow.Msg // not laid out yet
	all   []flow.Msg // the thread's messages, for what each replies to
	rest  string     // the part of a body not laid out yet
	draft *message.Message
	// mine is the SHA-256 of message.Render of my draft the pane shows
	// last, when it has one and its lines show every character of its
	// body (whole): its last line on screen is a read approve's popup
	// counts (Model.reads).
	mine  [32]byte
	whole bool
	// starts is, by seq, the first line of each message laid out: its
	// heading, where opening the thread at its first unread message
	// starts (find).
	starts map[int]int
}

// find is the first line of the message at seq, laying the pane out as
// far as it must; ok false if the thread has none.
func (p *pane) find(seq int) (line int, ok bool) {
	for {
		if l, ok := p.starts[seq]; ok {
			return l, true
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
// under them on what my other threads to the project already got. draft, if
// not nil, is my draft r is about.
func newPane(s snapshot, r row, draft *message.Message, w int, full bool, head string) *pane {
	t, msgs, earlier := s.states[r.thread], s.views[r.thread], s.earlier[r.thread]
	p := &pane{w: w, full: full, head: head, name: s.name, refs: s.numbers, me: s.me, msgs: msgs, all: msgs, draft: draft, starts: map[int]int{}}
	if draft != nil {
		b, err := message.Render(*draft)
		p.mine, p.whole = sha256.Sum256(b), err == nil && shows(draft.Body, w, full)
	}
	switch {
	case !full:
		p.lines = append(p.lines, fit(bold.Styled(head), w), faint.Styled(fit(details(r), w)))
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
	return p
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
			p.draft = nil
			if p.full {
				p.lines = append(p.lines, "== your draft, not sent", string(d.Kind))
				p.rest = d.Body
				continue
			}
			p.lines = append(append(p.lines, "", p.rule("draft · Your "+what(d, p.all)+", not sent yet · "+when(d))), markdown(flow.Tabs(flow.Printable(d.Body)), p.w)...)
			continue
		}
		x := p.msgs[0]
		if x.Err == nil {
			p.starts[x.Msg.Seq] = len(p.lines) + map[bool]int{false: 1}[p.full] // the heading, after a blank line
		}
		n := p.refs.Of(x.Path)
		hash := map[bool]string{true: fmt.Sprintf("#%d · ", n.N)}[n.N > 0]
		switch p.msgs = p.msgs[1:]; {
		case p.full && x.Err != nil:
			p.lines = append(p.lines, "== "+one(x.Path), "INVALID, never acted on: "+one(x.Err.Error()))
		case p.full:
			p.lines = append(p.lines, "== "+cmp.Or(p.refs.Ref(n), x.Msg.Kind.A()), fmt.Sprintf("valid, signed by %s: %s", x.Msg.From, x.Msg.Kind))
			p.rest = x.Msg.Body
		case x.Err != nil:
			p.lines = append(p.lines, "", bold.Styled(hash+"INVALID, never acted on"), fit("  "+one(x.Err.Error()), p.w), fit("  "+one(x.Path), p.w))
		default:
			head := hash + map[bool]string{true: "You", false: p.name(x.Msg.From)}[x.Msg.From == p.me] + " · " + what(x.Msg, p.all) + " · " + when(x.Msg)
			p.lines = append(append(p.lines, "", p.rule(head)), markdown(flow.Tabs(flow.Printable(x.Msg.Body)), p.w)...)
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
func (p *pane) rule(text string) string {
	text = fit(one(text), max(p.w-4, 1))
	return faint.Styled("── ") + bold.Styled(text) + faint.Styled(" "+strings.Repeat("─", max(p.w-4-ansi.StringWidth(text), 0)))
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
// messages and their exact text, the [ Full text ] button.
func (m *Model) fullText() {
	if r := m.selected(); r.thread != "" {
		m.full = map[bool]string{false: r.thread}[m.full == r.thread]
		m.scroll = 0
	}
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
