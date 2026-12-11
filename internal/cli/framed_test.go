package cli

import (
	"strings"
	"testing"
)

// framedIn checks that word, the hub's or its git server's, is in s, a
// result an agent reads, only inside rapt's data frame.
func framedIn(t *testing.T, name, s, word string) {
	t.Helper()
	start, end := strings.Index(s, "<<<RAPT-DATA-"), strings.LastIndex(s, "RAPT-DATA-")
	if start < 0 || end <= start || !strings.Contains(s[start:end], word) || strings.Contains(s[:start]+s[end:], word) {
		t.Errorf("%s: the hub's text is not framed:\n%s", name, s)
	}
}
