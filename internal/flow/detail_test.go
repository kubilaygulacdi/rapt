package flow_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

// TestDetailFlagged: the scanner reads an answer's detail as it reads its
// text, and a gate shows a flagged detail line in full, though the short
// view only counts the detail's lines.
func TestDetailFlagged(t *testing.T) {
	q := message.Message{Thread: "T-7f3k9q", Kind: message.KindRequest, Questions: []int{1}}
	body := flow.AnswerBody(q, "4d5e6f7a8b9c", []flow.AgentAnswer{{ID: "Q1", Status: "answered", Answer: "It posts JSON.", Sources: []string{"src/hook.go:4"},
		Detail: "fields: id, amount_cents\nexample:\n  api_key = \"Zx9Qw3Er7Ty1Ui5Op2AsDf\"\n  contact: " + "bora" + "@" + "refunds.internal"}}, "")
	var ns []int
	for _, f := range scan.Scan(body) {
		ns = append(ns, f.Line)
	}
	var shown []string
	for _, l := range flow.Flagged([]byte(body), ns) {
		shown = append(shown, l.Text)
	}
	for _, want := range []string{`      api_key = "Zx9Qw3Er7Ty1Ui5Op2AsDf"`, "      contact: " + "bora" + "@" + "refunds.internal"} {
		if !slices.Contains(shown, want) {
			t.Errorf("flagged lines %q, want %q in full", shown, want)
		}
	}
	sum := flow.Summary(message.Message{Kind: message.KindAnswer, Body: body}, q, func(h string) string { return h })
	if got := strings.Join(flow.Lay(sum, 200), "\n"); got != "  1. It posts JSON.\n     detail: 4 lines, 120 bytes\n  sources: src/hook.go" {
		t.Errorf("Summary = %q", got)
	}
}
