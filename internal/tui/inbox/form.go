package inbox

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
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
	on           int    // the focus: 0 my answer, else the on-th button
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
	"  type           your answer; enter starts a new line, a paste keeps its lines",
	"  backspace      delete the last character",
	"  ctrl+s         save this answer",
	"  shift+tab      go to the buttons; tab, shift+tab: the next, the one before",
	"  tab            in your answer: nothing",
	"  enter          on a button: press it",
	"  esc            back to the inbox; nothing is saved"}

// formHint is the line above the form's note: the keys that leave the
// answer.
const formHint = "enter new line · ctrl+s save · shift+tab buttons · esc back"

// bar is the form's buttons; their keys are words, so no letter typed
// presses one. Those that leave the form go last, away from where the
// send screen's [ Send ] comes: a double click never reaches it.
func (fm *form) bar() bar {
	return bar{{"[ Back ]", "back"}, {" ", ""}, {"[ ? keys ]", "keys"}, {" ", ""}, {"[ Editor ]", "editor"}, {" ", ""}, {"[ I don't know ]", "unknown"}, {" ", ""}, {"[ Save ]", "save"}}
}

// lines lays out the question shown, w columns wide: rapt's words bold,
// then, each line after the gutter, the asker's words and the agent's,
// printable, their blanks one space, and my answer last.
func (fm *form) lines(w int) []string {
	n := fm.qs[fm.i]
	head := fmt.Sprintf("%s asks %s: Q%d is left to you.", fm.who, fm.project, n)
	if len(fm.qs) > 1 {
		head = fmt.Sprintf("%s asks %s: Q%d is left to you (%d of %d).", fm.who, fm.project, n, fm.i+1, len(fm.qs))
	}
	quote := func(s string) (out []string) {
		for _, l := range strings.Split(ansi.Wrap(s, max(w-len(flow.Gutter), 10), ""), "\n") {
			out = append(out, flow.Gutter+l)
		}
		return out
	}
	theirs := func(s, none string) []string {
		return quote(cmp.Or(strings.Join(strings.Fields(one(s)), " "), none))
	}
	out := []string{bold.Styled(one(head)), "", one(fmt.Sprintf("Q%d, in %s's words:", n, fm.who))}
	out = append(out, theirs(fm.q[n], "(not found in the request)")...)
	out = append(out, "", faint.Styled("The agent's note to you, its words; it never goes out:"))
	for _, l := range theirs(fm.note[n], "none") {
		out = append(out, faint.Styled(l))
	}
	out = append(out, "", bold.Styled("Your answer:"))
	for _, l := range strings.Split(fm.text, "\n") { // blanks typed show as such
		t := strings.TrimRight(l, " ")
		out = append(out, quote(flow.Printable(t)+l[len(t):])...)
	}
	out[len(out)-1] += map[bool]string{true: "█"}[fm.on == 0] // the cursor, while my answer has the focus
	return out
}

// view is the form, w by h: the key list, or the question, the keys that
// leave the answer, a note and the buttons, the focused one reversed.
func (fm *form) view(w, h int, note string) string {
	lines := fm.lines(w)
	if fm.help {
		lines = formKeys
	}
	if over := len(lines) - (h - 3); over > 0 { // the answer's end stays on screen
		lines = lines[over:]
	}
	lines = append(lines, make([]string, h)...)[:h-3]
	hint, last := faint.Styled(formHint), bold.Styled(fm.bar().focus(fm.on-1))
	if fm.help {
		hint, last = "", bold.Styled("Any key closes this list.")
	}
	out := make([]string, 0, h)
	for _, l := range append(lines, hint, red.Styled(one(note)), last) {
		out = append(out, fit(l, w))
	}
	return strings.Join(out, "\n")
}

