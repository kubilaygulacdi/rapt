package flow

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// A corrected answer (docs/design.md §6) is an answer, schema version 1
// unchanged, that replies to the request or follow-up an earlier answer of
// the thread replied to: its statuses replace that answer's for the
// questions it answers. Its body starts, after its title, with a
// "## Correction" section: CorrectionLine, then "Why: " and the owner's
// reason. A reader of the format before corrections reads it as one more
// answer, valid, its section as text.

// CorrectionHead is the heading of a corrected answer's section on what
// it corrects and why.
const CorrectionHead = "Correction"

var correctionRe = regexp.MustCompile(`^This corrects the answer at seq ([0-9]+) to (Q[0-9]+(?:, Q[0-9]+)*)\.$`)

// CorrectionLine is rapt's line under a corrected answer's heading: the
// seq of the answer it corrects and the questions.
func CorrectionLine(seq int, qs []int) string {
	var s []string
	for _, q := range qs {
		s = append(s, fmt.Sprint("Q", q))
	}
	return fmt.Sprintf("This corrects the answer at seq %d to %s.", seq, strings.Join(s, ", "))
}

// Says reads m's "## Correction" section, if its body has one: the seq and
// questions its first line names, and whether that line is CorrectionLine.
func Says(m message.Message) (seq int, qs []int, ok bool) {
	in := false
	for l := range strings.Lines(m.Body) {
		l = strings.TrimSuffix(l, "\n")
		if h, isHead := strings.CutPrefix(l, "## "); isHead {
			if in {
				return 0, nil, false
			}
			in = h == CorrectionHead
			continue
		}
		if !in || l == "" {
			continue
		}
		sm := correctionRe.FindStringSubmatch(l)
		if sm == nil {
			return 0, nil, false
		}
		seq, _ = strconv.Atoi(sm[1])
		for _, q := range strings.Split(sm[2], ", ") {
			n, err := strconv.Atoi(strings.TrimPrefix(q, "Q"))
			if err != nil || strconv.Itoa(n) != strings.TrimPrefix(q, "Q") {
				return 0, nil, false
			}
			qs = append(qs, n)
		}
		return seq, qs, true
	}
	return 0, nil, false
}

// Corrects reports the answer m corrects, of valid, its thread's valid
// messages: m is an answer, the latest valid answer before it replies to
// the message m replies to, m answers only questions that answer answered,
// and m's correction line (Says) names that answer's seq and the questions
// m answers. Only then do a person's view, the gates and the agent call m
// a corrected answer.
func Corrects(m message.Message, valid []message.Message) (of message.Message, ok bool) {
	if m.Kind != message.KindAnswer || m.InReplyTo == "" {
		return message.Message{}, false
	}
	for _, x := range valid {
		if x.Kind == message.KindAnswer && x.Seq < m.Seq && x.InReplyTo == m.InReplyTo && x.ID != m.ID {
			of, ok = x, true
		}
	}
	seq, qs, says := Says(m)
	if !ok || !says || seq != of.Seq || !slices.Equal(qs, slices.Sorted(maps.Keys(m.Answers))) {
		return message.Message{}, false
	}
	for _, q := range qs {
		if _, answered := of.Answers[q]; !answered {
			return message.Message{}, false
		}
	}
	return of, true
}

// CorrectsIn is Corrects over msgs, a thread's messages as Thread checked
// them.
func CorrectsIn(m message.Message, msgs []Msg) (message.Message, bool) {
	return Corrects(m, checked(msgs))
}

// qList is qs as "Q1, Q2".
func qList(qs []int) string {
	var s []string
	for _, q := range qs {
		s = append(s, fmt.Sprint("Q", q))
	}
	return strings.Join(s, ", ")
}

// correction checks m, an answer at the gate, against valid, its thread's
// valid messages: an answer to a message that an earlier answer replied to
// lands as a correction of it, so it must say so (Says, Corrects), and may
// go only while no request or follow-up waits for an answer; one that says
// it corrects must be one.
func correction(m message.Message, valid []message.Message) error {
	if m.Kind != message.KindAnswer {
		return nil
	}
	var earlier message.Message
	for _, x := range valid {
		if x.Kind == message.KindAnswer && x.InReplyTo == m.InReplyTo {
			earlier = x
		}
	}
	_, _, says := Says(m)
	_, ok := Corrects(m, valid)
	switch {
	case earlier.ID == "" && !says:
		return nil
	case !says:
		return fmt.Errorf("%s answered that %s already, at seq %d: this draft would land as a second answer to it. Discard it; to say more, draft a document", earlier.From, cmp.Or(kindOf(valid, m.InReplyTo), "message"), earlier.Seq)
	case !ok && earlier.ID == "":
		return fmt.Errorf("its %q section says it corrects an answer, but no answer of the thread replies to what it replies to", "## "+CorrectionHead)
	case !ok && slices.ContainsFunc(slices.Collect(maps.Keys(m.Answers)), func(q int) bool { _, a := earlier.Answers[q]; return !a }):
		return fmt.Errorf("it answers %s, but the answer at seq %d it corrects answered only %s: a correction answers only questions that answer did", qList(slices.Sorted(maps.Keys(m.Answers))), earlier.Seq, qList(slices.Sorted(maps.Keys(earlier.Answers))))
	case !ok:
		return fmt.Errorf("its %q section must name the answer it corrects, seq %d, and the questions it answers: %q", "## "+CorrectionHead, earlier.Seq, CorrectionLine(earlier.Seq, slices.Sorted(maps.Keys(m.Answers))))
	}
	if q := unanswered(valid); q.ID != "" {
		return fmt.Errorf("the %s at seq %d waits for an answer: a correction goes only when nothing waits. Discard it; to say more, draft a document", q.Kind, q.Seq)
	}
	return nil
}

// kindOf is the kind of the message of valid with id, "" if none.
func kindOf(valid []message.Message, id string) string {
	if i := slices.IndexFunc(valid, func(x message.Message) bool { return x.ID == id }); i >= 0 {
		return string(valid[i].Kind)
	}
	return ""
}

// Replaced reports whether a corrected answer of others (Corrects among
// them), some of a thread's valid messages, later than m, an answer of
// that thread, answers question q again, so m's answer to it no longer
// holds.
func Replaced(m message.Message, q int, others []message.Message) bool {
	return slices.ContainsFunc(others, func(x message.Message) bool {
		_, ok := x.Answers[q]
		_, corrects := Corrects(x, others)
		return ok && corrects && x.Thread == m.Thread && x.Seq > m.Seq
	})
}

// unanswered is the latest request or follow-up of valid that no answer
// of valid replies to; zero if none.
func unanswered(valid []message.Message) (q message.Message) {
	for _, x := range valid {
		answered := slices.ContainsFunc(valid, func(a message.Message) bool { return a.Kind == message.KindAnswer && a.InReplyTo == x.ID })
		if (x.Kind == message.KindRequest || x.Kind == message.KindFollowup) && !answered {
			q = x
		}
	}
	return q
}
