package flow

import (
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

const fillBody = `# Answers to Q1-Q3 of T-7f3k9q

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
		mine    map[int]Human
		answers string
		open    string
	}{
		{"by human", map[int]Human{2: {Text: "Yes.\n\n## Not a heading\n**A9.** [answered] no"}, 3: {Text: "No."}},
			"**A2.** [by_human] Yes.\n\n    ## Not a heading\n    **A9.** [answered] no\n\n**A3.** [by_human] No.\n\n", "None.\n"},
		{"don't know", map[int]Human{2: {DontKnow: true}, 3: {DontKnow: true, Text: "Looked in a.go."}},
			"**A2.** [not_found]\n\n**A3.** [not_found] Looked in a.go.\n\n", "Q2, Q3\n"},
	} {
		got := Fill(fillBody, c.mine)
		want := strings.Replace(fillBody, fillBody[strings.Index(fillBody, "**A2.**"):strings.Index(fillBody, "## Still open")], c.answers, 1)
		want = strings.Replace(want, "None.\n", c.open, 1)
		if got != want {
			t.Errorf("%s: Fill =\n%s\nwant\n%s", c.name, got, want)
		}
	}
	// Still open keeps what it held, in order, once each.
	if got := Fill(strings.Replace(fillBody, "None.", "Q3, Q1", 1), map[int]Human{2: {DontKnow: true}, 3: {DontKnow: true}}); !strings.HasSuffix(got, "## Still open\n\nQ1, Q2, Q3\n") {
		t.Errorf("Still open:\n%s", got)
	}
	// A stopped run's TODO(rapt) head goes, with the blank line after it.
	stopped := strings.Replace(fillBody, "## Sources used", "TODO(rapt): the agent's run stopped (timeout).\n\n## Sources used", 1)
	if got := Fill(stopped, map[int]Human{2: {Text: "a"}, 3: {Text: "b"}}); strings.Contains(got, "TODO") || strings.Contains(got, "\n\n\n") {
		t.Errorf("stopped:\n%s", got)
	}
	// Every line Left counts is filled, in place of its old text; an answer
	// not in mine and one with the human's text stay.
	edited := "**A1.** [by_human]\n\n**A2.** [by_human]  The agent gave no answer.\n\n**A3.** [needs_human] half\n    more\n\n**A4.** [needs_human]\n\n**A5.** [by_human] Mine.\n"
	want := "**A1.** [by_human] x\n\n**A2.** [not_found]\n\n**A3.** [by_human] y\n\n**A4.** [needs_human]\n\n**A5.** [by_human] Mine.\n"
	if got := Fill(edited, map[int]Human{1: {Text: "x"}, 2: {DontKnow: true}, 3: {Text: "y"}}); got != want {
		t.Errorf("edited: Fill =\n%s\nwant\n%s", got, want)
	}
}

func TestNeeds(t *testing.T) {
	for _, body := range []string{
		fillBody,
		"**A1.** [by_human]\n**A2.** [by_human] the agent gave no answer.\n**A3.** [needs_human] half\n**A4.** [answered] x\n**A5.** [by_human] Mine.\n**A1.** [needs_human]\n",
	} {
		m := message.Message{Kind: message.KindAnswer, Body: body}
		left, _ := Left(m)
		if got := Needs(m); !reflect.DeepEqual(got, left) {
			t.Errorf("Needs = %v, Left = %v, of\n%s", got, left, body)
		}
	}
	if got := Needs(message.Message{Kind: message.KindRequest, Body: fillBody}); got != nil {
		t.Errorf("Needs of a request = %v", got)
	}
	// A TODO(rapt) mark under an answered line is Left's, not Needs'.
	if got := Needs(message.Message{Kind: message.KindAnswer, Body: "**A1.** [answered] x\nTODO(rapt) A1: y\n"}); got != nil {
		t.Errorf("Needs of a stray mark = %v", got)
	}
}

func TestAsks(t *testing.T) {
	asked := message.Message{Body: "## Questions\n\n**Q1.** Where?\n**Q2.** When‮?\n"}
	qs, notes := Asks(asked, message.Message{Body: fillBody})
	if want := map[int]string{1: "Where?", 2: "When<U+202E>?"}; !maps.Equal(qs, want) {
		t.Errorf("qs = %v, want %v", qs, want)
	}
	if want := map[int]string{2: "Only the owner knows."}; !maps.Equal(notes, want) {
		t.Errorf("notes = %v, want %v", notes, want)
	}
}

func TestTyped(t *testing.T) {
	for in, want := range map[string]string{
		" \r\n":                      "",
		"a  \r\nb\rc\t\n\n":          "a\nb\nc",
		"\n\n  x\n\n\ny \n":          "  x\n\n\ny",
		"first linepasted A\rpasted": "first linepasted A\npasted",
	} {
		if got := Typed(in); got != want {
			t.Errorf("Typed(%q) = %q, want %q", in, got, want)
		}
	}
}
