package flow

import (
	"reflect"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

func TestItems(t *testing.T) {
	req := message.Message{Kind: message.KindRequest, Body: "# Refund webhook\n\n## Questions\n\n**Q1.** Where does a refund change state? Give file:line.\n**Q2.** Which fields?\n"}
	fu := message.Message{Kind: message.KindFollowup, Body: "# Follow-up\n\n## Questions\n\n**Q3.** Which are safe?\n"}
	note := message.Message{Kind: message.KindNote, Body: "**Q4.** not a question\n"}
	for _, c := range []struct {
		name, body string
		want       []Item
	}{
		{"agent's answer, sources and detail kept as written", "# Answers to Q1-Q2 of T-7f3k9q\n\n## Answers\n\n**A1.** [answered] In advance().\n    It runs per refund.\n  Sources: src/job.go:40@abc1234\n  Detail:\n    The job locks the row.\n\n    Then it emits.\n\n**A2.** [not_found] No field list.\n\n## Still open\n\nQ2\n",
			[]Item{{1, "Where does a refund change state? Give file:line.", "answered", "In advance().\n    It runs per refund.\n  Sources: src/job.go:40@abc1234\n  Detail:\n    The job locks the row.\n\n    Then it emits."},
				{2, "Which fields?", "not_found", "No field list."}}},
		{"a follow-up's question; a note asks nothing", "## Answers\n\n**A3.** [by_human] Only id and state.\n**A4.** [answered] x\n",
			[]Item{{3, "Which are safe?", "by_human", "Only id and state."}, {4, "", "answered", "x"}}},
		{"no answer lines", "## Answers\n\nnothing\n", nil},
		{"blanks after the status", "## Answers\n\n**A2.** [not_found]  \t\n    Looked in src/.\n", []Item{{2, "Which fields?", "not_found", "\n    Looked in src/."}}},
	} {
		if got := Items(message.Message{Kind: message.KindAnswer, Body: c.body}, []message.Message{req, fu, note}); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: Items =\n%#v\nwant\n%#v", c.name, got, c.want)
		}
	}
}

func TestItemLine(t *testing.T) {
	it := Item{2, "Which refund payload fields does the webhook carry? List them.", "answered", "id, state and amount. More below.\n  Sources: a.go:1"}
	for _, c := range []struct {
		it   Item
		want string
	}{
		{it, "Refund webhook · 3d ago · Q2 Which refund payload fields does the… → id, state and amount."},
		{Item{2, "Which?", "not_found", "No list."}, "Refund webhook · 3d ago · Q2 Which? → not found: No list."},
		{Item{2, "Which?", "by_human", "Only id."}, "Refund webhook · 3d ago · Q2 Which? → answered by bora: Only id."},
		{Item{2, "Which?", "needs_human", ""}, "Refund webhook · 3d ago · Q2 Which? → needs a person"},
	} {
		if got := c.it.Line("Refund webhook", "3d ago", "bora"); got != c.want {
			t.Errorf("Line = %q, want %q", got, c.want)
		}
	}
	if !it.Has("PAYLOAD") || !it.Has("amount") || it.Has("refund webhook") {
		t.Error("Has: wrong")
	}
	for d, want := range map[time.Duration]string{30 * time.Second: "just now", 5 * time.Minute: "5m ago", 3 * time.Hour: "3h ago", 75 * time.Hour: "3d ago"} {
		if got := Age(d); got != want {
			t.Errorf("Age(%v) = %q, want %q", d, got, want)
		}
	}
}
