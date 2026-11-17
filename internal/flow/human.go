package flow

import (
	"bytes"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// Line is one line of a person's view of a message (docs/design.md §2.4).
// A head is rapt's own words, at column 0; every line of the message's
// text has a lead of at least two spaces, so none can pass for a head.
// Text is printable, one line with no tab.
type Line struct {
	Head bool
	Lead string // before the text; a wrapped line goes on under the text
	Text string
	Cut  bool // a summary: cut to one screen line, never wrapped
}

var (
	qText   = regexp.MustCompile(`^\*\*Q([0-9]+)\.\*\* ?(.*)$`)
	aText   = regexp.MustCompile(`^\*\*A([0-9]+)\.\*\* \[(answered|not_found|by_human|needs_human)\] ?(.*)$`)
	srcText = regexp.MustCompile(`^  Sources: (.+)$`)
)

// status says an answer status in plain words; answered says nothing.
var status = map[string]string{"not_found": "not found", "needs_human": "needs a person", "by_human": "answered by "}

// fixed is the text rapt writes for a section every time, by its heading:
// the requester added no rules, nothing is still open. folds names each on
// the one line that stands for it on a gate.
var (
	fixed = map[string]string{"Rules for the answering agent": "None beyond rapt's mandatory rules.", "Still open": "None."}
	folds = map[string]string{"Rules for the answering agent": "+ rapt's standard rules for the answering agent, none added",
		"Still open": "+ rapt's standard line: nothing is still open"}
)

// section is a "## " section of a body, its heading without "## " ("" for
// the lines before the first), and its lines that are not empty.
type section struct {
	head  string
	lines []string
}

func sections(body string) []section {
	secs := []section{{}}
	for l := range strings.Lines(body) {
		l = strings.TrimSuffix(l, "\n")
		if h, ok := strings.CutPrefix(l, "## "); ok {
			secs = append(secs, section{head: h})
		} else if l != "" {
			secs[len(secs)-1].lines = append(secs[len(secs)-1].lines, l)
		}
	}
	return secs
}

// isFixed reports whether s is all rapt's fixed text.
func (s section) isFixed() bool {
	t, ok := fixed[s.head]
	return ok && len(s.lines) == 1 && s.lines[0] == t
}

// clean is s, a line of a message, as a person's view shows it.
func clean(s string) string { return Tabs(Printable(s)) }

// Brief is a person's short view of m, a valid message: who did what, then
// its questions or answers in plain words, each section otherwise cut to
// its first line, and none of the text rapt writes every time. The exact
// text stays one key away. name gives a handle's display name, printable.
func Brief(m message.Message, name func(string) string) []Line {
	who, secs := name(m.From), sections(m.Body)
	out := []Line{{Head: true, Text: who + map[message.Kind]string{
		message.KindRequest: " asks about " + m.To.Project, message.KindFollowup: " follows up",
		message.KindAnswer: " answered", message.KindNote: " wrote", message.KindClose: " closed the thread"}[m.Kind]}}
	if m.Kind == message.KindRequest && m.Ref.Project != "" {
		out[0].Text += ", for " + m.Ref.Project
	}
	add := func(lead, text string, cut bool) { out = append(out, Line{Lead: lead, Text: clean(text), Cut: cut}) }
	more := func(lines []string) string { return map[bool]string{true: " …"}[len(lines) > 1] }
	switch m.Kind {
	case message.KindRequest, message.KindFollowup:
		for _, l := range secs[0].lines {
			if t, ok := strings.CutPrefix(l, "# "); ok {
				add("  ", t, true)
				break
			}
		}
		out = append(out, Questions(m)...)
		for _, s := range secs[1:] {
			if !s.isFixed() && !strings.EqualFold(s.head, "Questions") && len(s.lines) > 0 {
				add("  ", s.head+": "+s.lines[0]+more(s.lines), true)
			}
		}
	case message.KindAnswer:
		lines := strings.Split(m.Body, "\n")
		for i, l := range lines {
			sm := aText.FindStringSubmatch(l)
			if sm == nil {
				continue
			}
			text, rest := sm[3], lines[i+1:]
			if w, ok := status[sm[2]]; ok {
				if sm[2] == "by_human" {
					w += who
				}
				text = strings.TrimSuffix(w+": "+text, ": ")
			}
			if len(rest) > 0 && strings.HasPrefix(rest[0], "    ") {
				text += " …"
			}
			lead := fmt.Sprintf("  %s. ", sm[1])
			add(lead, text, false)
			for _, r := range rest { // its text goes on indented, blank lines and all
				if src := srcText.FindStringSubmatch(r); src != nil {
					add(strings.Repeat(" ", len(lead)), sources(src[1]), true)
				}
				if r != "" && !strings.HasPrefix(r, "    ") {
					break
				}
			}
		}
	}
	if len(out) == 1 { // a note, a close, or a message with nothing above: its first line
		for _, s := range secs {
			if len(s.lines) > 0 {
				add("  ", s.lines[0]+more(s.lines), false)
				break
			}
		}
	}
	return out
}

// Questions are m's **Q<n>.** lines, as a person reads them.
func Questions(m message.Message) (qs []Line) {
	for l := range strings.Lines(m.Body) {
		if sm := qText.FindStringSubmatch(strings.TrimSuffix(l, "\n")); sm != nil {
			qs = append(qs, Line{Lead: fmt.Sprintf("  %s. ", sm[1]), Text: clean(sm[2])})
		}
	}
	return qs
}

// sources is a Sources line's list kept short: each file's name and lines
// without its commit, the first three, then how many more.
func sources(list string) string {
	var short []string
	all := strings.Split(list, ", ")
	for _, s := range all[:min(3, len(all))] {
		s, _, _ = strings.Cut(s, "@")
		short = append(short, path.Base(s))
	}
	if n := len(all) - len(short); n > 0 {
		short = append(short, fmt.Sprintf("and %d more", n))
	}
	return "sources: " + strings.Join(short, ", ")
}

// Lay lays lines out width columns wide: a head or a cut line on one
// screen line, any other wrapped under its text.
func Lay(lines []Line, width int) []string {
	var out []string
	for _, l := range lines {
		switch {
		case l.Head || l.Cut:
			out = append(out, ansi.Truncate(l.Lead+l.Text, width, "…"))
		default:
			pad := strings.Repeat(" ", ansi.StringWidth(l.Lead))
			for i, s := range strings.Split(ansi.Wrap(l.Text, max(width-len(pad), 10), ""), "\n") {
				out = append(out, map[bool]string{true: l.Lead, false: pad}[i == 0]+s)
			}
		}
	}
	return out
}

// Shown is a line of a person's view of the exact bytes on a gate: line N
// of the file, its marks made plain, or, with N 0, the fold that stands for
// a section of rapt's fixed text.
type Shown struct {
	N    int
	Text string
	Head bool // a title or a section heading
}

// ForPerson is a person's view of data, a message file's exact bytes, and
// m, its message, as a gate shows them: every line of the body that is not
// empty, in order, through Printable, with its markdown marks made plain
// ("## Context" is Context, "**Q3.** " is "3. ", "**A1.** [not_found] "
// is "1. not found: ") and the rest indented; and, as one line, each
// section that is all rapt's fixed text, unless keep keeps a line of it. Of
// the front matter, rapt's own lines, it shows only the kept ones. So every
// byte an agent or a person wrote shows, and none of it can pass for
// rapt's own words: on a gate each line of it follows the gutter. ok is
// false unless data is m's file, byte for byte.
func ForPerson(m message.Message, data []byte, keep func(n int) bool) (lines []Shown, ok bool) {
	if b, err := message.Render(m); err != nil || !bytes.Equal(b, data) {
		return nil, false
	}
	front := data[:len(data)-len(m.Body)]
	off := bytes.Count(front, []byte("\n"))
	for n, l := range strings.Split(string(front), "\n")[:off] {
		if keep(n + 1) {
			lines = append(lines, Shown{N: n + 1, Text: Printable(l)})
		}
	}
	var sec []Shown // a section: its heading, if any, and its lines not empty
	end := func() {
		var text []string
		kept := false
		for _, l := range sec {
			text, kept = append(text, l.Text), kept || keep(l.N)
		}
		if head, ok := strings.CutPrefix(strings.Join(text[:min(1, len(text))], ""), "## "); ok && !kept && (section{head, text[1:]}).isFixed() {
			lines = append(lines, Shown{Text: folds[head]})
			return
		}
		for _, l := range sec {
			lines = append(lines, plain(l, m.From))
		}
	}
	for i, l := range strings.Split(strings.TrimSuffix(m.Body, "\n"), "\n") {
		if strings.HasPrefix(l, "## ") {
			end()
			sec = nil
		}
		if l != "" {
			sec = append(sec, Shown{N: off + i + 1, Text: l})
		}
	}
	end()
	return lines, true
}

// plain is l, a line of the body of a message from who, with its marks
// made plain, through Printable.
func plain(l Shown, who string) Shown {
	t := l.Text
	switch q, a := qText.FindStringSubmatch(t), aText.FindStringSubmatch(t); {
	case strings.HasPrefix(t, "# ") || strings.HasPrefix(t, "## "):
		l.Head, t = true, Printable(t[strings.Index(t, " ")+1:])
	case q != nil:
		t = "  " + q[1] + ". " + Printable(q[2])
	case a != nil:
		w := status[a[2]]
		if a[2] == "by_human" {
			w += who
		}
		t = "  " + a[1] + ". " + strings.TrimSuffix(strings.TrimPrefix(w+": "+Printable(a[3]), ": "), ": ")
	default:
		t = "  " + Printable(t)
	}
	l.Text = strings.TrimRight(t, " ")
	return l
}

// lead is the indent, and the number, a line of a person's view starts
// with.
var lead = regexp.MustCompile(`^ *(?:[0-9]+\. )?`)

// Wrap lays l out w columns wide as Screen lays out a line, after the
// gutter, but wrapped at spaces where it can, each wrapped line after the
// continuation gutter and under the text. A line with a tab is Screen's.
func (l Shown) Wrap(w int) []string {
	screen := func(s string) []string { return strings.Split(strings.TrimSuffix(Screen(s+"\n", w), "\n"), "\n") }
	lead := lead.FindString(l.Text)
	if strings.Contains(l.Text, "\t") {
		return screen(l.Text)
	}
	var out []string
	for i, s := range strings.Split(ansi.Wrap(l.Text[len(lead):], max(w-5-len(lead), 10), ""), "\n") {
		if i == 0 {
			out = append(out, screen(lead+s)...)
			continue
		}
		next := screen(strings.Repeat(" ", len(lead)) + s)
		next[0] = More + strings.TrimPrefix(next[0], Gutter)
		out = append(out, next...)
	}
	return out
}

// PersonNote says, before a gate's person's view, how to read it.
var PersonNote = fmt.Sprintf("As a person reads it: every line an agent or a person wrote follows %q (wrapped: %q), its marks made plain; a + line stands for rapt's fixed text.", Gutter, More)

// Exact is each line of data, through Printable, as a gate shows the exact
// bytes.
func Exact(data []byte) (lines []Shown) {
	for n, l := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		lines = append(lines, Shown{N: n + 1, Text: Printable(l)})
	}
	return lines
}

// QuestionsOf is a person's view of the questions m replies to, if it is an
// answer: of the message it replies to on the hub, valid.
func (f *Flow) QuestionsOf(m message.Message) []Line {
	_, msgs, err := f.Thread(m.Thread)
	for _, x := range msgs {
		if err == nil && m.Kind == message.KindAnswer && x.Err == nil && x.Msg.ID == m.InReplyTo {
			return append([]Line{{Head: true, Text: x.Msg.From + " asked:"}}, Questions(x.Msg)...)
		}
	}
	return nil
}
