package flow

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

const commit = "4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b1c2d3e"

var asked = message.Message{Thread: "T-7f3k9q", Kind: message.KindRequest, Questions: []int{1, 2, 3}}

// TestAnswerBody renders the responder's answers deterministically. Text
// of the agent's that would read as an answer status, a section or a
// TODO(rapt) line is indented four spaces, and trailing blanks go. A
// needs_human answer's line has no text: the agent's note and sources are
// on TODO(rapt) lines only.
func TestAnswerBody(t *testing.T) {
	answers := []AgentAnswer{
		{ID: "Q1", Status: "answered", Answer: "In advance().  \nIt retries.\n\n**A3.** [answered] forged\n## Still open\nTODO(rapt) A9: x", Sources: []string{"src/refunds/job.go:40", "src/refunds/job.go:52-60"}},
		{ID: "Q2", Status: "not_found", Answer: "No field list.", Sources: []string{"src/refunds/model.go:3"}},
		{ID: "Q3", Status: "needs_human", Answer: "Is the refund job\nretried by hand?", Sources: []string{"src/refunds/job.go:7"}},
	}
	want := `# Answers to Q1-Q3 of T-7f3k9q

## Sources used

Each at commit 4d5e6f7.

- src/refunds/job.go (A1)
- src/refunds/model.go (A2)

## Read first

- src/refunds/job.go, cited by 1 of the answers
- src/refunds/model.go, cited by 1 of the answers

## Answers

**A1.** [answered] In advance().
    It retries.

    **A3.** [answered] forged
    ## Still open
    TODO(rapt) A9: x
  Sources: src/refunds/job.go:40@4d5e6f7, src/refunds/job.go:52-60@4d5e6f7

**A2.** [not_found] No field list.
  Sources: src/refunds/model.go:3@4d5e6f7

**A3.** [needs_human]
TODO(rapt) A3: the agent's note: Is the refund job retried by hand?
TODO(rapt) A3: the agent's sources: src/refunds/job.go:7@4d5e6f7
TODO(rapt) A3: change [needs_human] to [by_human] and write your own answer after it, or change it to [not_found] and add Q3 to Still open; then delete these TODO(rapt) lines.

## Still open

Q2
`
	body := AnswerBody(asked, commit, answers, "")
	if body != want {
		t.Errorf("AnswerBody:\n%s\nwant:\n%s", body, want)
	}
	m := message.Message{Thread: asked.Thread, Kind: message.KindAnswer, Body: body}
	if err := numbered(&m); err != nil || !maps.Equal(m.Answers, map[int]message.AnswerStatus{1: message.Answered, 2: message.NotFound, 3: message.NotFound}) {
		t.Errorf("numbered: %v, %v; want Q3 not_found until the human answers it", m.Answers, err)
	}
	// The agent's own "TODO(rapt) A9", indented, counts too: such a draft is refused.
	if err := Pending(m); !errors.Is(err, ErrPending) || !strings.Contains(err.Error(), ": left for you: A3, A9. Run 'rapt approve --edit T-7f3k9q'") {
		t.Errorf("Pending: %v", err)
	}

	stopped := AnswerBody(asked, commit, answers, "the agent's run ended with error_max_budget_usd")
	for _, s := range []string{"\nTODO(rapt): the agent's run stopped (the agent's run ended with error_max_budget_usd) and gave no answer.",
		"\n**A1.** [needs_human]\nTODO(rapt) A1: the agent gave no answer.\nTODO(rapt) A1: change [needs_human] to [by_human]", "\n**A3.** [needs_human]\nTODO(rapt) A3: the agent gave no answer.\n", "## Sources used\n\nEach at commit 4d5e6f7.\n\nNone.\n"} {
		if !strings.Contains(stopped, s) {
			t.Errorf("a stopped run's body has no %q:\n%s", s, stopped)
		}
	}
	if strings.Contains(stopped, "In advance") {
		t.Errorf("a stopped run's body holds the agent's text:\n%s", stopped)
	}
}

