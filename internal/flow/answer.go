package flow

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// AgentAnswer is one of the validated answers of an older rapt's
// responder agent, which drafted answers in question threads.
type AgentAnswer struct {
	ID, Status, Answer string
	Sources            []string
	Detail             string // specifics for the asking agent, if any
}

// ErrPending is the error, wrapped, of a draft answer a human must finish
// first: Prepare refuses it, and the drafting commands save it anyway.
var ErrPending = errors.New("the answer is not finished")

// noAnswer is what AnswerBody says, on a TODO(rapt) line, for each question
// of a run that stopped.
const noAnswer = "the agent gave no answer."

var (
	// statusRe finds the **A<n>.** lines a human must still finish: one
	// that is [needs_human], and one that is [by_human] with no answer of
	// the human's after it.
	statusRe = regexp.MustCompile(`(?m)^\*\*A([0-9]+)\.\*\* \[(needs_human|by_human)\](.*)$`)
	// todoRe finds a TODO(rapt) mark anywhere in a line, as joining lines
	// (vim's J) leaves one.
	todoRe = regexp.MustCompile(`TODO\(rapt\)(?: A([0-9]+))?`)
)

// Pending reports, wrapping ErrPending, what is left to do in m if it is an
// answer with a needs_human status, a TODO(rapt) mark anywhere, or a
// [by_human] line with no answer of the human's (empty, or what rapt wrote
// for a run that stopped): which A-numbers, and how. Such an answer can't
// be sent.
func Pending(m message.Message) error {
	left, todo := Left(m)
	if !todo {
		return nil
	}
	var what []string
	for _, q := range left {
		what = append(what, fmt.Sprint("A", q))
	}
	return fmt.Errorf("%w: left for you: %s. Run 'rapt approve --edit %s': on each such **A<n>.** line, change [needs_human] to [by_human] and write your own answer after it, or change it to [not_found]; then delete every TODO(rapt) mark", ErrPending, cmp.Or(strings.Join(what, ", "), "a TODO(rapt) line"), m.Thread)
}

// Left is what Pending finds left for the human in m, an answer: the
// numbers of the questions left, in order, and todo, whether anything is,
// a TODO(rapt) mark with no number too.
func Left(m message.Message) (left []int, todo bool) {
	if m.Kind != message.KindAnswer {
		return nil, false
	}
	add := func(n string) {
		todo = true
		if q, err := strconv.Atoi(n); err == nil && !slices.Contains(left, q) {
			left = append(left, q)
		}
	}
	for _, sm := range statusRe.FindAllStringSubmatch(m.Body, -1) {
		if toWrite(sm) {
			add(sm[1])
		}
	}
	for _, sm := range todoRe.FindAllStringSubmatch(m.Body, -1) {
		add(sm[1])
	}
	slices.Sort(left)
	return left, todo
}

// toWrite reports whether sm, a statusRe match, is an answer the human
// must still write: [needs_human], or [by_human] with no text or what rapt
// writes for a run that stopped.
func toWrite(sm []string) bool {
	text := strings.Join(strings.Fields(sm[3]), " ")
	return sm[2] == "needs_human" || text == "" || strings.EqualFold(text, noAnswer)
}

// AnswerBody renders an older rapt's responder's validated answers to q's
// questions, from the snapshot at commit, as an answer's markdown
// (docs/design.md §6): the form such a draft answer, and an answer it
// sent, has, which the short view (Summary) reads.
// It is deterministic, and of the agent's output it copies only each
// answer's text, sources and detail. Every line of an answer's text after
// its first, and every line of its detail, in a block after a "  Detail:"
// line under its sources, is indented four spaces and loses trailing
// blanks, so no text of the agent's starts a line rapt reads (an **A<n>.**
// status, a "## " section, a "  Sources:" or "  Detail:" line, a
// TODO(rapt) line), nor, in Markdown, a heading or a paragraph of its own.
// A needs_human answer is its **A<n>.** [needs_human] line with no text
// and no detail: the agent's note and sources go on TODO(rapt) lines, with
// how to answer, so none of it can go out as the human's answer. With
// stopped, why the run gave no answer, every question is needs_human,
// after a TODO(rapt) line that says why.
func AnswerBody(q message.Message, commit string, answers []AgentAnswer, stopped string) string {
	short := commit[:min(7, len(commit))]
	if stopped != "" {
		answers = nil
		for _, n := range q.Questions {
			answers = append(answers, AgentAnswer{ID: fmt.Sprint("Q", n), Status: "needs_human"})
		}
	}
	var b, srcs, read, ans strings.Builder
	var files []string
	cited := map[string][]string{}
	var open []string
	for _, a := range answers {
		n := "A" + strings.TrimPrefix(a.ID, "Q")
		ans.WriteString(renderAnswer(a, short))
		if a.Status == "needs_human" {
			continue
		}
		for _, s := range a.Sources {
			file := sourceFile(s)
			if !slices.Contains(files, file) {
				files = append(files, file)
			}
			if !slices.Contains(cited[file], n) {
				cited[file] = append(cited[file], n)
			}
		}
		if a.Status == "not_found" {
			open = append(open, a.ID)
		}
	}
	for _, file := range files {
		fmt.Fprintf(&srcs, "- %s (%s)\n", file, strings.Join(cited[file], ", "))
	}
	byCites := slices.Clone(files)
	slices.SortStableFunc(byCites, func(x, y string) int { return len(cited[y]) - len(cited[x]) })
	for _, file := range byCites[:min(3, len(byCites))] {
		fmt.Fprintf(&read, "- %s, cited by %d of the answers\n", file, len(cited[file]))
	}
	fmt.Fprintf(&b, "# Answers to %s of %s\n\n", qRange(q.Questions), q.Thread)
	if stopped != "" {
		fmt.Fprintf(&b, "TODO(rapt): the agent's run stopped (%s) and gave no answer. Answer each question yourself, or discard this draft and run 'rapt reply --agent %s' again.\n\n", stopped, q.Thread)
	}
	fmt.Fprintf(&b, "## Sources used\n\n%s\n\n%s\n## Read first\n\n%s\n## Answers\n\n%s## Still open\n\n%s\n",
		commitAt(short, ans.String()), cmp.Or(srcs.String(), "None.\n"), cmp.Or(read.String(), "None.\n"), ans.String(), cmp.Or(strings.Join(open, ", "), "None."))
	return b.String()
}

