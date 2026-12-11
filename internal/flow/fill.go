package flow

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// What is left of the answer form's helpers: the gate in Claude Code
// (internal/ccgate) still asks a person for an answer left to them in a
// draft answer an older rapt's agent wrote; it goes with that gate.

// noteRe finds the agent's note on a needs_human answer, the TODO(rapt)
// line AnswerBody writes for it.
var noteRe = regexp.MustCompile(`(?m)^TODO\(rapt\) A([0-9]+): the agent's note: (.*)$`)

// open is the number of l's answer if l is an **A<n>.** line the human
// must still write, as Left counts it.
func open(l string) (int, bool) {
	sm := statusRe.FindStringSubmatch(l)
	if sm == nil || !toWrite(sm) {
		return 0, false
	}
	n, err := strconv.Atoi(sm[1])
	return n, err == nil
}

// Needs is the numbers, in body order, of m's answers a person must still
// write if m is an answer: the **A<n>.** lines Left counts.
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
