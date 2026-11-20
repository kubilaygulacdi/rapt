package inbox

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// pane is a thread's view at one width: a person's view of its messages
// (flow.Brief), or, with full, their exact text as 'rapt show --full'
// shows it: each message checked, its body after the gutter through
// flow.Printable. It is laid out a message, or a line of a body, at a time,
// only as far as it is shown.
type pane struct {
	w     int
	full  bool
	name  func(string) string
	lines []string
	msgs  []flow.Msg // not laid out yet
	all   []flow.Msg // the thread's messages, for what each replies to
	rest  string     // the part of a body not laid out yet
}

// states says a thread's state in plain words.
var states = map[message.State]string{message.StateOpen: "waiting for an answer", message.StatePartly: "partly answered",
	message.StateAnswered: "answered", message.StateClosed: "closed"}

// earlier, if not "", is the line under the head on what my other threads
// to the project already got (snapshot.earlier).
func newPane(t message.Thread, msgs []flow.Msg, w int, full bool, name func(string) string, earlier string) *pane {
	p := &pane{w: w, full: full, name: name, msgs: msgs, all: msgs}
	switch {
	case len(t.Messages) == 0:
	case !full:
		p.lines = append(p.lines, bold.Styled(fit(fmt.Sprintf("%s · %s", t.ID, states[t.State]), w)))
		if earlier != "" {
			p.lines = append(p.lines, faint.Styled(fit(one(earlier), w)))
		}
	default:
		p.lines = append(p.lines, fmt.Sprintf("%s  %s  %s asked %s", t.ID, t.State, t.Messages[0].From, t.Messages[0].To.Project))
		for q := 1; q <= t.Asked; q++ {
			p.lines = append(p.lines, fmt.Sprintf("  Q%d  %s", q, cmp.Or(string(t.Status[q]), "not answered yet")))
		}
	}
	return p
}

// fill lays out the pane until it has n lines or ends.
func (p *pane) fill(n int) {
	for len(p.lines) < n && (p.rest != "" || len(p.msgs) > 0) {
		if p.rest != "" {
			line, rest, _ := strings.Cut(p.rest, "\n")
			p.rest = rest
			p.lines = append(p.lines, strings.Split(strings.TrimSuffix(flow.Screen(flow.Printable(line+"\n"), p.w), "\n"), "\n")...)
			continue
		}
		x := p.msgs[0]
		switch p.msgs = p.msgs[1:]; {
		case p.full && x.Err != nil:
			p.lines = append(p.lines, "== "+one(x.Path), "INVALID, never acted on: "+one(x.Err.Error()))
		case p.full:
			p.lines = append(p.lines, "== "+one(x.Path), fmt.Sprintf("valid, signed by %s: %s %d", x.Msg.From, x.Msg.Kind, x.Msg.Seq))
			p.rest = x.Msg.Body
		case x.Err != nil:
			p.lines = append(p.lines, "", bold.Styled("INVALID, never acted on"), fit("  "+one(x.Err.Error()), p.w), fit("  "+one(x.Path), p.w))
		default:
			_, asked := flow.About(x.Msg, p.all)
			p.lines = append(append(p.lines, ""), lay(flow.Brief(x.Msg, asked, p.name), p.w)...)
		}
	}
}

// fullText switches the selected thread between a person's view of its
// messages and their exact text, the [ Full text ] button.
func (m *Model) fullText() {
	if r := m.selected(); r.thread != "" && m.agentOf(r) == nil {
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
