package flow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

func TestEarlierList(t *testing.T) {
	day := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	req := message.Message{Kind: message.KindRequest, Body: "# Refund webhook\n\n## Questions\n\n**Q1.** Where does a refund change state?\n"}
	at := func(n int, text string) earlier {
		return earlier{"Refund webhook", message.Message{Kind: message.KindAnswer, Thread: fmt.Sprintf("T-aaaaa%d", n), From: "bora", Created: day.AddDate(0, 0, n),
			Ref: message.Ref{Commit: "abcdef1234"}, Body: "## Answers\n\n**A1.** [answered] " + text + "\n"}, []message.Message{req}}
	}
	if got := list(nil); got != "" {
		t.Errorf("list(nil) = %q", got)
	}
	got := list([]earlier{at(1, "In advance(). More."), at(3, "In step().")})
	want := "\"Refund webhook\" in T-aaaaa3, answered 2026-11-13 at abcdef1 by bora:\n  Q1 Where does a refund change state? → In step().\n" +
		"\"Refund webhook\" in T-aaaaa1, answered 2026-11-11 at abcdef1 by bora:\n  Q1 Where does a refund change state? → In advance().\n"
	if got != want {
		t.Errorf("list =\n%s\nwant\n%s", got, want)
	}
	var many []earlier
	for n := range maxEarlier + 2 {
		many = append(many, at(n, "x."))
	}
	if got := list(many); strings.Count(got, " in T-") != maxEarlier || !strings.HasSuffix(got, "And 2 older answers, not listed.\n") {
		t.Errorf("list of %d =\n%s", len(many), got)
	}
	long := []earlier{at(1, strings.Repeat("y", 70)+"."), at(2, "z.")}
	big := at(2, "z.")
	big.m.Body = "## Answers\n\n" + strings.Repeat("**A1.** [answered] z.\n", 200)
	long[1] = big
	if got := list(long); strings.Count(got, " in T-") != 1 || !strings.HasSuffix(got, "And 1 older answer, not listed.\n") {
		t.Errorf("list past %d bytes =\n%s", maxEarlierBytes, got)
	}
	if got := list([]earlier{big}); len(got) > maxEarlierBytes+300 || !strings.HasSuffix(got, "\n  …\n") {
		t.Errorf("one answer of %d bytes is not cut:\n%.300s", len(got), got)
	}
	titled := at(1, "x.")
	titled.title = strings.Repeat("t", 10<<10)
	if got := list([]earlier{titled}); len(got) > 300 || !strings.Contains(got, "\"ttttt") {
		t.Errorf("a long title is not cut (%d bytes)", len(got))
	}
}
