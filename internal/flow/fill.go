package flow

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// noteRe finds the agent's note on a needs_human answer, the TODO(rapt)
// line AnswerBody writes for it.
var noteRe = regexp.MustCompile(`(?m)^TODO\(rapt\) A([0-9]+): the agent's note: (.*)$`)

// Human is a person's answer to a [needs_human] question: Text, or that
// they don't know, with Text if they wrote any.
type Human struct {
	Text     string
	DontKnow bool
}

// open is the number of l's answer if l is an **A<n>.** line the human
// must still write, as Left counts it: one Fill fills.
func open(l string) (int, bool) {
	sm := statusRe.FindStringSubmatch(l)
	if sm == nil || !toWrite(sm) {
		return 0, false
	}
	n, err := strconv.Atoi(sm[1])
	return n, err == nil
}

// Needs is the numbers, in body order, of m's answers a person must still
// write if m is an answer: the **A<n>.** lines Left counts, which Fill
// fills. A TODO(rapt) mark Left counts on a line of its own Fill removes;
// any other mark stays for 'rapt approve --edit'.
func Needs(m message.Message) (left []int) {
	if m.Kind != message.KindAnswer {
		return nil
	}
	for l := range strings.SplitSeq(m.Body, "\n") {
		if n, ok := open(l); ok && !slices.Contains(left, n) {
			left = append(left, n)
		}
	}
	return left
}

// notFoundRe is an **A<n>.** line the agent answered [not_found].
var notFoundRe = regexp.MustCompile(`^\*\*A([0-9]+)\.\*\* \[not_found\]`)

// Unanswered is, in body order, every answer of m, an answer, a person
// could still write: those they must (Needs), and those the agent found
// nothing for ([not_found]), which they may know.
func Unanswered(m message.Message) (left []int) {
	if m.Kind != message.KindAnswer {
		return nil
	}
	for l := range strings.SplitSeq(m.Body, "\n") {
		n, ok := open(l)
		if sm := notFoundRe.FindStringSubmatch(l); sm != nil {
			n, _ = strconv.Atoi(sm[1])
			ok = true
		}
		if ok && !slices.Contains(left, n) {
			left = append(left, n)
		}
	}
	return left
}

// Asks is, by number, the text of each question of asked, the message
// draft answers, and the agent's note in draft on each needs_human
// answer: both Printable, for a person to read before answering.
func Asks(asked, draft message.Message) (qs, notes map[int]string) {
	qs, notes = map[int]string{}, map[int]string{}
	for l := range strings.SplitSeq(asked.Body, "\n") {
		if sm := qText.FindStringSubmatch(l); sm != nil {
			n, _ := strconv.Atoi(sm[1])
			qs[n] = Printable(sm[2])
		}
	}
	for _, sm := range noteRe.FindAllStringSubmatch(draft.Body, -1) {
		n, _ := strconv.Atoi(sm[1])
		notes[n] = Printable(sm[2])
	}
	return qs, notes
}

// Typed is s, as a person typed it in a form, with its line ends LF,
// trailing blanks and blank lines at either end gone.
func Typed(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
	var out []string
	for l := range strings.Lines(s) {
		out = append(out, strings.TrimRight(l, " \t\n"))
	}
	return strings.Trim(strings.Join(out, "\n"), "\n")
}

// Fill is body, a draft answer, with each of its answers in mine that a
// person must still write (Needs) made [by_human] with the person's text,
// or [not_found] and added to Still open, in place of the line and any
// indented lines under it; and each [not_found] one in mine with text made
// [by_human] with it, in place of the agent's line, sources and detail,
// and taken off Still open. Every TODO(rapt) line goes, as 'rapt approve
// --edit' asks. Every line of the text after its first is indented four
// spaces, so none starts a line rapt reads. Unfinished and Prepare still
// check the result.
func Fill(body string, mine map[int]Human) string {
	var out []string
	var dontKnow, found []int
	text := func(l string, h Human) string { // l with the person's text after it
		if h.Text == "" {
			return l
		}
		tl := strings.Split(h.Text, "\n")
		for j := 1; j < len(tl); j++ {
			if tl[j] != "" {
				tl[j] = "    " + tl[j]
			}
		}
		return l + " " + strings.Join(tl, "\n")
	}
	ls := strings.Split(body, "\n")
	for i := 0; i < len(ls); i++ {
		l := ls[i]
		if strings.HasPrefix(l, "TODO(rapt)") {
			if i+1 < len(ls) && ls[i+1] == "" && len(out) > 0 && out[len(out)-1] == "" {
				i++
			}
			continue
		}
		if sm := notFoundRe.FindStringSubmatch(l); sm != nil {
			n, _ := strconv.Atoi(sm[1])
			if h := mine[n]; h.Text != "" {
				// The agent's text, sources and detail are indented, a blank
				// line inside the detail too.
				for i+1 < len(ls) && (strings.HasPrefix(ls[i+1], "  ") || ls[i+1] == "" && i+2 < len(ls) && strings.HasPrefix(ls[i+2], "    ")) {
					i++
				}
				l, found = text(fmt.Sprintf("**A%d.** [by_human]", n), h), append(found, n)
			}
		} else if n, ok := open(l); ok {
			h, ok := mine[n]
			for ok && i+1 < len(ls) && strings.HasPrefix(ls[i+1], "    ") {
				i++
			}
			switch {
			case !ok:
			case h.DontKnow:
				l, dontKnow = fmt.Sprintf("**A%d.** [not_found]", n), append(dontKnow, n)
			default:
				l = fmt.Sprintf("**A%d.** [by_human]", n)
			}
			if ok {
				l = text(l, h)
			}
		}
		out = append(out, l)
	}
	body = strings.Join(out, "\n")
	const head = "\n## Still open\n\n"
	i := strings.LastIndex(body, head)
	if i < 0 || len(dontKnow)+len(found) == 0 {
		return body
	}
	line, after, _ := strings.Cut(body[i+len(head):], "\n")
	var qs []int
	for _, q := range strings.Split(line, ", ") {
		if n, err := strconv.Atoi(strings.TrimPrefix(q, "Q")); err == nil {
			qs = append(qs, n)
		}
	}
	qs = append(qs, dontKnow...)
	qs = slices.DeleteFunc(qs, func(n int) bool { return slices.Contains(found, n) })
	slices.Sort(qs)
	var names []string
	for _, n := range slices.Compact(qs) {
		names = append(names, fmt.Sprint("Q", n))
	}
	if len(names) == 0 {
		names = []string{"None."}
	}
	return body[:i+len(head)] + strings.Join(names, ", ") + "\n" + after
}
