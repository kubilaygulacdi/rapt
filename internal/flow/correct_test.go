package flow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// thread3 is a request asking Q1 and Q2, Bora's answer to it at seq 2, and
// a body for a correction of that answer's Q1 at seq 3.
func thread3() (req, ans message.Message, corr string) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	req = message.Message{ID: message.NewID(at), Thread: "T-abcdef", Kind: message.KindRequest, Seq: 1, Version: 1, From: "ada",
		To: message.To{Project: "core-api", Owners: []string{"bora"}}, Created: at, Questions: []int{1, 2}, Body: "**Q1.** Where?\n**Q2.** What?\n"}
	ans = message.Message{ID: message.NewID(at.Add(time.Hour)), Thread: req.Thread, Kind: message.KindAnswer, Seq: 2, Version: 1, From: "bora",
		To: req.To, Created: at.Add(time.Hour), InReplyTo: req.ID, Answers: map[int]message.AnswerStatus{1: message.Answered, 2: message.NotFound}}
	return req, ans, correctionBody(ans, req, []int{1}, "Wrong file.", "abcdef1234", []AgentAnswer{{ID: "Q1", Status: "answered", Answer: "In job.go.", Sources: []string{"job.go:4"}}})
}

// correctionBody is a corrected answer's body, as rapt drafted one: of
// the answer of, to qs of asked, with why, from answers at commit.
func correctionBody(of, asked message.Message, qs []int, why, commit string, answers []AgentAnswer) string {
	asked.Questions = qs
	title, rest, _ := strings.Cut(AnswerBody(asked, commit, answers, ""), "\n\n")
	return fmt.Sprintf("%s\n\n## %s\n\n%s\nWhy: %s\n\n%s", title, CorrectionHead, CorrectionLine(of.Seq, qs), why, rest)
}

