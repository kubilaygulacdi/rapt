package inbox

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

// plain is g's lines w columns wide without their styles.
func plain(g *gate, w int) ([]string, []int) {
	lines, at := g.lines(w)
	for i := range lines {
		lines[i] = ansi.Strip(lines[i])
	}
	return lines, at
}

// TestGateKeepsFlagged: the short view shows each line with a scanner
// flag first, in full after the gutter, its flag after it, even a line it
// would leave out: one of rapt's front matter, or of rapt's fixed rules.
// Then the summary, and how many lines the full text has.
func TestGateKeepsFlagged(t *testing.T) {
	m, b := request(t, "c")
	rules := strings.Count(string(b[:strings.Index(string(b), "None beyond")]), "\n") + 1
	g := &gate{out: flow.Outgoing{Msg: m, Bytes: b}, data: b, ask: "Ask bora about core-api?", sum: flow.Summary(m, message.Message{}, func(h string) string { return h }),
		flags: []scan.Flag{{Line: 3, Rule: "r1"}, {Line: rules, Rule: "r2"}, {Line: rules, Rule: "r3"}}, acked: []bool{false, false, true}}
	lines, at := plain(g, 100)
	want := []string{"Ask bora about core-api?", "Each line with a scanner flag, in full:", flow.Gutter + "id: " + m.ID, "  ⚑ [ ]  r1 at line 3 col 0: ",
		flow.Gutter + "None beyond rapt's mandatory rules.", fmt.Sprintf("  ⚑ [ ]  r2 at line %d col 0: ", rules), fmt.Sprintf("  ⚑ [x]  r3 at line %d col 0: ", rules),
		"  1. Why?", "  context: 4 lines", fmt.Sprintf("[ Full text ] shows all %d lines, exactly.", len(flow.Exact(b)))}
	if !slices.Equal(lines, want) || !slices.Equal(at, []int{3, 5, 6}) {
		t.Errorf("got %v\n%s\nwant\n%s", at, strings.Join(lines, "\n"), strings.Join(want, "\n"))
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

// TestGateLongAnswer: on the deliver screen a long answer shows short, its
// first sentence after its question; a line deep in it with a scanner flag
// shows in full, wrapped at spaces under its text, before the summary.
// The exact bytes wrap at the screen's edge, as before. Bytes that are not
// the message's file show only as they are.
func TestGateLongAnswer(t *testing.T) {
	now := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	q := message.Message{Thread: "T-7f3k9q", Kind: message.KindRequest, Body: "**Q1.** Where does a refund change state?\n", Questions: []int{1}}
	secret := `Set token = "x9Kq2mVb7LpR4tZw8NcY3hJd" in the job's environment, as the deploy notes for core-api say, before you run it.`
	body := flow.AnswerBody(q, "4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a", []flow.AgentAnswer{{ID: "Q1", Status: "answered",
		Answer: "In refunds.Advance. It is called from the job.\n\n" + strings.Repeat("More on the job. ", 20) + "\n\n" + secret, Sources: []string{"internal/refunds/state.go:24"}}}, "")
	m := message.Message{ID: message.NewID(now), Thread: "T-7f3k9q", Kind: message.KindAnswer, Seq: 2, Version: 1, From: "bora", To: message.To{Project: "core-api", Owners: []string{"bora"}},
		Created: now, Ref: message.Ref{Project: "core-api", Commit: "4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a"}, InReplyTo: message.NewID(now), Answers: map[int]message.AnswerStatus{1: message.Answered}, Body: body}
	b, err := message.Render(m)
	if err != nil {
		t.Fatal(err)
	}
	g := &gate{deliver: true, ans: flow.Msg{Msg: m}, data: b, header: "The answer", flags: scan.Scan(string(b)), ask: "Deliver bora's answer to your agent?",
		sum: flow.Summary(m, q, func(h string) string { return h })}
	g.acked = make([]bool, len(g.flags))
	lines, at := plain(g, 80)
	n := len(flow.Exact(b))
	want := []string{"Deliver bora's answer to your agent?", "Each line with a scanner flag, in full:",
		flow.Gutter + `    Set token = "x9Kq2mVb7LpR4tZw8NcY3hJd" in the job's environment, as the`,
		flow.More + "    deploy notes for core-api say, before you run it."}
	if len(g.flags) == 0 || !slices.Equal(lines[:len(want)], want) || at[0] != len(want) || !strings.Contains(lines[len(want)], "secret-assignment") {
		t.Fatalf("the flagged line is not first, in full, its flag after it (%v):\n%s", g.flags, strings.Join(lines, "\n"))
	}
	rest := lines[len(want)+len(g.flags):]
	if want := []string{"  1. Where does a refund change state? — In refunds.Advance. …", "     more: 2 lines", "  sources: internal/refunds/state.go", fmt.Sprintf("[ Full text ] shows all %d lines, exactly.", n)}; !slices.Equal(rest, want) {
		t.Errorf("the summary:\n%s\nwant\n%s", strings.Join(rest, "\n"), strings.Join(want, "\n"))
	}
	g.full = true
	if lines, _ = plain(g, 80); !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, flow.More+"re on the job. More") }) {
		t.Errorf("the exact bytes did not wrap at the edge:\n%s", strings.Join(lines, "\n"))
	}
	g.full, g.data = false, append(b, "x\n"...)
	if lines, _ = plain(g, 80); lines[0] != "The answer" || slices.Contains(lines, rest[0]) {
		t.Errorf("bytes that are not the message's file showed short:\n%s", strings.Join(lines, "\n"))
	}
}