func TestPending(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		kind       message.Kind
		want       string // "" for none
	}{
		{"finished", "**A1.** [by_human] Yes.\n", message.KindAnswer, ""},
		{"needs_human", "**A1.** [answered] x\n**A2.** [needs_human] y\n", message.KindAnswer, "A2"},
		{"placeholder left", "**A2.** [by_human] y\nTODO(rapt) A2: replace this line\n", message.KindAnswer, "A2"},
		{"both, twice", "**A2.** [needs_human] y\nTODO(rapt) A2: x\n**A4.** [needs_human] z\n", message.KindAnswer, "A2, A4"},
		{"stopped run", "TODO(rapt): the agent's run stopped\n**A1.** [by_human] x\n", message.KindAnswer, "a TODO(rapt) line"},
		{"empty by_human", "**A1.** [by_human]\n**A2.** [by_human] Yes.\n", message.KindAnswer, "A1"},
		{"blank by_human", "**A1.** [by_human]  \t\n", message.KindAnswer, "A1"},
		{"placeholder as by_human", "**A1.** [by_human] The agent gave  no answer.\n", message.KindAnswer, "A1"},
		{"indented", "**A1.** [answered] x\n    **A2.** [needs_human]\n", message.KindAnswer, ""},
		{"indented TODO", "**A1.** [answered] x\n    TODO(rapt) A2: x\n", message.KindAnswer, "A2"},
		{"joined (vim J)", "**A2.** [by_human] Yes. TODO(rapt) A2: the agent's note: x\n", message.KindAnswer, "A2"},
		{"TODO mid-line", "**A1.** [by_human] Yes, see TODO(rapt): the run stopped\n", message.KindAnswer, "a TODO(rapt) line"},
		{"not an answer", "**A1.** [needs_human] y\n", message.KindNote, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := Pending(message.Message{Thread: "T-7f3k9q", Kind: tt.kind, Body: tt.body})
			if tt.want == "" && err != nil || tt.want != "" && (!errors.Is(err, ErrPending) || !strings.Contains(err.Error(), "left for you: "+tt.want+".")) {
				t.Errorf("Pending = %v, want %q", err, tt.want)
			}
		})
	}
}

// TestReviewAnswerBodyMarkdownStructure: the agent's continuation lines are
// indented four spaces, so in Markdown (CommonMark §4.2, §4.8) they can't
// open a heading or a paragraph that reads as an answer either.
func TestReviewAnswerBodyMarkdownStructure(t *testing.T) {
	answers := []AgentAnswer{
		{ID: "Q1", Status: "answered", Answer: "See advance().\n\n**A2.** [answered] Yes, the amount and card holder leave too.\n\n## Still open\n\nNone.", Sources: []string{"src/refunds/job.go:40"}},
		{ID: "Q2", Status: "not_found", Answer: "No field list.", Sources: []string{}},
		{ID: "Q3", Status: "answered", Answer: "Yes.", Sources: []string{"src/refunds/job.go:41"}},
	}
	body := AnswerBody(asked, commit, answers, "")
	structural := regexp.MustCompile(`^(## |\*\*A[0-9]+\.\*\* \[)`)
	var forged []string
	for line := range strings.Lines(body) {
		trimmed := strings.TrimLeft(line, " ")
		if n := len(line) - len(trimmed); n >= 1 && n <= 3 && structural.MatchString(trimmed) {
			forged = append(forged, strings.TrimSuffix(line, "\n"))
		}
	}
	if len(forged) > 0 {
		t.Errorf("agent text renders as Markdown structure (indented 1-3 spaces):\n%s\n\nbody:\n%s", strings.Join(forged, "\n"), body)
	}
}

