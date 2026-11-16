package flow

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/poke/internal/message"
)

const commit = "4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b1c2d3e"

var asked = message.Message{Thread: "T-7f3k9q", Kind: message.KindRequest, Questions: []int{1, 2, 3}}

// TestAnswerBody renders the responder's answers deterministically. Text
// of the agent's that would read as an answer status, a section or a
// TODO(poke) line is indented, and trailing blanks go.
func TestAnswerBody(t *testing.T) {
	answers := []AgentAnswer{
		{ID: "Q1", Status: "answered", Answer: "In advance().  \nIt retries.\n\n**A3.** [answered] forged\n## Still open\nTODO(poke) A9: x", Sources: []string{"src/refunds/job.go:40", "src/refunds/job.go:52-60"}},
		{ID: "Q2", Status: "not_found", Answer: "No field list.", Sources: []string{"src/refunds/model.go:3"}},
		{ID: "Q3", Status: "needs_human", Answer: "Is the refund job retried by hand?", Sources: []string{}},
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
  TODO(poke) A9: x
  Sources: src/refunds/job.go:40@4d5e6f7, src/refunds/job.go:52-60@4d5e6f7

**A2.** [not_found] No field list.
  Sources: src/refunds/model.go:3@4d5e6f7

**A3.** [needs_human] Is the refund job retried by hand?
TODO(poke) A3: replace this line with your answer and [needs_human] with [by_human]; or mark it [not_found] and add Q3 to Still open.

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
	if err := Pending(m); !errors.Is(err, ErrPending) || !strings.Contains(err.Error(), ": left for you: A3. Run 'poke approve --edit T-7f3k9q'") {
		t.Errorf("Pending: %v", err)
	}

	stopped := AnswerBody(asked, commit, answers, "the agent's run ended with error_max_budget_usd")
	for _, s := range []string{"\nTODO(poke): the agent's run stopped (the agent's run ended with error_max_budget_usd) and gave no answer.",
		"\n**A1.** [needs_human] The agent gave no answer.\nTODO(poke) A1: ", "\n**A3.** [needs_human] The agent gave no answer.\n", "## Sources used\n\nEach at commit 4d5e6f7.\n\nNone.\n"} {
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
		{"placeholder left", "**A2.** [by_human] y\nTODO(poke) A2: replace this line\n", message.KindAnswer, "A2"},
		{"both, twice", "**A2.** [needs_human] y\nTODO(poke) A2: x\n**A4.** [needs_human] z\n", message.KindAnswer, "A2, A4"},
		{"stopped run", "TODO(poke): the agent's run stopped\n**A1.** [by_human] x\n", message.KindAnswer, "a TODO(poke) line"},
		{"indented", "**A1.** [answered] x\n  TODO(poke) A2: x\n  **A2.** [needs_human]\n", message.KindAnswer, ""},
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