// commitAt is an answer's line on the commit its sources are at, short,
// for answers, its "  Sources:" lines: "Each at commit <short>.", with
// ", plus uncommitted changes in N files" before the dot when N files
// they cite are marked message.Uncommitted.
func commitAt(short, answers string) string {
	files := map[string]bool{}
	for l := range strings.Lines(answers) {
		list, ok := strings.CutPrefix(strings.TrimRight(l, "\n"), "  Sources: ")
		if !ok {
			continue
		}
		for _, it := range strings.Split(list, ", ") {
			if strings.HasSuffix(it, message.Uncommitted) {
				files[sourceFile(it)] = true
			}
		}
	}
	switch len(files) {
	case 0:
		return "Each at commit " + short + "."
	case 1:
		return "Each at commit " + short + ", plus uncommitted changes in 1 file."
	}
	return fmt.Sprintf("Each at commit %s, plus uncommitted changes in %d files.", short, len(files))
}

// sourceFile is the file a source cites: its path, without its lines,
// its commit or its message.Uncommitted mark.
func sourceFile(s string) string {
	s = strings.TrimSuffix(s, message.Uncommitted)
	if i := strings.LastIndex(s, "@"); i >= 0 && commitRef.MatchString(s[i+1:]) {
		s = s[:i]
	}
	if m := sourceRe.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return s
}

// commitRef is a source's commit, after its @.
var commitRef = regexp.MustCompile(`^[0-9a-f]{4,64}$`)

// detailHead starts an answer's detail block, after its text and sources.
// renderAnswer is a's block in an answer's markdown, AnswerBody's, its
// sources at the commit short, but those marked message.Uncommitted, with
// the blank line after it.
func renderAnswer(a AgentAnswer, short string) string {
	var ans strings.Builder
	n := "A" + strings.TrimPrefix(a.ID, "Q")
	var at []string
	for _, s := range a.Sources {
		if strings.HasSuffix(s, message.Uncommitted) { // read from the working folder: at no commit
			at = append(at, s)
		} else {
			at = append(at, s+"@"+short)
		}
	}
	if a.Status == "needs_human" {
		// Only TODO(rapt) lines, which approve refuses, carry the
		// agent's text: the human writes the answer.
		fmt.Fprintf(&ans, "**%s.** [needs_human]\n", n)
		if note := strings.Join(strings.Fields(a.Answer), " "); note != "" {
			fmt.Fprintf(&ans, "TODO(rapt) %s: the agent's note: %s\n", n, note)
		} else {
			fmt.Fprintf(&ans, "TODO(rapt) %s: %s\n", n, noAnswer)
		}
		if len(at) > 0 {
			fmt.Fprintf(&ans, "TODO(rapt) %s: the agent's sources: %s\n", n, strings.Join(at, ", "))
		}
		fmt.Fprintf(&ans, "TODO(rapt) %s: change [needs_human] to [by_human] and write your own answer after it, or change it to [not_found] and add %s to Still open; then delete these TODO(rapt) lines.\n\n", n, a.ID)
		return ans.String()
	}
	fmt.Fprintf(&ans, "**%s.** [%s] %s\n", n, a.Status, strings.TrimPrefix(indent(strings.TrimSpace(a.Answer)), "    "))
	if len(at) > 0 {
		fmt.Fprintf(&ans, "  Sources: %s\n", strings.Join(at, ", "))
	}
	if d := indent(a.Detail); d != "" {
		fmt.Fprintf(&ans, "%s\n%s\n", detailHead, d)
	}
	ans.WriteString("\n")
	return ans.String()
}

const detailHead = "  Detail:"

// Block is a's block in an answer's markdown, as AnswerBody and Recheck
// render it, its sources at commit: its lines, each ending in a line end,
// without the blank line after them.
func Block(a AgentAnswer, commit string) string {
	return strings.TrimSuffix(renderAnswer(a, commit[:min(7, len(commit))]), "\n")
}

// indent is s without its leading and trailing blank lines, each line
// losing trailing blanks and, unless empty, indented four spaces, its own
// indentation kept: so no line of it starts a line rapt reads.
func indent(s string) string {
	var lines []string
	for l := range strings.Lines(s) {
		lines = append(lines, strings.TrimRight(l, " \t\n"))
	}
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i, l := range lines {
		if l != "" {
			lines[i] = "    " + l
		}
	}
	return strings.Join(lines, "\n")
}

// sourceRe splits a responder source, path:line or path:start-end.
var sourceRe = regexp.MustCompile(`^(.+):[0-9]+(?:-[0-9]+)?$`)

// qRange is Q<first>-Q<last>, or Q<n> for one question.
func qRange(qs []int) string {
	if len(qs) == 1 {
		return fmt.Sprint("Q", qs[0])
	}
	return fmt.Sprintf("Q%d-Q%d", qs[0], qs[len(qs)-1])
}
