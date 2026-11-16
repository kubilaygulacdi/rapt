package flow

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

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
	// statusRe finds the **A<n>.** lines a human must still finish: one
	// that is [needs_human], and one that is [by_human] with no answer of
	// the human's after it.
	statusRe = regexp.MustCompile(`(?m)^\*\*A([0-9]+)\.\*\* \[(needs_human|by_human)\](.*)$`)
	// todoRe finds a TODO(poke) mark anywhere in a line, as joining lines
	// (vim's J) leaves one.
	todoRe = regexp.MustCompile(`TODO\(poke\)(?: A([0-9]+))?`)
)

// Pending reports, wrapping ErrPending, what is left to do in m if it is an
// answer with a needs_human status, a TODO(poke) mark anywhere, or a
// [by_human] line with no answer of the human's (empty, or what poke wrote
// for a run that stopped): which A-numbers, and how. Such an answer can't
// be sent.
func Pending(m message.Message) error {
	if m.Kind != message.KindAnswer {
		return nil
	}
	var left []int
	todo := false
	add := func(n string) {
		todo = true
		if q, err := strconv.Atoi(n); err == nil && !slices.Contains(left, q) {
			left = append(left, q)
		}
	}
	for _, sm := range statusRe.FindAllStringSubmatch(m.Body, -1) {
		if text := strings.Join(strings.Fields(sm[3]), " "); sm[2] == "needs_human" || text == "" || strings.EqualFold(text, noAnswer) {
			add(sm[1])
		}
	}
	for _, sm := range todoRe.FindAllStringSubmatch(m.Body, -1) {
		add(sm[1])
	}
	if !todo {
		return nil
	}
	slices.Sort(left)
	var what []string
	for _, q := range left {
		what = append(what, fmt.Sprint("A", q))
	}
	return fmt.Errorf("%w: left for you: %s. Run 'poke approve --edit %s': on each such **A<n>.** line, change [needs_human] to [by_human] and write your own answer after it, or change it to [not_found]; then delete every TODO(poke) mark", ErrPending, cmp.Or(strings.Join(what, ", "), "a TODO(poke) line"), m.Thread)
}

// minNote is the shortest note, in letters and digits, noteIn looks for:
// a shorter one would turn up in answers that never copied it.
const minNote = 12

// agentNote is a needs_human note of the agent's to the owner.
type agentNote struct {
	A    int    `json:"a"`
	Note string `json:"note"`
}

// notesFile keeps, on this machine only, the agent's needs_human notes
// from every run that answered the message msgID of thread.
func (f *Flow) notesFile(thread, msgID string) string {
	return filepath.Join(f.Data, "agent-notes", thread, msgID+".json")
}

// keepNotes adds the needs_human notes of answers, a run's answers to q, to
// those kept for answers to q, in a 0600 file under a 0700 directory.
func (f *Flow) keepNotes(q message.Message, answers []AgentAnswer) error {
	notes, err := f.notes(q.Thread, q.ID)
	n := len(notes)
	for _, a := range answers {
		if num, _ := strconv.Atoi(strings.TrimPrefix(a.ID, "Q")); a.Status == "needs_human" && strings.TrimSpace(a.Answer) != "" {
			notes = append(notes, agentNote{num, a.Answer})
		}
	}
	p := f.notesFile(q.Thread, q.ID)
	if err != nil || len(notes) == n {
		return err
	}
	b, err := json.Marshal(notes)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(p), 0o700)
	}
	if err == nil {
		err = os.WriteFile(p+".new", b, 0o600)
	}
	if err == nil {
		err = os.Rename(p+".new", p)
	}
	if err != nil {
		return fmt.Errorf("keep the agent's notes: %w", err)
	}
	return nil
}

// notes are the agent's notes kept for answers to msgID in thread.
func (f *Flow) notes(thread, msgID string) ([]agentNote, error) {
	var notes []agentNote
	b, err := os.ReadFile(f.notesFile(thread, msgID))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err == nil {
		err = json.Unmarshal(b, &notes)
	}
	if err != nil {
		return nil, fmt.Errorf("read the agent's notes: %w", err)
	}
	return notes, nil
}

// noteIn reports, wrapping ErrPending, an answer m whose text holds one of
// the agent's notes kept for the message it replies to: anywhere in the
// body, in any case and with any spaces or punctuation, so a copied,
// joined, moved or extended note can't go out as the owner's answer.
func (f *Flow) noteIn(m message.Message) error {
	if m.Kind != message.KindAnswer || m.InReplyTo == "" {
		return nil
	}
	notes, err := f.notes(m.Thread, m.InReplyTo)
	body := alnum(m.Body)
	for _, n := range notes {
		if k := alnum(n.Note); utf8.RuneCountInString(k) >= minNote && strings.Contains(body, k) {
			return fmt.Errorf("%w: the text holds the agent's note to you on A%d: write your own answer; the agent's notes never go out. Run 'poke approve --edit %s'", ErrPending, n.A, m.Thread)
		}
	}
	return err
}

// alnum is s's letters and digits, lower-cased.
func alnum(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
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
	if err == nil {
		err = f.keepNotes(q, r.Answers) // before the draft: approve needs them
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
