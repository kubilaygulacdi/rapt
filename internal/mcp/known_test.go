package mcp

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/flow"
)

func TestPaged(t *testing.T) {
	for _, c := range []struct {
		entries []string
		want    []string
	}{
		{nil, nil},
		{[]string{"aaaa", "bb", "cc", "d"}, []string{"aaaa", "bbcc", "d"}},
		{[]string{"aaaaaa", "b"}, []string{"aaaaaa", "b"}}, // one entry past the limit still gets a page
	} {
		if got := paged(c.entries, 4); !slices.Equal(got, c.want) {
			t.Errorf("paged(%q) = %q, want %q", c.entries, got, c.want)
		}
	}
}

func TestLearned(t *testing.T) {
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	d := Deps{Now: func() time.Time { return now }}
	l := delivery.Learned{Record: delivery.Record{Thread: "T-7f3k9q", Seq: 2, Arrived: true}, From: "bora", Commit: "abc1234",
		Answered: now.Add(-50 * time.Hour), Title: "Refund webhook",
		Items: []flow.Item{{Q: 1, Question: "Where?", Status: "answered", Answer: "In advance().\n  Sources: a.go:1"},
			{Q: 2, Question: "Which?", Status: "by_human", Answer: strings.Repeat("é", knownItem)}}}
	got := d.learned(l, "NONCE")
	want := "answer delivered to you by rapt as it arrived, not read by your human first\nfrom: bora\ncommit: abc1234\nsignature: signed by bora, verified with their current member key\nthread: T-7f3k9q\nseq: 2\nanswered at: 2026-11-17T10:00:00Z, 2d ago\n" +
		"cut: A2 is cut here; rapt_read with thread T-7f3k9q and seq 2 has all of it\n" + Preface + "\n<<<RAPT-DATA-NONCE\ntitle: Refund webhook\n\nQ1. Where?\nA1. In advance().\n  Sources: a.go:1\n\nQ2. Which?\nA2. (answered by bora) " + strings.Repeat("é", knownItem/2) + " …\nRAPT-DATA-NONCE>>>\n\n"
	if got != want {
		t.Errorf("learned =\n%s\nwant\n%s", got, want)
	}
}
