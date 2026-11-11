package message

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestNewThread(t *testing.T) {
	ex := examples()
	req, ans, fup, note, cls := ex[0], ex[1], ex[2], ex[3], ex[4]
	// A second answer, at seq 4, settles Q4 to Q6.
	ans2 := with(ans, func(m *Message) {
		m.ID, m.Seq, m.InReplyTo = id(4, 1), 4, fup.ID
		m.Answers = map[int]AnswerStatus{4: Answered, 5: Answered, 6: ByHuman}
	})
	// Version 2 of the first answer finds Q4 after all.
	ansV2 := with(ans, func(m *Message) {
		m.ID, m.Version, m.Supersedes = id(2, 2), 2, ans.ID
		m.Answers = map[int]AnswerStatus{1: Answered, 2: Answered, 3: ByHuman, 4: Answered}
	})
	ansV3 := with(ansV2, func(m *Message) { m.ID, m.Version, m.Supersedes = id(2, 3), 3, ansV2.ID })

	tests := []struct {
		name      string
		msgs      []Message
		wantState State
		wantOpen  []int
		wantAsked int
		wantIDs   []string // the winning version of each seq
	}{
		{"request only", []Message{req}, StateOpen, []int{1, 2, 3, 4}, 4, []string{req.ID}},
		{"answered but Q4 not found", []Message{req, ans}, StatePartly, []int{4}, 4, []string{req.ID, ans.ID}},
		{"follow-up continues at Q5", []Message{req, ans, fup}, StateOpen, []int{4, 5, 6}, 6, []string{req.ID, ans.ID, fup.ID}},
		{"a note changes nothing", []Message{req, ans, fup, note}, StateOpen, []int{4, 5, 6}, 6, []string{req.ID, ans.ID, fup.ID, note.ID}},
		{"closed", []Message{req, ans, fup, note, cls}, StateClosed, []int{4, 5, 6}, 6, []string{req.ID, ans.ID, fup.ID, note.ID, cls.ID}},
		{"second answer settles all", []Message{req, ans, fup, ans2}, StateAnswered, nil, 6, []string{req.ID, ans.ID, fup.ID, ans2.ID}},
		{"any order", []Message{ans2, fup, req, ans}, StateAnswered, nil, 6, []string{req.ID, ans.ID, fup.ID, ans2.ID}},
		{"highest version wins", []Message{req, ansV2, ans}, StateAnswered, nil, 4, []string{req.ID, ansV2.ID}},
		{"three versions", []Message{ansV3, req, ans, ansV2}, StateAnswered, nil, 4, []string{req.ID, ansV3.ID}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			th, err := NewThread(tt.msgs)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, m := range th.Messages {
				ids = append(ids, m.ID)
			}
			if th.ID != testThread || th.State != tt.wantState || !slices.Equal(th.Open, tt.wantOpen) || th.Asked != tt.wantAsked || !slices.Equal(ids, tt.wantIDs) {
				t.Errorf("got thread %s, state %s, open %v, asked %d, messages %v\nwant state %s, open %v, asked %d, messages %v",
					th.ID, th.State, th.Open, th.Asked, ids, tt.wantState, tt.wantOpen, tt.wantAsked, tt.wantIDs)
			}
			if th.NextSeq() != len(tt.wantIDs)+1 || th.NextQuestion() != tt.wantAsked+1 {
				t.Errorf("NextSeq %d, NextQuestion %d", th.NextSeq(), th.NextQuestion())
			}
		})
	}

	th, _ := NewThread([]Message{req, ans})
	if want := map[int]AnswerStatus{1: Answered, 2: Answered, 3: ByHuman, 4: NotFound}; !reflect.DeepEqual(th.Status, want) {
		t.Errorf("Status = %v, want %v", th.Status, want)
	}
}

func TestNewThreadRejects(t *testing.T) {
	ex := examples()
	req, ans, fup, note := ex[0], ex[1], ex[2], ex[3]
	ansV2 := with(ans, func(m *Message) { m.ID, m.Version, m.Supersedes = id(2, 2), 2, ans.ID })
	tests := []struct {
		name    string
		msgs    []Message
		wantErr string
	}{
		{"empty", nil, "thread has no messages"},
		{"two threads", []Message{req, with(ans, func(m *Message) { m.Thread = "T-0000aa" })}, "belongs to thread T-0000aa"},
		{"same id twice", []Message{req, req}, "appears twice"},
		{"gap in seqs", []Message{req, fup}, "seq 2 is missing"},
		{"no request", []Message{ans}, "seq 1 is missing"},
		{"starts with a note", []Message{with(note, func(m *Message) { m.Seq = 1 })}, "seq 1 is a note"},
		{"second request", []Message{req, with(req, func(m *Message) { m.ID, m.Seq, m.Questions = id(2, 1), 2, []int{5} })}, "seq 2 is a request"},
		{"race at one seq", []Message{req, ans, with(note, func(m *Message) { m.Seq = 2 })}, "seq 2 has two messages at version 1"},
		{"version gap", []Message{req, ans, with(ansV2, func(m *Message) { m.Version = 3 })}, "seq 2 has no version 2"},
		{"version 2 alone", []Message{req, ansV2}, "seq 2 has no version 1"},
		{"wrong supersedes", []Message{req, ans, with(ansV2, func(m *Message) { m.Supersedes = req.ID })}, "supersedes " + req.ID + ", not version 1"},
		{"new version, new sender", []Message{req, ans, with(ansV2, func(m *Message) { m.From = "ada" })}, "changes the kind or the sender"},
		{"follow-up restarts at Q1", []Message{req, ans, with(fup, func(m *Message) { m.Questions = []int{1, 2} })}, "seq 3 starts at Q1, but the next question is Q5"},
		{"follow-up skips a number", []Message{req, ans, with(fup, func(m *Message) { m.Questions = []int{6} })}, "starts at Q6, but the next question is Q5"},
		{"answer to an unasked question", []Message{req, with(ans, func(m *Message) { m.Answers = map[int]AnswerStatus{5: Answered} })}, "answers Q5, which was never asked"},
		{"reply to a later message", []Message{req, with(ans, func(m *Message) { m.InReplyTo = fup.ID }), fup}, "replies to " + fup.ID},
		{"reply to an unknown message", []Message{req, with(ans, func(m *Message) { m.InReplyTo = id(9, 9) })}, "replies to " + id(9, 9)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewThread(tt.msgs)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("NewThread error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}
