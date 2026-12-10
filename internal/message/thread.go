package message

import (
	"errors"
	"fmt"
	"maps"
	"slices"
)

// State is a thread's state as everyone with the hub sees it. The responder's
// local states (received, drafting, needs_human, awaiting_approval) never
// reach the hub and are not computed here.
type State string

// The hub-visible thread states.
const (
	StateOpen     State = "open"            // the latest questions wait for an answer; a thread of documents, until closed
	StatePartly   State = "partly_answered" // answered, but questions are still open
	StateAnswered State = "answered"        // every question is settled
	StateClosed   State = "closed"          // a close message ended the thread
)

// Thread is the state computed from one thread's messages.
type Thread struct {
	ID       string
	Messages []Message            // the latest version of each seq, by seq
	Asked    int                  // the highest question number so far
	Status   map[int]AnswerStatus // each question's status in the latest answer to it
	Open     []int                // questions not answered or by_human yet, ascending
	State    State
}

// NextSeq returns the seq of the thread's next message.
func (t Thread) NextSeq() int { return len(t.Messages) + 1 }

// NextQuestion returns the number of the thread's next question.
func (t Thread) NextQuestion() int { return t.Asked + 1 }

// NewThread checks one thread's parsed messages, every version in any order,
// and computes its state.
//
//   - Seqs run 1, 2, 3… without gaps; seq 1, and only seq 1, is a request
//     or a document that opens the thread. A thread a document opens holds
//     documents, notes and a close; one a request opens, no document.
//   - A seq's versions run 1, 2, 3…, each superseding the previous version's
//     id, with the same kind and sender. The highest version wins.
//   - Questions are numbered across the thread: each request or follow-up
//     starts after the highest question so far, and an answer's Q<n> (A<n> in
//     its body) refers to an earlier question.
//   - in_reply_to names an earlier message of the thread.
func NewThread(msgs []Message) (Thread, error) {
	if len(msgs) == 0 {
		return Thread{}, errors.New("thread has no messages")
	}
	t, err := newThread(msgs[0].Thread, msgs)
	if err != nil {
		return Thread{}, fmt.Errorf("thread %s: %w", msgs[0].Thread, err)
	}
	return t, nil
}

func newThread(id string, msgs []Message) (Thread, error) {
	t := Thread{ID: id, Status: map[int]AnswerStatus{}}
	seqOf := map[string]int{}             // message id → seq
	versions := map[int]map[int]Message{} // seq → version → message
	for _, m := range msgs {
		switch {
		case m.Thread != id:
			return Thread{}, fmt.Errorf("message %s belongs to thread %s", m.ID, m.Thread)
		case seqOf[m.ID] != 0:
			return Thread{}, fmt.Errorf("message id %s appears twice", m.ID)
		}
		seqOf[m.ID] = m.Seq
		if versions[m.Seq] == nil {
			versions[m.Seq] = map[int]Message{}
		}
		if _, dup := versions[m.Seq][m.Version]; dup {
			return Thread{}, fmt.Errorf("seq %d has two messages at version %d", m.Seq, m.Version)
		}
		versions[m.Seq][m.Version] = m
	}

	waiting, closed := false, false
	for seq := 1; seq <= len(versions); seq++ {
		vs := versions[seq]
		if vs == nil {
			return Thread{}, fmt.Errorf("seq %d is missing", seq)
		}
		var m Message // the latest version so far
		for v := 1; v <= len(vs); v++ {
			cur, ok := vs[v]
			switch {
			case !ok:
				return Thread{}, fmt.Errorf("seq %d has no version %d", seq, v)
			case v > 1 && cur.Supersedes != m.ID:
				return Thread{}, fmt.Errorf("seq %d version %d supersedes %s, not version %d (%s)", seq, v, cur.Supersedes, v-1, m.ID)
			case v > 1 && (cur.Kind != m.Kind || cur.From != m.From):
				return Thread{}, fmt.Errorf("seq %d version %d changes the kind or the sender", seq, v)
			}
			m = cur
		}

		if (seq == 1) != m.Opens() {
			return Thread{}, fmt.Errorf("seq %d is a %s; a thread has one request or one document that opens it, at seq 1", seq, m.Kind)
		}
		if seq > 1 && (m.Kind == KindDocument) != (t.Messages[0].Kind == KindDocument) && m.Kind != KindNote && m.Kind != KindClose {
			return Thread{}, fmt.Errorf("seq %d is %s in a thread opened by %s", seq, m.Kind.A(), t.Messages[0].Kind.A())
		}
		if s, ok := seqOf[m.InReplyTo]; m.InReplyTo != "" && (!ok || s >= seq) {
			return Thread{}, fmt.Errorf("seq %d replies to %s, which is not an earlier message of the thread", seq, m.InReplyTo)
		}
		if len(m.Questions) > 0 {
			if m.Questions[0] != t.Asked+1 {
				return Thread{}, fmt.Errorf("seq %d starts at Q%d, but the next question is Q%d", seq, m.Questions[0], t.Asked+1)
			}
			t.Asked = m.Questions[len(m.Questions)-1]
			waiting = true
		}
		for _, q := range slices.Sorted(maps.Keys(m.Answers)) {
			if q > t.Asked {
				return Thread{}, fmt.Errorf("seq %d answers Q%d, which was never asked", seq, q)
			}
			t.Status[q] = m.Answers[q]
		}
		waiting = waiting && m.Kind != KindAnswer
		closed = closed || m.Kind == KindClose
		t.Messages = append(t.Messages, m)
	}

	for q := 1; q <= t.Asked; q++ {
		if s := t.Status[q]; s != Answered && s != ByHuman {
			t.Open = append(t.Open, q)
		}
	}
	switch {
	case closed:
		t.State = StateClosed
	case t.Messages[0].Kind == KindDocument: // documents ask no numbered questions
		t.State = StateOpen
	case waiting:
		t.State = StateOpen
	case len(t.Open) > 0:
		t.State = StatePartly
	default:
		t.State = StateAnswered
	}
	return t, nil
}