// formKey handles key on g's form: a button's word, or a key typed, text
// its text if it has any. Only gateKey gives it one. Enter starts a new
// line, unless a button has the focus: then it presses it.
func (m *Model) formKey(g *gate, key, text string) tea.Cmd {
	fm, keys := g.form, g.form.bar().keys()
	if fm.help { // back to my answer
		fm.help, fm.on = false, 0
		return nil
	}
	switch {
	case key == "enter" && fm.on > 0:
		key = keys[(fm.on-1)%len(keys)]
	case key == "enter":
		key, text = "", "\n"
	case key == "ctrl+s":
		key = "save"
	}
	switch key {
	case "esc", "back":
		m.closeGate("", nil)
		return m.sync()
	case "keys":
		fm.help = true
	case "tab", "shift+tab": // a tab typed or pasted in my answer does nothing
		if d := map[string]int{"tab": 1, "shift+tab": len(keys)}[key]; fm.on > 0 || key == "shift+tab" {
			fm.on = (fm.on + d) % (len(keys) + 1)
		}
	case "editor": // the draft as it is, without what I typed here
		g.mode = 'b'
		return m.edit(g)
	case "backspace":
		if r := []rune(fm.text); len(r) > 0 {
			fm.text, g.note = string(r[:len(r)-1]), ""
		}
	case "save", "unknown":
		h := flow.Human{Text: flow.Typed(fm.text), DontKnow: key == "unknown"}
		switch {
		case h.Text == "" && !h.DontKnow:
			g.note = "Write your answer first, or choose I don't know."
			return nil
		case flow.Printable(h.Text) != h.Text:
			g.note = "Your answer holds characters that do not show as written, marked <U+…> above: delete them."
			return nil
		}
		fm.mine[fm.qs[fm.i]], g.note, fm.on = h, "", 0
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
// holds the agent's note to me and that rapt reads the draft as finished:
// through Flow.Edit, as an edit in my editor, then shows the draft's
// bytes, to send, once the keys typed ahead are gone (mode 'h'). Refused,
// the form shows again at the answer refused, saying why; nothing was
// saved.
func (m *Model) answer(g *gate) tea.Cmd {
	f, dr, fm := g.f, g.out.Msg, g.form
	back := func(n int, note string) tea.Msg {
		b, bf := *g, *fm
		bf.i = max(slices.Index(fm.qs, n), 0)
		bf.text, bf.mine = fm.mine[fm.qs[bf.i]].Text, maps.Clone(fm.mine)
		b.form, b.mode, b.note = &bf, 'q', note
		return result{g: g, next: &b}
	}
	return func() tea.Msg {
		for _, n := range fm.qs {
			one := dr
			one.Body = flow.Fill(dr.Body, map[int]flow.Human{n: fm.mine[n]})
			if err := f.NoteIn(one); errors.Is(err, flow.ErrPending) {
				return back(n, "That is the agent's note to you, which never goes out: write your own answer.")
			} else if err != nil {
				return back(n, err.Error())
			}
		}
		filled := dr
		filled.Body = flow.Fill(dr.Body, fm.mine)
		b, err := message.Render(filled)
		if err == nil {
			err = f.Unfinished(filled)
		}
		if errors.Is(err, flow.ErrPending) {
			return back(leftover(filled))
		}
		if err == nil {
			filled, err = f.Edit(dr, b)
		}
		if err != nil {
			return back(0, err.Error())
		}
		next := &gate{f: f, unlock: g.unlock, mode: 'h'}
		return result{g: g, next: next, err: sentence(filled, next.show(filled))}
	}
}

// leftover is what rapt still reads as not finished in filled, my draft
// answer with the form's answers in it, which the form can't change: the
// question to show again, if one, and why, in plain words.
func leftover(filled message.Message) (n int, why string) {
	left, _ := flow.Left(filled)
	const fix = ": write your answer another way, or choose Editor to fix the draft in your editor."
	switch {
	case len(left) > 0:
		return left[0], fmt.Sprintf("rapt still reads Q%d as not answered", left[0]) + fix
	case flow.Pending(filled) != nil:
		return 0, "a TODO(rapt) mark is left in the draft" + fix
	}
	return 0, "the draft holds the agent's note to you elsewhere" + fix
}
