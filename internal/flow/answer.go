package flow

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kubilaygulacdi/poke/internal/message"
)

// AgentAnswer is one of the responder's validated answers: a
// responder.Answer, converted.
type AgentAnswer struct {
	ID, Status, Answer string
	Sources            []string
}

// AgentRun is what a responder run gave, for AgentReply.
type AgentRun struct {
	Commit           string        // the snapshot's commit
	Agent            message.Agent // who drafted the answers
	TranscriptSHA256 string        // the run's transcript, which stays local
	Answers          []AgentAnswer // in question order
	Stopped          string        // why the run gave no answer, if it did not
}

// ErrPending is the error, wrapped, of a draft answer a human must finish
// first: Prepare refuses it, and the drafting commands save it anyway.
var ErrPending = errors.New("the answer is not finished")

// pendingRe finds what a human must still do in a draft answer: an
// **A<n>.** [needs_human] line, and a TODO(poke) line, which AnswerBody
// writes for each of them and for a run that stopped.
var pendingRe = regexp.MustCompile(`(?m)^(?:\*\*A([0-9]+)\.\*\* \[needs_human\]|TODO\(poke\)(?: A([0-9]+))?)`)

// Pending reports, wrapping ErrPending, what is left to do in m if it is an
// answer with a needs_human status or a TODO(poke) line: which A-numbers,
// and how. Such an answer can't be sent.
func Pending(m message.Message) error {
	found := pendingRe.FindAllStringSubmatch(m.Body, -1)
	if m.Kind != message.KindAnswer || len(found) == 0 {
		return nil
	}
	var left []string
	for _, sm := range found {
		if n := "A" + sm[1] + sm[2]; n != "A" && !slices.Contains(left, n) {
			left = append(left, n)
		}
	}
	what := cmp.Or(strings.Join(left, ", "), "a TODO(poke) line")
	return fmt.Errorf("%w: left for you: %s. Run 'poke approve --edit %s': write your answer on each TODO(poke) line and change [needs_human] to [by_human], or to [not_found]; then remove every TODO(poke) line", ErrPending, what, m.Thread)
}

// AgentReply drafts the answer to q, the message Asked returned, from r,
// the responder's run on the snapshot at r.Commit: AnswerBody's markdown,
// with ref q's project at r.Commit, and the agent and the transcript's
// SHA-256 (never the transcript) in the front matter. A run that stopped
// leaves none of the agent's text in the draft: the human writes it, so it
// names no agent. It fails if q is no longer the message an answer
// replies to.
func (f *Flow) AgentReply(q message.Message, r AgentRun, now time.Time) (message.Message, error) {
	m, valid, err := f.next(q.Thread, message.KindAnswer, AnswerBody(q, r.Commit, r.Answers, r.Stopped), now)
	if err == nil && unanswered(valid).ID != q.ID {
		err = fmt.Errorf("thread %s changed while the agent ran: its message %s is no longer the one to answer", q.Thread, q.ID)
	}
	if err != nil {
		return m, err
	}
	m.InReplyTo, m.Ref = q.ID, message.Ref{Project: q.To.Project, Commit: r.Commit}
	if r.Stopped == "" {
		m.Agent, m.TranscriptSHA256 = r.Agent, r.TranscriptSHA256
	}
	return f.save(m)
}

// AnswerBody renders the responder's validated answers to q's questions,
// from the snapshot at commit, as an answer's markdown (docs/design.md §6).
// It is deterministic, and of the agent's output it copies only each
// answer's text and sources. Every line of an answer's text after its
// first is indented and loses trailing blanks, so no text of the agent's
// starts a line poke reads: an **A<n>.** status, a "## " section, a
// TODO(poke) line. A needs_human answer gets the agent's note and a
// TODO(poke) line for the human's answer. With stopped, why the run gave
// no answer, every question is needs_human, after a TODO(poke) line that
// says why.
func AnswerBody(q message.Message, commit string, answers []AgentAnswer, stopped string) string {
	short := commit[:min(7, len(commit))]
	if stopped != "" {
		answers = nil
		for _, n := range q.Questions {
			answers = append(answers, AgentAnswer{ID: fmt.Sprint("Q", n), Status: "needs_human", Answer: "The agent gave no answer."})
		}
	}
	var b, srcs, read, ans strings.Builder
	var files []string
	cited := map[string][]string{}
	var open []string
	for _, a := range answers {
		n := "A" + strings.TrimPrefix(a.ID, "Q")
		text := strings.Split(strings.TrimSpace(a.Answer), "\n")
		for i := range text {
			text[i] = strings.TrimRight(text[i], " \t")
			if i > 0 && text[i] != "" {
				text[i] = "  " + text[i]
			}
		}
		fmt.Fprintf(&ans, "**%s.** [%s] %s\n", n, a.Status, strings.Join(text, "\n"))
		var at []string
		for _, s := range a.Sources {
			at = append(at, s+"@"+short)
			file := s
			if m := sourceRe.FindStringSubmatch(s); m != nil {
				file = m[1]
			}
			if !slices.Contains(files, file) {
				files = append(files, file)
			}
			if !slices.Contains(cited[file], n) {
				cited[file] = append(cited[file], n)
			}
		}
		if len(at) > 0 {
			fmt.Fprintf(&ans, "  Sources: %s\n", strings.Join(at, ", "))
		}
		switch a.Status {
		case "not_found":
			open = append(open, a.ID)
		case "needs_human":
			fmt.Fprintf(&ans, "TODO(poke) %s: replace this line with your answer and [needs_human] with [by_human]; or mark it [not_found] and add %s to Still open.\n", n, a.ID)
		}
		ans.WriteString("\n")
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
		fmt.Fprintf(&b, "TODO(poke): the agent's run stopped (%s) and gave no answer. Answer each question yourself, or discard this draft and run 'poke reply --agent %s' again.\n\n", stopped, q.Thread)
	}
	fmt.Fprintf(&b, "## Sources used\n\nEach at commit %s.\n\n%s\n## Read first\n\n%s\n## Answers\n\n%s## Still open\n\n%s\n",
		short, cmp.Or(srcs.String(), "None.\n"), cmp.Or(read.String(), "None.\n"), ans.String(), cmp.Or(strings.Join(open, ", "), "None."))
	return b.String()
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
