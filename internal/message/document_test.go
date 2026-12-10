package message

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const documentBody = `# Refund webhook: what checkout-web needs

## What changes

checkout-web stops polling refunds and takes a webhook instead.

## What we ask of core-api

- Call POST /hooks/refund on every state change.
- Sign the body with HMAC-SHA256 in X-Signature.

## Open questions

- Which states do you send?
`

// documents is a thread of documents: Ada's, which opens it, and Bora's
// reply.
func documents() (open, reply Message) {
	open = Message{ID: id(1, 1), Thread: testThread, Kind: KindDocument, Seq: 1, Version: 1, From: "ada",
		To: To{Project: "core-api", Owners: []string{"bora"}}, Created: at(14, 2), Ref: Ref{Project: "checkout-web", Commit: "9c1e2ab"}, Body: documentBody}
	reply = Message{ID: id(2, 1), Thread: testThread, Kind: KindDocument, Seq: 2, Version: 1, From: "bora",
		To: To{Project: "core-api", Owners: []string{"bora"}}, Created: at(15, 40), InReplyTo: open.ID,
		Body: "# Re: refund webhook\n\nWe send pending, paid and failed.\n"}
	return open, reply
}

func TestDocument(t *testing.T) {
	open, reply := documents()
	got, err := Render(open)
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "document.md")
	if *update {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if want := readGolden(t, KindDocument); string(got) != want {
		t.Errorf("Render does not match %s (go test -update rewrites it):\n%s", golden, got)
	}
	for _, m := range []Message{open, reply, with(open, func(m *Message) { m.Ref = Ref{} })} {
		data, err := Render(m)
		if err != nil {
			t.Fatalf("Render seq %d: %v", m.Seq, err)
		}
		if back, err := Parse(data); err != nil || !reflect.DeepEqual(back, m) {
			t.Errorf("Parse(Render(seq %d)) = %+v, %v; want m back", m.Seq, back, err)
		}
	}
	if !open.Opens() || reply.Opens() || !examples()[0].Opens() || examples()[1].Opens() {
		t.Error("Opens: want a request and a document at seq 1 only")
	}
	if ti, ok := Title(open.Body); !ok || ti != "Refund webhook: what checkout-web needs" {
		t.Errorf("Title = %q, %v", ti, ok)
	}
}

func TestDocumentRejects(t *testing.T) {
	open, reply := documents()
	for _, tt := range []struct {
		name    string
		m       Message
		wantErr string
	}{
		{"no title", with(open, func(m *Message) { m.Body = "Refunds.\n" }), `starts with its title, a "# " line`},
		{"title after a blank line", with(open, func(m *Message) { m.Body = "\n# Refunds\n" }), `starts with its title`},
		{"empty title", with(open, func(m *Message) { m.Body = "#  \nRefunds.\n" }), `starts with its title`},
		{"a subheading first", with(open, func(m *Message) { m.Body = "## Refunds\n" }), `starts with its title`},
		{"opens and replies", with(open, func(m *Message) { m.InReplyTo = id(9, 1) }), "cannot have in_reply_to"},
		{"replies to nothing", with(reply, func(m *Message) { m.InReplyTo = "" }), "in_reply_to is missing"},
		{"with questions", with(open, func(m *Message) { m.Questions = []int{1} }), "must have questions only if"},
		{"with answers", with(reply, func(m *Message) { m.Answers = map[int]AnswerStatus{1: Answered} }), "cannot have answers"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Render(tt.m); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Render error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestDocumentThread(t *testing.T) {
	open, reply := documents()
	ex := examples()
	note := with(ex[3], func(m *Message) { m.ID, m.Seq, m.To = id(3, 1), 3, open.To })
	cls := with(ex[4], func(m *Message) { m.ID, m.Seq, m.To, m.InReplyTo = id(3, 1), 3, open.To, "" })
	for _, tt := range []struct {
		name string
		msgs []Message
		want State
	}{
		{"one document", []Message{open}, StateOpen},
		{"a reply", []Message{reply, open}, StateOpen},
		{"a note", []Message{open, reply, note}, StateOpen},
		{"closed", []Message{open, reply, cls}, StateClosed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			th, err := NewThread(tt.msgs)
			if err != nil || th.State != tt.want || len(th.Open) != 0 || th.Asked != 0 {
				t.Errorf("NewThread = state %s, open %v, asked %d, %v; want %s", th.State, th.Open, th.Asked, err, tt.want)
			}
		})
	}
	ans := with(ex[1], func(m *Message) { m.InReplyTo = open.ID })
	for _, tt := range []struct {
		name    string
		msgs    []Message
		wantErr string
	}{
		{"an answer in a thread of documents", []Message{open, ans}, "seq 2 is an answer in a thread opened by a document"},
		{"a document in a thread of questions", []Message{ex[0], with(reply, func(m *Message) { m.InReplyTo = ex[0].ID })}, "seq 2 is a document in a thread opened by a request"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewThread(tt.msgs); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("NewThread error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

// TestNewerKind: a path that is a message's but for a kind this rapt does
// not know says a newer rapt sent it, and keeps its seq.
func TestNewerKind(t *testing.T) {
	l, err := ParsePath("threads/2026/T-7f3k9q/002-sketch.v1.md")
	if !errors.Is(err, ErrNewer) || l.Seq != 2 || l.Kind != "sketch" {
		t.Errorf("ParsePath = %+v, %v; want seq 2 and ErrNewer", l, err)
	}
	if want := `its kind "sketch" is unknown: sent by a newer rapt: run 'rapt update'`; err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
	if _, err := ParsePath("threads/2026/T-7f3k9q/02-sketch.v1.md"); err == nil || errors.Is(err, ErrNewer) {
		t.Errorf("ParsePath of a malformed path = %v, want an error that is not ErrNewer", err)
	}
	if _, err := ParseFile("threads/2026/T-7f3k9q/002-sketch.v1.md", []byte(readGolden(t, KindNote))); !errors.Is(err, ErrNewer) {
		t.Errorf("ParseFile = %v, want ErrNewer", err)
	}
}

func TestKindA(t *testing.T) {
	for k, want := range map[Kind]string{KindAnswer: "an answer", KindRequest: "a request", KindDocument: "a document", "": "a "} {
		if got := k.A(); got != want {
			t.Errorf("%q.A() = %q, want %q", k, got, want)
		}
	}
}
