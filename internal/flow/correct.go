package flow

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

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

// maxReason is the most bytes of an owner's reason a correction carries.
const maxReason = 500

// Correction is a correction an owner of the project asked for, before
// its answers are drafted: Of, the answer it corrects, the latest valid
// answer of the thread to Asked; Qs, the questions of Of it corrects; Why,
// the owner's reason, one line.
type Correction struct {
	Of    message.Message
	Asked message.Message
	Qs    []int
	Why   string
}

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

// Correcting checks that I may correct the answer at seq of thread, seq 0
// for its latest, and returns the correction of qs, its questions, all of
// them with none: I own the thread's project; the thread is not closed;
// no request or follow-up waits for an answer, which corrects nothing
// that answer could not; the answer is a valid answer of the thread, the
// latest to what it replies to; and qs are questions it answered. why,
// the owner's reason, is one line of at most maxReason bytes.
func (f *Flow) Correcting(thread string, seq int, qs []int, why string) (Correction, error) {
	c, err := f.correcting(thread, seq, qs, why)
	if err != nil {
		return Correction{}, fmt.Errorf("no correction can be made: %w", err)
	}
	return c, nil
}

func (f *Flow) correcting(thread string, seq int, qs []int, why string) (Correction, error) {
	why = strings.Join(strings.Fields(why), " ")
	switch {
	case !message.ValidThreadID(thread):
		return Correction{}, fmt.Errorf("%.20q is not a thread id", thread)
	case why == "":
		return Correction{}, fmt.Errorf("say why the answer is wrong: the reason goes in the correction")
	case len(why) > maxReason:
		return Correction{}, fmt.Errorf("the reason is %d bytes: keep it to %d", len(why), maxReason)
	case Printable(why) != why:
		return Correction{}, fmt.Errorf("the reason holds a character a terminal does not show as written: remove it")
	}
	dir, msgs, err := f.Thread(thread)
	if err == nil && dir == "" {
		err = fmt.Errorf("thread %s has no valid request on the hub", thread)
	}
	if err != nil {
		return Correction{}, err
	}
	valid := checked(msgs)
	owners, err := f.owners(valid[0].To.Project)
	switch {
	case err != nil:
		return Correction{}, err
	case !slices.Contains(owners, f.Me.Handle):
		return Correction{}, fmt.Errorf("you (%s) are not an owner of %s, which thread %s asks", f.Me.Handle, valid[0].To.Project, thread)
	case slices.ContainsFunc(valid, func(x message.Message) bool { return x.Kind == message.KindClose }):
		return Correction{}, fmt.Errorf("thread %s is closed", thread)
	}
	if q := unanswered(valid); q.ID != "" {
		return Correction{}, fmt.Errorf("thread %s has a %s at seq %d that waits for an answer: answer it first; that answer can say what changed", thread, q.Kind, q.Seq)
	}
	var of message.Message
	for _, x := range valid {
		if x.Kind == message.KindAnswer && (seq == 0 || x.Seq == seq) {
			of = x
		}
	}
	if of.ID == "" {
		if seq == 0 {
			return Correction{}, fmt.Errorf("thread %s has no valid answer to correct", thread)
		}
		return Correction{}, fmt.Errorf("thread %s has no valid answer at seq %d", thread, seq)
	}
	for _, x := range valid {
		if x.Kind == message.KindAnswer && x.Seq > of.Seq && x.InReplyTo == of.InReplyTo {
			return Correction{}, fmt.Errorf("the answer at seq %d was corrected at seq %d already: correct that one", of.Seq, x.Seq)
		}
	}
	_, asked := About(of, msgs)
	answered := slices.Sorted(maps.Keys(of.Answers))
	if len(qs) == 0 {
		qs = answered
	}
	qs = slices.Compact(slices.Sorted(slices.Values(qs)))
	for _, q := range qs {
		if !slices.Contains(answered, q) {
			return Correction{}, fmt.Errorf("the answer at seq %d does not answer Q%d; it answers %s", of.Seq, q, qList(answered))
		}
	}
	return Correction{Of: of, Asked: asked, Qs: qs, Why: why}, nil
}

// qList is qs as "Q1, Q2".
func qList(qs []int) string {
	var s []string
	for _, q := range qs {
		s = append(s, fmt.Sprint("Q", q))
	}
	return strings.Join(s, ", ")
}

