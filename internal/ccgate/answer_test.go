package ccgate

import (
	"strings"
	"testing"
)

const body = `# Answers to Q1-Q3 of T-7f3k9q

## Sources used

Each at commit abc1234.

- a.go (A1)

## Read first

- a.go, cited by 1 of the answers

## Answers

**A1.** [answered] In advance().
  Sources: a.go:1@abc1234

**A2.** [needs_human]
TODO(rapt) A2: the agent's note: Only the owner knows.
TODO(rapt) A2: change [needs_human] to [by_human] and write your own answer after it.

**A3.** [needs_human]
TODO(rapt) A3: the agent gave no answer.

## Still open

None.
`

func TestFill(t *testing.T) {
	for _, c := range []struct {
		name    string
		mine    map[int]human
		answers string
		open    string
	}{
		{"by human", map[int]human{2: {text: "Yes.\n\n## Not a heading\n**A9.** [answered] no"}, 3: {text: "No."}},
			"**A2.** [by_human] Yes.\n\n    ## Not a heading\n    **A9.** [answered] no\n\n**A3.** [by_human] No.\n\n", "None.\n"},
		{"don't know", map[int]human{2: {dontKnow: true}, 3: {dontKnow: true, text: "Looked in a.go."}},
			"**A2.** [not_found]\n\n**A3.** [not_found] Looked in a.go.\n\n", "Q2, Q3\n"},
	} {
		got := Fill(body, c.mine)
		want := strings.Replace(body, body[strings.Index(body, "**A2.**"):strings.Index(body, "## Still open")], c.answers, 1)
		want = strings.Replace(want, "None.\n", c.open, 1)
		if got != want {
			t.Errorf("%s: Fill =\n%s\nwant\n%s", c.name, got, want)
		}
	}
	// Still open keeps what it held, in order, once each.
	if got := Fill(strings.Replace(body, "None.", "Q3, Q1", 1), map[int]human{2: {dontKnow: true}, 3: {dontKnow: true}}); !strings.HasSuffix(got, "## Still open\n\nQ1, Q2, Q3\n") {
		t.Errorf("Still open:\n%s", got)
	}
	// A stopped run's TODO(rapt) head goes, with the blank line after it.
	stopped := strings.Replace(body, "## Sources used", "TODO(rapt): the agent's run stopped (timeout).\n\n## Sources used", 1)
	if got := Fill(stopped, map[int]human{2: {text: "a"}, 3: {text: "b"}}); strings.Contains(got, "TODO") || strings.Contains(got, "\n\n\n") {
		t.Errorf("stopped:\n%s", got)
	}
}

func TestLines(t *testing.T) {
	for in, want := range map[string]string{
		" \r\n":                      "",
		"a  \r\nb\rc\t\n\n":          "a\nb\nc",
		"\n\n  x\n\n\ny \n":          "  x\n\n\ny",
		"first linepasted A\rpasted": "first linepasted A\npasted",
	} {
		if got := lines(in); got != want {
			t.Errorf("lines(%q) = %q, want %q", in, got, want)
		}
	}
}
