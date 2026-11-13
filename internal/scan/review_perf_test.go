package scan

// Regression tests from the independent review of PR #13: one long line with
// many candidates must scan in linear time (§5.2).

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// upTo repeats gen(i)+sep until the text is n bytes long.
func upTo(n int, gen func(i int) string, sep string) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		b.WriteString(gen(i))
		b.WriteString(sep)
	}
	return b.String()[:n]
}

func bestOf3(msg string) time.Duration {
	best := time.Hour
	for range 3 {
		start := time.Now()
		Scan(msg)
		best = min(best, time.Since(start))
	}
	return best
}

// assertLinear fails when 4 times the input (two doublings) costs 8 times
// the time or more: linear is about 4, quadratic about 16. A ratio, not a
// time, so it holds on slow CI machines and under -race; one doubling
// against 4x is too close to tell a quadratic term diluted by linear work.
func assertLinear(t *testing.T, name string, mk func(n int) string) {
	t.Helper()
	small, big := bestOf3(mk(64<<10)), bestOf3(mk(256<<10))
	ratio := float64(big) / float64(small)
	t.Logf("%s: 64 KiB %v, 256 KiB %v, ratio %.1f (linear ~4)", name, small, big, ratio)
	if ratio >= 8 {
		t.Errorf("%s: 4x the input takes %.1fx the time (256 KiB in %v): superlinear", name, ratio, big)
	}
}

func jsonUsers(n int) string {
	user := func(i int) string {
		return fmt.Sprintf(`{"id":%d,"email":"user%d@corp-mail.io","last_ip":"81.2.%d.%d"}`, i, i, i%250+1, i%200+1)
	}
	return "[" + upTo(n-1, user, ",")
}

// The overlap check, the column count and the email look-back once ran
// from the line start for every candidate.
func TestReviewPerfManyFlagsOnOneLine(t *testing.T) {
	assertLinear(t, "minified JSON users", jsonUsers)
	assertLinear(t, "public IPs, one line", func(n int) string {
		return upTo(n, func(i int) string { return fmt.Sprintf("81.2.%d.%d", i%250+1, i%200+1) }, " ")
	})
}

func TestReviewPerfEmailBackscan(t *testing.T) {
	assertLinear(t, "emails after a URL", func(n int) string {
		return "https://x.io/," + upTo(n-14, func(int) string { return "a@b.co" }, ",")
	})
}
