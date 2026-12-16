package inbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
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
	body := oldAnswer("In refunds.Advance. It is called from the job.\n\n" + strings.Repeat("More on the job. ", 20) + "\n\n" + secret)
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

// answer is an answer to "Where does a refund change state?" saying text,
// its file, and the request it answers.
func answer(t *testing.T, text string) (message.Message, []byte, message.Message) {
	t.Helper()
	now := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	q := message.Message{Thread: "T-7f3k9q", Kind: message.KindRequest, Body: "**Q1.** Where does a refund change state?\n", Questions: []int{1}}
	m := message.Message{ID: message.NewID(now), Thread: "T-7f3k9q", Kind: message.KindAnswer, Seq: 2, Version: 1, From: "bora", To: message.To{Project: "core-api", Owners: []string{"bora"}},
		Created: now, Ref: message.Ref{Project: "core-api", Commit: "4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a"}, InReplyTo: message.NewID(now), Answers: map[int]message.AnswerStatus{1: message.Answered},
		Body: oldAnswer(text)}
	b, err := message.Render(m)
	if err != nil {
		t.Fatal(err)
	}
	return m, b, q
}

// TestGateFullFirst: a short view that leaves out lines of the message
// (flow.Unshown) says so; asked to confirm (the menu's Approve or Deliver,
// or a, d), it opens the full text from its top instead, and the confirm
// line shows once the full text's last line has been on screen: at once
// if it fits, else when it is scrolled to its end. Once read, the confirm
// line shows from either view. A short view that shows every line
// confirms at once; a new gate, a changed draft's, asks again.
func TestGateFullFirst(t *testing.T) {
	id := func(h string) string { return h }
	req, reqFile := request(t, "c")
	ans, ansFile, q := answer(t, "In refunds.Advance.\n\nOnly there.\nNowhere else.")
	whole, wholeFile, _ := answer(t, "In refunds.Advance.")
	gates := []struct {
		name  string
		g     func() *gate
		key   string
		lines int // left out of the short view
	}{
		{"approve", func() *gate {
			return &gate{out: flow.Outgoing{Msg: req, Bytes: reqFile}, data: reqFile, ask: "Ask bora about core-api?", sum: flow.Summary(req, message.Message{}, id)}
		}, "a", 4},
		{"deliver", func() *gate {
			return &gate{deliver: true, ans: flow.Msg{Msg: ans}, data: ansFile, ask: "Deliver bora's answer to your agent?", sum: flow.Summary(ans, q, id)}
		}, "d", 2},
		{"deliver, nothing left out", func() *gate {
			return &gate{deliver: true, ans: flow.Msg{Msg: whole}, data: wholeFile, ask: "Deliver bora's answer to your agent?", sum: flow.Summary(whole, q, id)}
		}, "d", 0},
	}
	press := func(m *Model, key string) tea.Cmd {
		code := map[string]rune{"end": tea.KeyEnd, "down": tea.KeyDown}[key]
		if code == 0 {
			return m.gateKey(tea.KeyPressMsg{Code: rune(key[0]), Text: key})
		}
		return m.gateKey(tea.KeyPressMsg{Code: code})
	}
	for _, c := range gates {
		for _, h := range []int{400, approveH} { // the full text fits, or scrolls
			m := New(context.Background(), Deps{})
			m.SetSize(100, h)
			g := c.g()
			m.gate = g
			v := ansi.Strip(g.view(m.w, m.h, true))
			reason := fmt.Sprintf("Open the full text first: %d lines aren't in this view", c.lines)
			if c.lines == 0 {
				if strings.Contains(v, "Open the full text first") || press(m, c.key) == nil || g.mode != 'w' || g.full {
					t.Errorf("%s: a short view that shows every line did not confirm at once:\n%s", c.name, v)
				}
				continue
			}
			if !strings.Contains(v, reason) {
				t.Errorf("%s: the screen does not say why:\n%s", c.name, v)
			}
			cmd := press(m, c.key)
			if !g.full || g.top != 0 {
				t.Fatalf("%s, %d rows: %s did not open the full text from its top", c.name, h, c.key)
			}
			if h == 400 { // it fits: read at once
				if cmd == nil || g.mode != 'w' {
					t.Errorf("%s: the full text fit, and no confirm line followed", c.name)
				}
				continue
			}
			says := g.note // deliver's; approve's popup says it
			if _, reason := g.left(m.w); !g.deliver {
				says = reason
			}
			if cmd != nil || g.mode != 0 || !g.want || !strings.Contains(says, map[bool]string{true: "Read the full text to its end: ", false: "Read to the end first: "}[g.deliver]) {
				t.Fatalf("%s: %s confirmed before the full text was read (note %q)", c.name, c.key, g.note)
			}
			if press(m, "down") != nil || g.mode != 0 {
				t.Fatalf("%s: a line down, not the end, confirmed", c.name)
			}
			press(m, "f") // the short view: asked again, the full text again
			if press(m, c.key) != nil || !g.full || g.top != 0 {
				t.Fatalf("%s: %s confirmed from the short view with the full text not read", c.name, c.key)
			}
			if press(m, "end") == nil || g.mode != 'w' || g.want {
				t.Fatalf("%s: the full text read to its end did not show the confirm line", c.name)
			}
			g.mode = 0 // n on the confirm line
			press(m, "f")
			if v := ansi.Strip(g.view(m.w, m.h, true)); strings.Contains(v, "Open the full text first") {
				t.Errorf("%s: still says why once the full text was read:\n%s", c.name, v)
			}
			cmd = press(m, c.key)
			if cmd == nil && !g.deliver { // approve: the short view read to its end, under the popup
				cmd = press(m, "end")
			}
			if cmd == nil || g.mode != 'w' || g.full {
				t.Errorf("%s: %s did not confirm from the short view once the full text was read", c.name, c.key)
			}
			m.gate = c.g() // the same message, a new gate: asks again
			if press(m, c.key); !m.gate.full {
				t.Errorf("%s: a new gate took the full text as read", c.name)
			}
		}
	}
}

// oldAnswer is the answer to Q1 of T-7f3k9q that an older rapt's responder
// wrote saying text, from internal/refunds/state.go:24 at commit 4d5e6f7:
// each line of text after its first indented four spaces, without
// trailing blanks.
func oldAnswer(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i := 1; i < len(lines); i++ {
		if lines[i] = strings.TrimRight(lines[i], " \t"); lines[i] != "" {
			lines[i] = "    " + lines[i]
		}
	}
	return "# Answers to Q1 of T-7f3k9q\n\n## Sources used\n\nEach at commit 4d5e6f7.\n\n- internal/refunds/state.go (A1)\n\n## Read first\n\n" +
		"- internal/refunds/state.go, cited by 1 of the answers\n\n## Answers\n\n**A1.** [answered] " + strings.Join(lines, "\n") +
		"\n  Sources: internal/refunds/state.go:24@4d5e6f7\n\n## Still open\n\nNone.\n"
}
