package mcp

import (
	"regexp"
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
	l := delivery.Learned{Record: delivery.Record{Thread: "T-7f3k9q", Seq: 2, Arrived: true, Delivered: now.Add(-50 * time.Hour)}, From: "bora", Commit: "abc1234",
		Title: "Refund webhook",
		Items: []flow.Item{{Q: 1, Question: "Where?", Status: "answered", Answer: "In advance().\n  Sources: a.go:1"},
			{Q: 2, Question: "Which?", Status: "by_human", Answer: strings.Repeat("é", knownItem)},
			{Q: 3, Question: "", Status: "not_found", Answer: ""},
			{Q: 4, Question: "Why?", Status: "not_found", Answer: "\n    Looked in src/."},
			{Q: 5, Question: "How?", Status: "answered", Answer: "\n    By hand."}}}
	got := d.learned(nil, l, "NONCE")
	want := "answer delivered to you by rapt as it arrived, not read by your human first\nnumber: seq 2 of thread T-7f3k9q\nfrom: bora\ncommit: abc1234\nsignature: signed by bora, verified with their current member key\ndelivered at: 2026-11-17T10:00:00Z, 2d ago\n" +
		Preface + "\n<<<RAPT-DATA-NONCE\ntitle: Refund webhook\n\nQ1. Where?\nA1. In advance().\n  Sources: a.go:1\n\nQ2. Which?\nA2. (answered by bora) " + strings.Repeat("é", knownItem/2) + " …\n\nQ3.\nA3. (not found)\n\nQ4. Why?\nA4. (not found)\n    Looked in src/.\n\nQ5. How?\nA5.\n    By hand.\nRAPT-DATA-NONCE>>>\n\n" +
		"cut: A2 is cut here; rapt_read with thread T-7f3k9q and seq 2 has all of it\n\n"
	if got != want {
		t.Errorf("learned =\n%s\nwant\n%s", got, want)
	}
}

// TestLearnedCap: an entry is at most knownPage bytes as the agent reads
// it, however long its answers, and however much Printable grows them.
func TestLearnedCap(t *testing.T) {
	d := Deps{Now: time.Now}
	huge := delivery.Learned{Record: delivery.Record{Thread: "T-7f3k9q", Seq: 2}, From: "bora", Title: strings.Repeat("\u202e", 1000)}
	huge.Items = append(huge.Items, flow.Item{Q: 1, Question: strings.Repeat("\u200b", 1000), Status: "answered", Answer: strings.Repeat("a", 247<<10)})
	for q := 2; q <= 40; q++ {
		huge.Items = append(huge.Items, flow.Item{Q: q, Question: "Q?", Status: "answered", Answer: "x" + strings.Repeat("\u202e", 3<<10)})
	}
	got := d.learned(nil, huge, "NONCE")
	if len(got) > knownPage || !strings.Contains(got, "cut: A1 is cut here;") || !strings.Contains(got, "to A40 are not shown here; rapt_read with thread T-7f3k9q and seq 2 has all of it\n") {
		t.Errorf("an entry of %d bytes:\n%.3000s", len(got), got)
	}
	if a := strings.Index(got, "\nA2. "); a < 0 || strings.Index(got[a:], "\n") > knownItem+100 || strings.Count(got, "<U+") != len(regexp.MustCompile(`<U\+[0-9A-F]{4,6}>`).FindAllString(got, -1)) {
		t.Errorf("A2 is not cut at a whole mark:\n%.3000s", got)
	}
	if title, _, _ := strings.Cut(got[strings.Index(got, "\ntitle: ")+1:], "\n"); len(title) > 200 || !strings.Contains(got, "\nQ1. <U+200B>") {
		t.Errorf("the title (%d bytes) or Q1 is not cut to a line:\n%.3000s", len(title), got)
	}
	if q, _, _ := strings.Cut(got[strings.Index(got, "\nQ1. ")+1:], "\n"); len(q) > 500 {
		t.Errorf("Q1 is %d bytes", len(q))
	}
	// Every answer cut, each with its note, and long question numbers.
	notes := delivery.Learned{Record: delivery.Record{Thread: "T-7f3k9q", Seq: 999999}, From: "bora", Title: "Refund webhook"}
	for q := 9000; q < 9040; q++ {
		notes.Items = append(notes.Items, flow.Item{Q: q, Status: "answered", Answer: strings.Repeat("b", knownItem+1)})
	}
	if got := d.learned(nil, notes, "NONCE"); len(got) > knownPage || !strings.Contains(got, "cut: A9000 is cut here;") || !strings.Contains(got, " to A9039 are not shown here;") {
		t.Errorf("an entry of cut answers is %d bytes:\n%s", len(got), got[max(0, len(got)-2000):])
	}
	// Cut answers, then small ones of every size: some fill the entry to
	// the last byte its data may take.
	worst := 0
	for size := 1; size <= 400; size++ {
		e := notes
		e.Items = slices.Clone(notes.Items[:7])
		for q := 9100; q < 9400; q++ {
			e.Items = append(e.Items, flow.Item{Q: q, Status: "answered", Answer: strings.Repeat("c", size)})
		}
		worst = max(worst, len(d.learned(nil, e, "NONCE")))
	}
	if worst > knownPage || worst < knownPage-lastNote-100 {
		t.Errorf("the largest entry is %d bytes, want at most %d and near it", worst, knownPage)
	}
	for _, n := range []int{1, 2, 3, 10} {
		if pages := paged(slices.Repeat([]string{got}, n), knownPage); len(pages) != n {
			t.Errorf("%d capped entries fill %d pages", n, len(pages))
		}
	}
}