// TestCorrectionGate: the gate's check of an answer against its thread.
// One that replies to what an earlier answer replied to is a correction:
// it must say so, naming that answer and its own questions, and may go
// only while nothing waits for an answer. One that says it corrects must
// be one. A plain first answer passes.
func TestCorrectionGate(t *testing.T) {
	req, ans, body := thread3()
	at := ans.Created.Add(time.Hour)
	draft := func(body string, qs ...int) message.Message {
		m := message.Message{ID: message.NewID(at), Thread: req.Thread, Kind: message.KindAnswer, Seq: 3, Version: 1, From: "bora", To: req.To, Created: at,
			InReplyTo: req.ID, Answers: map[int]message.AnswerStatus{}, Body: body}
		for _, q := range qs {
			m.Answers[q] = message.Answered
		}
		return m
	}
	only1 := ans // an answer that answered Q1 alone
	only1.Answers = map[int]message.AnswerStatus{1: message.Answered}
	both := correctionBody(ans, req, []int{1, 2}, "Both wrong.", "abcdef1234", []AgentAnswer{
		{ID: "Q1", Status: "answered", Answer: "In job.go.", Sources: []string{"job.go:4"}}, {ID: "Q2", Status: "answered", Answer: "None.", Sources: []string{"job.go:5"}}})
	followup := message.Message{ID: message.NewID(at.Add(-time.Minute)), Thread: req.Thread, Kind: message.KindFollowup, Seq: 3, From: "ada", InReplyTo: ans.ID, Questions: []int{3}}
	for _, c := range []struct {
		name  string
		m     message.Message
		valid []message.Message
		want  string
	}{
		{"first answer", draft("plain\n", 1), []message.Message{req}, ""},
		{"correction", draft(body, 1), []message.Message{req, ans}, ""},
		{"second plain answer", draft("plain\n", 1), []message.Message{req, ans}, "bora answered that request already, at seq 2: this draft would land as a second answer to it"},
		{"says it corrects, corrects nothing", draft(body, 1), []message.Message{req}, "says it corrects an answer, but no answer of the thread replies to what it replies to"},
		{"wrong questions", draft(body, 1, 2), []message.Message{req, ans}, `must name the answer it corrects, seq 2, and the questions it answers: "This corrects the answer at seq 2 to Q1, Q2."`},
		{"a follow-up waits", draft(body, 1), []message.Message{req, ans, followup}, "the followup at seq 3 waits for an answer: a correction goes only when nothing waits"},
		{"both questions", draft(both, 1, 2), []message.Message{req, ans}, ""},
		{"a question that answer never answered", draft(both, 1, 2), []message.Message{req, only1},
			"it answers Q1, Q2, but the answer at seq 2 it corrects answered only Q1: a correction answers only questions that answer did"},
	} {
		err := correction(c.m, c.valid)
		if got := ""; err != nil && !strings.Contains(err.Error(), c.want) || err == nil && c.want != "" || c.want == "" && err != nil {
			if err != nil {
				got = err.Error()
			}
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// TestCorrects: a corrected answer is one only when the thread and its
// own section agree; Says reads the section; the short view shows its two
// lines, never counted as text it hides.
func TestCorrects(t *testing.T) {
	req, ans, body := thread3()
	m := ans
	m.ID, m.Seq, m.Body, m.Answers = message.NewID(ans.Created.Add(time.Hour)), 3, body, map[int]message.AnswerStatus{1: message.Answered}
	if !strings.HasPrefix(body, "# Answers to Q1 of T-abcdef\n\n## Correction\n\nThis corrects the answer at seq 2 to Q1.\nWhy: Wrong file.\n\n## Sources used\n") {
		t.Errorf("the correction's body:\n%s", body)
	}
	if seq, qs, ok := Says(m); !ok || seq != 2 || len(qs) != 1 || qs[0] != 1 {
		t.Errorf("Says: %d %v %v", seq, qs, ok)
	}
	if of, ok := Corrects(m, []message.Message{req, ans, m}); !ok || of.ID != ans.ID {
		t.Errorf("Corrects: %v", ok)
	}
	if _, ok := Corrects(m, []message.Message{req, m}); ok {
		t.Error("a correction of no answer is one")
	}
	plain := m
	plain.Body = "plain\n"
	if _, ok := Corrects(plain, []message.Message{req, ans, plain}); ok {
		t.Error("an answer that does not say it corrects is one")
	}
	other := m
	other.Answers = map[int]message.AnswerStatus{1: message.Answered, 2: message.Answered}
	if _, ok := Corrects(other, []message.Message{req, ans, other}); ok {
		t.Error("an answer whose section names other questions is one")
	}
	// Its section and its answers agree, but the answer it names never
	// answered Q2: no correction of it.
	only1 := ans
	only1.Answers = map[int]message.AnswerStatus{1: message.Answered}
	wide := m
	wide.Answers = map[int]message.AnswerStatus{1: message.Answered, 2: message.Answered}
	wide.Body = strings.Replace(body, "seq 2 to Q1.", "seq 2 to Q1, Q2.", 1)
	if _, ok := Corrects(wide, []message.Message{req, ans, wide}); !ok {
		t.Error("a correction of both questions the answer answered is none")
	}
	if _, ok := Corrects(wide, []message.Message{req, only1, wide}); ok {
		t.Error("a correction of a question the answer never answered is one")
	}
	sum := Summary(m, req, names)
	if got := laid(sum, 80); !strings.HasPrefix(got, "  This corrects the answer at seq 2 to Q1.\n  Why: Wrong file.\n  1. Where? — In job.go.") {
		t.Errorf("the short view:\n%s", got)
	}
	if n := Unshown(m, sum, "", 80); n != 0 {
		t.Errorf("the short view hides %d lines of a correction", n)
	}
	// The gates' question says "corrected" as the thread says it, never
	// as the body alone claims.
	msgs := []Msg{{Msg: req}, {Msg: ans}}
	for _, c := range []struct {
		m       message.Message
		msgs    []Msg
		deliver bool
		want    string
	}{
		{m, msgs, false, "Send your corrected answer to Ada (core-api)?"},
		{m, append(msgs, Msg{Msg: m}), true, "Deliver Bora's corrected answer to your agent?"},
		{m, []Msg{{Msg: req}}, true, "Deliver Bora's answer to your agent?"},
		{wide, []Msg{{Msg: req}, {Msg: only1}, {Msg: wide}}, true, "Deliver Bora's answer to your agent?"},
	} {
		if got := AskIn(c.m, c.msgs, c.deliver, names); got != c.want {
			t.Errorf("AskIn: %q, want %q", got, c.want)
		}
	}
	if got := Ask(m, req, true, names); got != "Deliver Bora's answer to your agent?" {
		t.Errorf("Ask, with no thread: %q", got)
	}
}
