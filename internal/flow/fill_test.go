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

// TestFillNotFound: a [not_found] answer the person writes becomes
// [by_human] with their text, in place of the agent's line, sources and
// detail, and leaves Still open; one they leave out stays as it was.
func TestFillNotFound(t *testing.T) {
	body := "## Answers\n\n**A1.** [not_found] (not found) No deploy config.\n  Sources: a.go:1@abc1234\n  Detail:\n    looked in\n\n    deploy/\n\n**A2.** [not_found] No staging docs.\n\n**A3.** [answered] Yes.\n\n## Still open\n\nQ1, Q2\n"
	want := "## Answers\n\n**A1.** [by_human] Next Monday.\n    Ask Bora.\n\n**A2.** [not_found] No staging docs.\n\n**A3.** [answered] Yes.\n\n## Still open\n\nQ2\n"
	if got := Fill(body, map[int]Human{1: {Text: "Next Monday.\nAsk Bora."}, 2: {}}); got != want {
		t.Errorf("Fill =\n%s\nwant\n%s", got, want)
	}
	all := strings.Replace(want, "**A2.** [not_found] No staging docs.", "**A2.** [by_human] Ada.", 1)
	if got := Fill(body, map[int]Human{1: {Text: "Next Monday.\nAsk Bora."}, 2: {Text: "Ada."}}); got != strings.Replace(all, "Q2\n", "None.\n", 1) {
		t.Errorf("Fill, both =\n%s", got)
	}
	m := message.Message{Kind: message.KindAnswer, Body: body + "\n**A4.** [needs_human]\n**A5.** [by_human] Mine.\n"}
	if got := Unanswered(m); !reflect.DeepEqual(got, []int{1, 2, 4}) {
		t.Errorf("Unanswered = %v", got)
	}
	if got := Unanswered(message.Message{Kind: message.KindRequest, Body: body}); got != nil {
		t.Errorf("Unanswered of a request = %v", got)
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

// TestReplaceAnswer: an answer the agent checks again takes the place of
// the old block, up to the next answer or section; Still open and Sources
// used follow it.
func TestReplaceAnswer(t *testing.T) {
	block := renderAnswer(AgentAnswer{ID: "Q2", Status: "answered", Answer: "In b.go.", Sources: []string{"b.go:4", "a.go:9"}}, "def5678")
	got := cite(stillOpen(replaceAnswer(fillBody, 2, block), nil, []int{2}), 2, []string{"b.go:4", "a.go:9"})
	want := strings.Replace(fillBody, "**A2.** [needs_human]\nTODO(rapt) A2: the agent's note: Only the owner knows.\nTODO(rapt) A2: change [needs_human] to [by_human] and write your own answer after it.\n\n",
		"**A2.** [answered] In b.go.\n  Sources: b.go:4@def5678, a.go:9@def5678\n\n", 1)
	want = strings.Replace(want, "- a.go (A1)\n", "- a.go (A1, A2)\n- b.go (A2)\n", 1)
	if got != want {
		t.Errorf("replaced:\n%s\nwant\n%s", got, want)
	}
	// A not_found one goes on Still open; the last answer before Still
	// open is replaced up to it; a list that was None gets the file.
	block = renderAnswer(AgentAnswer{ID: "Q3", Status: "not_found", Answer: "Not in deploy/.", Sources: []string{"deploy/x.yml:1"}}, "def5678")
	none := strings.Replace(fillBody, "- a.go (A1)\n", "None.\n", 1)
	got = cite(stillOpen(replaceAnswer(none, 3, block), []int{3}, nil), 3, []string{"deploy/x.yml:1"})
	for _, w := range []string{"Each at commit abc1234.\n\n- deploy/x.yml (A3)\n\n## Read first", "**A3.** [not_found] Not in deploy/.\n  Sources: deploy/x.yml:1@def5678\n\n## Still open\n\nQ3\n"} {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in:\n%s", w, got)
		}
	}
	if strings.Contains(got, "the agent gave no answer") {
		t.Errorf("the old block stays:\n%s", got)
	}
}