// AgentCorrect drafts c, a correction Correcting returned, from r, a run
// on the snapshot at r.Commit with an answer for each of c.Qs: the answer
// AgentReply would draft to those questions of c.Asked, with the
// correction's section (CorrectionBody), replying to c.Asked. It fails if
// c no longer holds on the hub: the answer it corrects is no longer the
// latest, or something now waits for an answer.
func (f *Flow) AgentCorrect(c Correction, r AgentRun, now time.Time) (message.Message, error) {
	cur, err := f.Correcting(c.Of.Thread, c.Of.Seq, c.Qs, c.Why)
	if err == nil && cur.Of.ID != c.Of.ID {
		err = fmt.Errorf("thread %s changed: the answer at seq %d is no longer the one to correct", c.Of.Thread, c.Of.Seq)
	}
	var m message.Message
	if err == nil {
		m, _, err = f.next(c.Of.Thread, message.KindAnswer, CorrectionBody(cur, r.Commit, r.Answers), now)
	}
	if err == nil {
		err = f.keepNotes(cur.Asked, r.Answers)
	}
	if err != nil {
		return m, err
	}
	m.InReplyTo, m.Ref = cur.Asked.ID, message.Ref{Project: cur.Asked.To.Project, Commit: r.Commit}
	m.Agent, m.TranscriptSHA256 = r.Agent, r.TranscriptSHA256
	return f.save(m)
}

// CorrectionBody is AnswerBody for c's questions of c.Asked, from the
// answers at commit, with the "## Correction" section after its title:
// CorrectionLine and "Why: " with c's reason, on one line.
func CorrectionBody(c Correction, commit string, answers []AgentAnswer) string {
	q := c.Asked
	q.Questions = c.Qs
	body := AnswerBody(q, commit, answers, "")
	title, rest, _ := strings.Cut(body, "\n\n")
	return fmt.Sprintf("%s\n\n## %s\n\n%s\nWhy: %s\n\n%s", title, CorrectionHead, CorrectionLine(c.Of.Seq, c.Qs), c.Why, rest)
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
		return fmt.Errorf("%s answered that %s already, at seq %d: this draft would land as a second answer to it. Discard it; to correct that answer, ask your agent to correct it", earlier.From, cmp.Or(kindOf(valid, m.InReplyTo), "message"), earlier.Seq)
	case !ok && earlier.ID == "":
		return fmt.Errorf("its %q section says it corrects an answer, but no answer of the thread replies to what it replies to", "## "+CorrectionHead)
	case !ok && slices.ContainsFunc(slices.Collect(maps.Keys(m.Answers)), func(q int) bool { _, a := earlier.Answers[q]; return !a }):
		return fmt.Errorf("it answers %s, but the answer at seq %d it corrects answered only %s: a correction answers only questions that answer did", qList(slices.Sorted(maps.Keys(m.Answers))), earlier.Seq, qList(slices.Sorted(maps.Keys(earlier.Answers))))
	case !ok:
		return fmt.Errorf("its %q section must name the answer it corrects, seq %d, and the questions it answers: %q", "## "+CorrectionHead, earlier.Seq, CorrectionLine(earlier.Seq, slices.Sorted(maps.Keys(m.Answers))))
	}
	if q := unanswered(valid); q.ID != "" {
		return fmt.Errorf("the %s at seq %d waits for an answer: answer it first; a correction goes only when nothing waits", q.Kind, q.Seq)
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

// Incoming returns thread's messages as Thread checked them, if its valid
// request asks a project I own now: what my own agent may read of a thread
// asked of me (rapt_read_incoming). mine is false, and msgs nil, for a
// thread whose project I don't own; err is a read's, which can quote the
// hub. A thread of documents is refused: an agent reads a document only
// once its person gave it in rapt, through rapt_read (docs/design.md §6).
func (f *Flow) Incoming(thread string) (msgs []Msg, mine bool, err error) {
	if !message.ValidThreadID(thread) {
		return nil, false, fmt.Errorf("%.20q is not a thread id", thread)
	}
	dir, msgs, err := f.Thread(thread)
	if err == nil && dir == "" {
		err = fmt.Errorf("thread %s has no valid request on the hub", thread)
	}
	if err == nil && checked(msgs)[0].Kind == message.KindDocument {
		err = fmt.Errorf("thread %s is a thread of documents: your agent reads a document only once you gave it to them in rapt (Give to agent), with rapt_read", thread)
	}
	var owners []string
	if err == nil {
		owners, err = f.owners(checked(msgs)[0].To.Project)
	}
	if err != nil || !slices.Contains(owners, f.Me.Handle) {
		return nil, false, err
	}
	return msgs, true, nil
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
