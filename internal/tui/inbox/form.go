package inbox

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// form is a gate's answer form (mode 'q'): the questions of my draft
// answer left to me (flow.Needs), one at a time, each with who asked it,
// the question in their words and the agent's note to me, framed as the
// agent's. What I type is my answer; [ I don't know ] makes it not found,
// still open. Once each is saved, the answers go into the draft as
// 'rapt approve --edit' takes an edit (flow.Fill, then Flow.Edit), and
// the gate shows the draft's bytes, to send. Nothing is saved before.
type form struct {
	who, project string
	qs           []int
	q, note      map[int]string
	i            int // the question shown
	mine         map[int]flow.Human
	text         string // typed for qs[i]
	btn          int    // the focused button
	help         bool   // the key list shows
}

// newForm is the form of dr, my draft answer, for left, its questions left
// to me.
func newForm(f *flow.Flow, dr message.Message, left []int) *form {
	req, asked := f.About(dr)
	q, note := flow.Asks(asked, dr)
	return &form{who: f.Name(req.From), project: req.To.Project, qs: left, q: q, note: note, mine: map[int]flow.Human{}}
}

// formKeys is the form's key list, its [ ? keys ] button.
var formKeys = []string{bold.Styled("Keys on this screen"),
	"  type           your answer; a paste keeps its lines",
	"  backspace      delete the last character",
	"  enter          press the button shown reversed",
	"  tab            go to the next button",
	"  esc            back to the inbox; nothing is saved"}

// bar is the form's buttons; their keys are words, so no letter typed
// presses one.
func (fm *form) bar() bar {
	return bar{{"[ Save ]", "save"}, {" ", ""}, {"[ I don't know ]", "unknown"}, {" ", ""}, {"[ Back ]", "back"}, {" ", ""}, {"[ ? keys ]", "keys"}}
}

// lines lays out the question shown, w columns wide: rapt's words bold,
// the asker's and the agent's after a gutter, printable, my answer last.
func (fm *form) lines(w int) []string {
	n := fm.qs[fm.i]
	head := fmt.Sprintf("%s asks %s: Q%d is left to you.", fm.who, fm.project, n)
	if len(fm.qs) > 1 {
		head = fmt.Sprintf("%s asks %s: Q%d is left to you (%d of %d).", fm.who, fm.project, n, fm.i+1, len(fm.qs))
	}
	wrap := func(s string) []string {
		return strings.Split(ansi.Wrap("  "+s, w, ""), "\n")
	}
	out := []string{bold.Styled(one(head)), "", one(fmt.Sprintf("Q%d, in %s's words:", n, fm.who))}
	out = append(out, wrap(one(cmp.Or(strings.TrimSpace(fm.q[n]), "(not found in the request)")))...)
	out = append(out, "", faint.Styled("The agent's note to you, its words; it never goes out:"))
	for _, l := range wrap(one(cmp.Or(strings.TrimSpace(fm.note[n]), "none"))) {
		out = append(out, faint.Styled(l))
	}
	out = append(out, "", bold.Styled("Your answer:"))
	for _, l := range strings.Split(fm.text, "\n") { // blanks typed show as such
		t := strings.TrimRight(l, " ")
		out = append(out, wrap(flow.Printable(t)+l[len(t):])...)
	}
	out[len(out)-1] += "█"
	return out
}

// view is the form, w by h: the key list, or the question, a note and the
// buttons, the focused one reversed.
func (fm *form) view(w, h int, note string) string {
	lines := fm.lines(w)
	if fm.help {
		lines = formKeys
	}
	if over := len(lines) - (h - 2); over > 0 { // the answer's end stays on screen
		lines = lines[over:]
	}
	lines = append(lines, make([]string, h)...)[:h-2]
	last := bold.Styled(fm.bar().focus(fm.btn))
	if fm.help {
		last = bold.Styled("Any key closes this list.")
	}
	out := make([]string, 0, h)
	for _, l := range append(lines, red.Styled(one(note)), last) {
		out = append(out, fit(l, w))
	}
	return strings.Join(out, "\n")
}

// formKey handles key on g's form: a button's word, or a key typed, text
// its text if it has any. Only gateKey gives it one.
func (m *Model) formKey(g *gate, key, text string) tea.Cmd {
	fm := g.form
	if fm.help {
		fm.help = false
		return nil
	}
	if key == "enter" {
		key = fm.bar().keys()[fm.btn%len(fm.bar().keys())]
	}
	switch key {
	case "esc", "back":
		m.closeGate("", nil)
		return m.sync()
	case "keys":
		fm.help = true
	case "tab":
		fm.btn = (fm.btn + 1) % len(fm.bar().keys())
	case "backspace":
		if r := []rune(fm.text); len(r) > 0 {
			fm.text, g.note = string(r[:len(r)-1]), ""
		}
	case "save", "unknown":
		h := flow.Human{Text: flow.Typed(fm.text), DontKnow: key == "unknown"}
		if h.Text == "" && !h.DontKnow {
			g.note = "Write your answer first, or choose I don't know."
			return nil
		}
		fm.mine[fm.qs[fm.i]], g.note, fm.btn = h, "", 0
		if fm.i++; fm.i < len(fm.qs) {
			fm.text = fm.mine[fm.qs[fm.i]].Text
			return nil
		}
		fm.i, g.mode = len(fm.qs)-1, 'b'
		return m.answer(g)
	default:
		if text != "" {
			g.note = fm.add(text)
		}
	}
	return nil
}

// add adds s, typed or pasted, to the answer, its line ends LF, up to
// maxAnswer bytes; past them it adds nothing and says so.
func (fm *form) add(s string) (note string) {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
	if len(fm.text)+len(s) > maxAnswer {
		return fmt.Sprintf("Not added: an answer here holds at most %d bytes.", maxAnswer)
	}
	fm.text += s
	return ""
}

// maxAnswer is the most an answer typed in the form holds, in bytes.
const maxAnswer = 8 << 10

// answer puts g's form's answers into its draft, after a check that none
// holds the agent's note to me: through Flow.Edit, as an edit in my
// editor, then shows the draft's bytes, to send. Refused, the form shows
// again at the answer refused, saying why; nothing was saved.
func (m *Model) answer(g *gate) tea.Cmd {
	f, dr, fm := g.f, g.out.Msg, g.form
	back := func(i int, err error, pending string) tea.Msg {
		b, bf := *g, *fm
		bf.i, bf.text, bf.mine = i, fm.mine[fm.qs[i]].Text, maps.Clone(fm.mine)
		b.form, b.mode, b.note = &bf, 'q', err.Error()
		if errors.Is(err, flow.ErrPending) {
			b.note = pending
		}
		return result{g: g, next: &b}
	}
	return func() tea.Msg {
		for i, n := range fm.qs {
			one := dr
			one.Body = flow.Fill(dr.Body, map[int]flow.Human{n: fm.mine[n]})
			if err := f.NoteIn(one); err != nil {
				return back(i, err, "That is the agent's note to you, which never goes out: write your own answer.")
			}
		}
		filled := dr
		filled.Body = flow.Fill(dr.Body, fm.mine)
		b, err := message.Render(filled)
		if err == nil {
			err = f.Unfinished(filled)
		}
		if err == nil {
			filled, err = f.Edit(dr, b)
		}
		if err != nil {
			return back(0, err, "rapt reads your answers as not finished (a TODO(rapt) mark?): write them another way.")
		}
		next := &gate{f: f, unlock: g.unlock}
		return result{g: g, next: next, err: sentence(filled, next.show(filled))}
	}
}
