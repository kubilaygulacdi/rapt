package mcp

import (
	"strings"
	"testing"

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
	for _, c := range []struct {
		me   string
		ok   bool
		want string
	}{
		{"ada", true, "T-7f3k9q  open  documents with core-api, opened by you\n  seq 1: your document\n  seq 2: a document from cem\n"},
		{"bora", true, "T-7f3k9q  open  documents with core-api, opened by ada\n  seq 1: a document from ada\n  seq 2: a document from cem\n"},
		{"cem", false, ""},
	} {
		if s, ok := documentStatus(th, c.me, []string{"bora"}); ok != c.ok || s != c.want {
			t.Errorf("%s: %q, %v; want %q, %v", c.me, s, ok, c.want, c.ok)
		}
	}
	if s, _ := documentStatus(th, "bora", []string{"bora"}); strings.Contains(s, "RAPT-DATA") {
		t.Error("rapt_status shows a message's text")
	}
}
