package mcp

import (
	"errors"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// TestDocumentStatusOwners: rapt_status shows a thread of documents to its
// opener and to its project's owners on the current card, not to whom its
// messages were once addressed.
func TestDocumentStatusOwners(t *testing.T) {
	old := message.To{Project: "core-api", Owners: []string{"cem"}} // cem owned it when the documents were written
	th := message.Thread{ID: "T-7f3k9q", State: message.StateOpen, Messages: []message.Message{
		{Kind: message.KindDocument, Seq: 1, From: "ada", To: old},
		{Kind: message.KindDocument, Seq: 2, From: "cem", To: old},
	}}
	msgs := []flow.Msg{{Msg: th.Messages[0]}, {Msg: th.Messages[1]}, {Msg: message.Message{Kind: message.KindDocument, From: "eve"}, Err: errors.New("invalid")}}
	msgs[0].Msg.Thread, msgs[1].Msg.Thread = th.ID, th.ID
	for _, c := range []struct {
		me   string
		ok   bool
		want string // with no numbers, each by its thread's id and seq
	}{
		{"ada", true, "T-7f3k9q  open  documents with core-api, opened by you\n  seq 1 of thread T-7f3k9q: your document\n  seq 2 of thread T-7f3k9q: a document from cem\n"},
		{"bora", true, "T-7f3k9q  open  documents with core-api, opened by ada\n  seq 1 of thread T-7f3k9q: a document from ada\n  seq 2 of thread T-7f3k9q: a document from cem\n"},
		{"cem", false, ""},
	} {
		if ok := mine(th, c.me, []string{"bora"}); ok != c.ok {
			t.Errorf("%s: mine = %v, want %v", c.me, ok, c.ok)
		}
		if s := documentStatus(nil, th, msgs, c.me); c.ok && s != c.want {
			t.Errorf("%s: %q; want %q", c.me, s, c.want)
		}
	}
}
