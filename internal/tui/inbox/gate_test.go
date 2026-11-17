package inbox

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

// TestGateKeepsFlagged: in a person's view a scanner flag shows after the
// line it is on, even a line it would leave out: one of rapt's front
// matter, or of a section of rapt's fixed text, which then shows whole.
func TestGateKeepsFlagged(t *testing.T) {
	m, b := request(t, "c")
	rules := strings.Count(string(b[:strings.Index(string(b), "None beyond")]), "\n") + 1
	g := &gate{out: flow.Outgoing{Msg: m, Bytes: b}, data: b, flags: []scan.Flag{{Line: 3, Rule: "r1"}, {Line: rules, Rule: "r2"}}, acked: []bool{false, false}}
	lines, at := g.lines(100)
	for i := range lines {
		lines[i] = ansi.Strip(lines[i])
	}
	for i, want := range []string{flow.Gutter + "id: " + m.ID, flow.Gutter + "  None beyond rapt's mandatory rules."} {
		if len(at) != 2 || at[i] < 1 || lines[at[i]-1] != want || !strings.Contains(lines[at[i]], " r"+string(rune('1'+i))+" at line ") {
			t.Errorf("flag %d is not after %q:\n%s", i, want, strings.Join(lines, "\n"))
		}
	}
	if slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "+ ") }) {
		t.Errorf("a section with a flag folded:\n%s", strings.Join(lines, "\n"))
	}
}

// request is a request with context as its context, and its file.
func request(t *testing.T, context string) (message.Message, []byte) {
	t.Helper()
	now := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	m := message.Message{ID: message.NewID(now), Thread: "T-7f3k9q", Kind: message.KindRequest, Seq: 1, Version: 1, From: "ada",
		To: message.To{Project: "core-api", Owners: []string{"bora"}}, Created: now, Questions: []int{1},
		Body: "## Context\n\n" + context + "\n\n## What we plan\n\np\n\n## What we need\n\nn\n\n## Questions\n\n**Q1.** Why?\n\n## Rules for the answering agent\n\nNone beyond rapt's mandatory rules.\n\n## Answer format\n\nf\n"}
	b, err := message.Render(m)
	if err != nil {
		t.Fatal(err)
	}
	return m, b
}

// TestGateWraps: a person's view wraps a long line at spaces, under its
// text; the exact bytes wrap at the screen's edge, as before.
func TestGateWraps(t *testing.T) {
	m, b := request(t, strings.Repeat("checkout-web polls core-api ", 4)+"for refund states.")
	g := &gate{out: flow.Outgoing{Msg: m, Bytes: b}, data: b}
	lines, _ := g.lines(80)
	if !slices.Contains(lines, flow.More+"  polls core-api checkout-web polls core-api for refund states.") {
		t.Errorf("a person's view did not wrap at a space:\n%s", strings.Join(lines, "\n"))
	}
	g.full = true
	if lines, _ = g.lines(80); !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, flow.More+"re-api checkout-web polls") }) {
		t.Errorf("the exact bytes did not wrap at the edge:\n%s", strings.Join(lines, "\n"))
	}
}
