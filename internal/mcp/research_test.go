package mcp

import (
	"strings"
	"testing"
)

// TestLeftLineOptions: each kind of question left to the person is asked
// with its own two options, never "Don't know"; one with nothing to
// propose is not asked at all (a question needs two options), but goes
// straight to rapt's dialog to type in.
func TestLeftLineOptions(t *testing.T) {
	const thread = "T-7f3k9q"
	for _, c := range []struct {
		name string
		left Left
		kind string
		want []string // in the line
		not  []string // not in it
	}{
		{name: "not in the code", left: Left{N: 1, Question: "Which metric?", NotFound: true}, kind: "not in the code",
			want: []string{`the header "Not in code", the question "Not found in the code: " and then the question's text below as it is, and two options, "I'll type it" and "Let my agent propose".`,
				"Ask your human about them with AskUserQuestion", `"Let my agent propose", rapt_propose with thread ` + thread},
			not: []string{"Send this proposal", "nothing to propose"}},
		{name: "only your human knows", left: Left{N: 1, Question: "When?"}, kind: "only your human knows",
			want: []string{`the header "For you", the question's text below as it is, and two options, "I'll type it" and "Let my agent propose".`,
				`"Let my agent propose", rapt_propose with thread ` + thread},
			not: []string{"Send this proposal", "nothing to propose", "Not in code"}},
		{name: "proposal waits", left: Left{N: 1, Question: "When?", Proposal: "**A1.** [answered] Proposal (not a commitment): x"}, kind: "proposal waits",
			want: []string{`and two options: "Send this proposal", with your agent's proposal`, `; and "I'll type it instead".`,
				`"Send this proposal", rapt_answer_left with thread ` + thread + `, the question and proposal.`},
			not: []string{"Let my agent propose", "nothing to propose"}},
		{name: "proposal waits, not in the code", left: Left{N: 1, Question: "Which metric?", NotFound: true, Proposal: "**A1.** [answered] Proposal (not a commitment): x"}, kind: "proposal waits",
			want: []string{`"Send this proposal"`, `"I'll type it instead"`},
			not:  []string{"Let my agent propose", "Not in code"}},
		{name: "nothing to propose", left: Left{N: 1, Question: "When?", NoProposal: true}, kind: "nothing to propose",
			want: []string{`don't ask about it with AskUserQuestion; tell your human, in one line, that their agent found nothing to propose for it, and call rapt_answer_left with thread ` + thread + ` and the question`},
			not:  []string{"Ask your human about them", "I'll type it", "Let my agent propose", "picking an option"}},
		{name: "nothing to propose, not in the code", left: Left{N: 1, Question: "Which metric?", NotFound: true, NoProposal: true}, kind: "nothing to propose",
			want: []string{"found nothing to propose for it"},
			not:  []string{"Ask your human about them", "Not in code", "Let my agent propose"}},
		{name: "no proposal sent", left: Left{N: 1, Question: "When?", ProposalAsked: true}, kind: "no proposal sent",
			want: []string{"If the rapt-research subagent you started for it is still running, your agent is still proposing: wait until it has finished, then call rapt_draft_status with thread " + thread + " again.",
				"don't ask about it with AskUserQuestion, and don't ask your agent again; tell your human, in one line, that their agent sent no proposal for it, and call rapt_answer_left with thread " + thread + " and the question"},
			not: []string{"Ask your human about them", "I'll type it", "Let my agent propose", "rapt_propose", "picking an option", "found nothing to propose"}},
		{name: "no proposal sent, not in the code", left: Left{N: 1, Question: "Which metric?", NotFound: true, ProposalAsked: true}, kind: "no proposal sent",
			want: []string{"sent no proposal for it"},
			not:  []string{"Ask your human about them", "Not in code", "Let my agent propose"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if k := c.left.kind(); k != c.kind {
				t.Fatalf("kind %q, want %q", k, c.kind)
			}
			line := leftLine(thread, []Left{c.left})
			for _, w := range append(c.want, "Q1 ("+c.kind+"): ", "never pass on their words", "Never answer one yourself",
				"If your human declines or cancels rapt's dialog to type in, don't open it again on your own: tell them, in one line, that they can type it later in rapt's inbox, or say \"send it as it is\". If they want to send it as it is, call rapt_answer_left with dont_know for each one left.") {
				if !strings.Contains(line, w) {
					t.Errorf("missing %q in:\n%s", w, line)
				}
			}
			for _, w := range append(c.not, "Don't know") {
				if strings.Contains(line, w) {
					t.Errorf("has %q in:\n%s", w, line)
				}
			}
		})
	}
}
