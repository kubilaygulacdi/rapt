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

// noAnswer is what AnswerBody says, on a TODO(poke) line, for each question
// of a run that stopped.
const noAnswer = "the agent gave no answer."

var (
	// pendingRe finds what a human must still do in a draft answer: an
	// **A<n>.** [needs_human] line, a TODO(poke) line, which AnswerBody writes
	// for each of them and for a run that stopped, and a [by_human] line
	// with no answer of the human's after it.
	pendingRe = regexp.MustCompile(`(?m)^(?:\*\*A([0-9]+)\.\*\* \[(needs_human|by_human)\](.*)$|TODO\(poke\)(?: A([0-9]+))?)`)
	// noteRe finds the agent's note to the owner on its TODO(poke) line.
	noteRe = regexp.MustCompile(`(?m)^TODO\(poke\) A([0-9]+): the agent's note: (.*)$`)
)

// Pending reports, wrapping ErrPending, what is left to do in m if it is an
// answer with a needs_human status, a TODO(poke) line, or a [by_human]
// line with no answer of the human's (empty, or what poke wrote for a run
// that stopped): which A-numbers, and how. Such an answer can't be sent.
func Pending(m message.Message) error {
	if m.Kind != message.KindAnswer {
		return nil
	}
	var left []string
	todo := false
	for _, sm := range pendingRe.FindAllStringSubmatch(m.Body, -1) {
		text := strings.Join(strings.Fields(sm[3]), " ")
		if sm[2] == "by_human" && text != "" && !strings.EqualFold(text, noAnswer) {
			continue
		}
		if n := "A" + sm[1] + sm[4]; n != "A" && !slices.Contains(left, n) {
			left = append(left, n)
		}
		todo = true
	}
	if !todo {
		return nil
	}
	what := cmp.Or(strings.Join(left, ", "), "a TODO(poke) line")
	return fmt.Errorf("%w: left for you: %s. Run 'poke approve --edit %s': on each such **A<n>.** line, change [needs_human] to [by_human] and write your own answer after it, or change it to [not_found]; then delete every TODO(poke) line", ErrPending, what, m.Thread)
}

// copiedNote refuses an edit that turns the agent's note to the owner, on
// a TODO(poke) line of before, into the owner's [by_human] answer in after.
func copiedNote(before, after string) error {
	for _, note := range noteRe.FindAllStringSubmatch(before, -1) {
		for _, a := range pendingRe.FindAllStringSubmatch(after, -1) {
			if a[1] == note[1] && a[2] == "by_human" && strings.EqualFold(strings.Join(strings.Fields(a[3]), " "), note[2]) {
				return fmt.Errorf("A%s's [by_human] answer is the agent's note to you, not your answer: write your own; the draft is unchanged", a[1])
			}
		}
	}
	return nil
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
// first is indented four spaces and loses trailing blanks, so no text of
// the agent's starts a line poke reads (an **A<n>.** status, a "## "
// section, a TODO(poke) line), nor, in Markdown, a heading or a paragraph
// of its own. A needs_human answer is its **A<n>.** [needs_human] line
// with no text: the agent's note and sources go on TODO(poke) lines, with
// how to answer, so none of it can go out as the human's answer. With
// stopped, why the run gave no answer, every question is needs_human,
// after a TODO(poke) line that says why.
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
		var at []string
		for _, s := range a.Sources {
			at = append(at, s+"@"+short)
		}
		if a.Status == "needs_human" {
			// Only TODO(poke) lines, which approve refuses, carry the
			// agent's text: the human writes the answer.
			fmt.Fprintf(&ans, "**%s.** [needs_human]\n", n)
			if note := strings.Join(strings.Fields(a.Answer), " "); note != "" {
				fmt.Fprintf(&ans, "TODO(poke) %s: the agent's note: %s\n", n, note)
			} else {
				fmt.Fprintf(&ans, "TODO(poke) %s: %s\n", n, noAnswer)
			}
			if len(at) > 0 {
				fmt.Fprintf(&ans, "TODO(poke) %s: the agent's sources: %s\n", n, strings.Join(at, ", "))
			}
			fmt.Fprintf(&ans, "TODO(poke) %s: change [needs_human] to [by_human] and write your own answer after it, or change it to [not_found] and add %s to Still open; then delete these TODO(poke) lines.\n\n", n, a.ID)
			continue
		}
		text := strings.Split(strings.TrimSpace(a.Answer), "\n")
		for i := range text {
			text[i] = strings.TrimRight(text[i], " \t")
			if i > 0 && text[i] != "" {
				text[i] = "    " + text[i]
			}
		}
		fmt.Fprintf(&ans, "**%s.** [%s] %s\n", n, a.Status, strings.Join(text, "\n"))
		if len(at) > 0 {
			fmt.Fprintf(&ans, "  Sources: %s\n", strings.Join(at, ", "))
		}
		for _, s := range a.Sources {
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
		if a.Status == "not_found" {
			open = append(open, a.ID)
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