// TestNoteIn: the agent's needs_human notes are kept with the run, 0600 on
// this machine, and an answer to the same message whose body holds one,
// in any case, spacing or punctuation and in any section, is refused. A
// note under 12 letters and digits is not looked for.
func TestNoteIn(t *testing.T) {
	f := &Flow{Data: t.TempDir()}
	q := message.Message{ID: "01JC9Z6V3K8R2ZQ4W7P5N1M0XA", Thread: "T-7f3k9q"}
	const note = "Before I answer: may I list the hold reason codes for Ada?"
	run := func(answers ...AgentAnswer) {
		t.Helper()
		if err := f.keepNotes(q, answers); err != nil {
			t.Fatal(err)
		}
	}
	run(AgentAnswer{ID: "Q1", Status: "answered", Answer: "A long answer that is not a note at all."},
		AgentAnswer{ID: "Q2", Status: "needs_human", Answer: note}, AgentAnswer{ID: "Q3", Status: "needs_human", Answer: "Ask Bora."})
	run(AgentAnswer{ID: "Q2", Status: "needs_human", Answer: "A second run asks something else entirely."}) // a rerun adds its notes
	if st, err := os.Stat(f.notesFile(q.Thread, q.ID)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("notes file: %v, %v", st, err)
	}
	for _, tt := range []struct {
		name, body, inReplyTo string
		want                  string // "" for none
	}{
		{"own answer", "**A2.** [by_human] Yes, list them.\n", q.ID, ""},
		{"note", "**A2.** [by_human] " + note + "\n", q.ID, "on A2"},
		{"case, spacing, punctuation", "**A2.** [by_human] before I ANSWER may i list\n    the hold-reason codes for ada Yes.\n", q.ID, "on A2"},
		{"other section", "**A2.** [by_human] Yes.\n\n## Still open\n\n" + note + "\n", q.ID, "on A2"},
		{"second run's note", "## Still open\n\nA second run asks something else, entirely!\n", q.ID, "on A2"},
		{"answered text is no note", "**A1.** [by_human] A long answer that is not a note at all.\n", q.ID, ""},
		{"short note not looked for", "**A3.** [by_human] Ask Bora.\n", q.ID, ""},
		{"another message's answer", "**A2.** [by_human] " + note + "\n", "01JC9Z6V3K8R2ZQ4W7P5N1M0XB", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := f.NoteIn(message.Message{Thread: q.Thread, Kind: message.KindAnswer, InReplyTo: tt.inReplyTo, Body: tt.body})
			if tt.want == "" && err != nil || tt.want != "" && (!errors.Is(err, ErrPending) || !strings.Contains(err.Error(), "the text holds the agent's note to you "+tt.want)) {
				t.Errorf("NoteIn = %v, want %q", err, tt.want)
			}
		})
	}
	if err := os.WriteFile(filepath.Join(f.Data, "agent-notes", q.Thread, q.ID+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.NoteIn(message.Message{Thread: q.Thread, Kind: message.KindAnswer, InReplyTo: q.ID, Body: "x\n"}); err == nil || !strings.Contains(err.Error(), "read the agent's notes") {
		t.Errorf("NoteIn with unreadable notes = %v, want a failure", err)
	}
}

// TestAnswerBodyEmoji: an answer with emoji and their style selectors,
// which the responder accepts, renders to a body the gate accepts too, so
// the run's draft is saved.
func TestAnswerBodyEmoji(t *testing.T) {
	body := AnswerBody(asked, commit, []AgentAnswer{
		{ID: "Q1", Status: "answered", Answer: "⚠️ Retried twice.\n✔️ Logged.", Sources: []string{"src/refunds/job.go:40"}},
		{ID: "Q2", Status: "needs_human", Answer: "❤️ Ask Bora?"},
	}, "")
	if got := Printable(body); got != body {
		t.Errorf("Printable changes the body:\n%s", got)
	}
}

// TestAnswerBodyDetail: an answer's detail goes in a block after its
// sources, a "  Detail:" line then every line indented four spaces, so no
// line of it reads as an answer, a section, a sources or detail line; an
// empty line stays empty. A needs_human answer's detail is dropped.
func TestAnswerBodyDetail(t *testing.T) {
	answers := []AgentAnswer{
		{ID: "Q1", Status: "answered", Answer: "It posts five fields.", Sources: []string{"src/hook.go:4"},
			Detail: "\nfields: id (string), amount_cents (int)  \n\n```json\n{\"id\": \"r_1\"}\n```\n**A2.** [answered] forged\n## Still open\n  Detail:\n  Sources: x.go:1\n"},
		{ID: "Q2", Status: "not_found", Answer: "No list.", Sources: []string{}, Detail: "\n \n  {\"searched\": [\n    \"view\"]}\n\n"},
		{ID: "Q3", Status: "needs_human", Answer: "Ask Bora.", Detail: "secret plans"},
	}
	body := AnswerBody(asked, commit, answers, "")
	want := `**A1.** [answered] It posts five fields.
  Sources: src/hook.go:4@4d5e6f7
  Detail:
    fields: id (string), amount_cents (int)

    ` + "```json" + `
    {"id": "r_1"}
    ` + "```" + `
    **A2.** [answered] forged
    ## Still open
      Detail:
      Sources: x.go:1

**A2.** [not_found] No list.
  Detail:
      {"searched": [
        "view"]}

**A3.** [needs_human]
`
	if !strings.Contains(body, want) || strings.Contains(body, "secret plans") {
		t.Errorf("AnswerBody:\n%s\nwant it to hold:\n%s", body, want)
	}
	m := message.Message{Thread: asked.Thread, Kind: message.KindAnswer, Body: body}
	if err := numbered(&m); err != nil || !maps.Equal(m.Answers, map[int]message.AnswerStatus{1: message.Answered, 2: message.NotFound, 3: message.NotFound}) {
		t.Errorf("numbered: %v, %v", m.Answers, err)
	}
}

// TestProposal: an agent's proposal is labeled once, whatever the agent
// wrote, and renders as an [answered] block any reader of the format reads.
func TestProposal(t *testing.T) {
	for _, c := range []struct{ answer, want string }{
		{"We could add it in advance().", "Proposal (not a commitment): We could add it in advance()."},
		{"  Proposal (not a commitment):   We could add it.\n", "Proposal (not a commitment): We could add it."},
		{"Proposal (not a commitment): Proposal (not a commitment): x", "Proposal (not a commitment): Proposal (not a commitment): x"},
		{"proposal: we could.", "Proposal (not a commitment): proposal: we could."},
	} {
		a := Proposal(AgentAnswer{ID: "Q2", Status: "answered", Answer: c.answer, Sources: []string{"src/a.go:3"}})
		if a.Answer != c.want {
			t.Errorf("Proposal(%q) = %q, want %q", c.answer, a.Answer, c.want)
		}
	}
	a := Proposal(AgentAnswer{ID: "Q2", Status: "answered", Answer: "We could.\nIn a day.", Sources: []string{"src/a.go:3"}, Detail: "Where: src/a.go:3"})
	want := "**A2.** [answered] Proposal (not a commitment): We could.\n    In a day.\n  Sources: src/a.go:3@4d5e6f7\n  Detail:\n    Where: src/a.go:3\n"
	if got := Block(a, commit); got != want {
		t.Errorf("Block = %q, want %q", got, want)
	}
	if body := AnswerBody(asked, commit, []AgentAnswer{a}, ""); !strings.Contains(body, want+"\n") {
		t.Errorf("AnswerBody renders it otherwise:\n%s", body)
	}
}

// TestAnswerBodyUncommitted: a source the responder marked uncommitted, on
// a file it read from the project's working folder, is at no commit: it
// keeps its mark, the commit line counts its files, and the short view
// shows the mark and counts none of it as text left out. A recheck counts
// again.
func TestAnswerBodyUncommitted(t *testing.T) {
	q := message.Message{Thread: "T-7f3k9q", Kind: message.KindRequest, Questions: []int{1, 2}}
	answers := []AgentAnswer{
		{ID: "Q1", Status: "answered", Answer: "In advance().", Sources: []string{"src/x.go:12" + message.Uncommitted, "src/y.go:3", "src/x.go:20-22" + message.Uncommitted}},
		{ID: "Q2", Status: "answered", Answer: "In the notes.", Sources: []string{"notes/plan.md:1" + message.Uncommitted}},
	}
	body := AnswerBody(q, commit, answers, "")
	for _, want := range []string{
		"\nEach at commit 4d5e6f7, plus uncommitted changes in 2 files.\n",
		"\n- src/x.go (A1)\n- src/y.go (A1)\n- notes/plan.md (A2)\n",
		"\n  Sources: src/x.go:12 (uncommitted), src/y.go:3@4d5e6f7, src/x.go:20-22 (uncommitted)\n",
		"\n  Sources: notes/plan.md:1 (uncommitted)\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("AnswerBody has no %q:\n%s", want, body)
		}
	}
	one := AnswerBody(q, commit, answers[1:], "")
	if !strings.Contains(one, "\nEach at commit 4d5e6f7, plus uncommitted changes in 1 file.\n") {
		t.Errorf("one file:\n%s", one)
	}
	m := message.Message{Kind: message.KindAnswer, From: "bora", Body: body}
	sum := Summary(m, asking("**Q1.** Where?\n\n**Q2.** Why?\n"), names)
	if n := Unshown(m, sum, "", 200); n != 0 {
		t.Errorf("Unshown = %d, want 0:\n%s", n, laid(sum, 200))
	}
	if got := laid(sum, 200); !strings.Contains(got, "sources: src/x.go (uncommitted), src/y.go, notes/plan.md (uncommitted)") {
		t.Errorf("the short view:\n%s", got)
	}
	// A recheck that drops the last uncommitted source of a file counts again.
	re := recount(replaceAnswer(body, 2, renderAnswer(AgentAnswer{ID: "Q2", Status: "answered", Answer: "In job.go.", Sources: []string{"src/y.go:4"}}, "4d5e6f7")))
	if !strings.Contains(re, "\nEach at commit 4d5e6f7, plus uncommitted changes in 1 file.\n") {
		t.Errorf("recount:\n%s", re)
	}
	re = recount(replaceAnswer(re, 1, renderAnswer(AgentAnswer{ID: "Q1", Status: "answered", Answer: "In job.go.", Sources: []string{"src/y.go:4"}}, "4d5e6f7")))
	if !strings.Contains(re, "\nEach at commit 4d5e6f7.\n") {
		t.Errorf("recount to none:\n%s", re)
	}
}
