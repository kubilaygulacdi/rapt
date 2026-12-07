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

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// AgentAnswer is one of the responder's validated answers: a
// responder.Answer, converted.
type AgentAnswer struct {
	ID, Status, Answer string
	Sources            []string
	Detail             string // specifics for the asking agent, if any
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

// Unfinished is Pending, or, for an answer whose text holds the agent's
// note to me, why it may not go out: what Prepare refuses, wrapping
// ErrPending.
func (f *Flow) Unfinished(m message.Message) error { return cmp.Or(Pending(m), f.NoteIn(m)) }

// minNote is the shortest note, in letters and digits, NoteIn looks for:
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

// NoteIn reports, wrapping ErrPending, an answer m whose text holds one of
// the agent's notes kept for the message it replies to: anywhere in the
// body, in any case and with any spaces or punctuation, so a copied,
// joined, moved or extended note can't go out as the owner's answer.
func (f *Flow) NoteIn(m message.Message) error {
	if m.Kind != message.KindAnswer || m.InReplyTo == "" {
		return nil
	}
	notes, err := f.notes(m.Thread, m.InReplyTo)
	body := alnum(m.Body)
	for _, n := range notes {
		if k := alnum(n.Note); utf8.RuneCountInString(k) >= minNote && strings.Contains(body, k) {
			return fmt.Errorf("%w: the text holds the agent's note to you on A%d: write your own answer; the agent's notes never go out. Run 'rapt approve --edit %s'", ErrPending, n.A, m.Thread)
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

// ProposalLabel starts the text of an answer the person's agent proposed
// for a question only the person could answer, and the person chose to
// send: how this side could do what the asker asks, never a commitment or
// a yes. It is part of an [answered] answer's text, so every reader of the
// format, an older one too, shows it.
const ProposalLabel = "Proposal (not a commitment): "

// Proposal is a, the agent's proposal, with its text labeled ProposalLabel
// once.
func Proposal(a AgentAnswer) AgentAnswer {
	a.Answer = ProposalLabel + strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(a.Answer), ProposalLabel))
	return a
}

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
