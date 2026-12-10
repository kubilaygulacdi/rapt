package inbox

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// TestBarAt (review of #29): a click presses a button only inside the bar
// and only on a button wholly on screen; a bar wider than its box is cut to
// w-1 columns and "…".
func TestBarAt(t *testing.T) {
	b := bar{{"[ Send ]", "a"}, {" ", ""}, {"[ Back ]", "q"}, {" a approve", ""}} // 27 columns
	for _, c := range []struct {
		x, w int
		want string
	}{
		{-1, 80, ""}, // left of the box: never the first button
		{0, 80, "a"}, {7, 80, "a"}, {8, 80, ""}, {9, 80, "q"}, {16, 80, "q"}, {17, 80, ""}, {26, 80, ""},
		{80, 80, ""},
		{9, 18, "q"}, // cut to "[ Send ] [ Back ]…": Back still whole
		{9, 17, ""},  // cut to "[ Send ] [ Back …": Back cut
		{16, 17, ""}, // on the "…"
		{3, 8, ""},   // Send cut too
		{3, 9, "a"},
	} {
		if got := b.at(c.x, c.w); got != c.want {
			t.Errorf("at(%d) in %d columns = %q, want %q", c.x, c.w, got, c.want)
		}
	}
}

// TestConfirmBar (review of #29): the confirm line asks, in plain words,
// "y / n", and has [ Yes ] and [ No ] once the terminal answered its
// query, and only if both fit; else it has no buttons, and the keys still
// work.
func TestConfirmBar(t *testing.T) {
	keys := func(b bar, w int) (out string) {
		for x := -2; x < w+2; x++ {
			out += b.at(x, w)
		}
		return out
	}
	for _, g := range []struct {
		g   *gate
		ask string
	}{
		{&gate{deliver: true, mode: confirming, to: "Bora", ans: flow.Msg{Msg: message.Message{Thread: "T-7f3k9q", Seq: 2, From: "bora"}}}, "Deliver this answer from Bora to your Claude? y / n"},
		{&gate{mode: confirming, to: "Bora (core-api)"}, "Send this to Bora (core-api)? y / n"},
		{&gate{mode: confirming, out: flow.Outgoing{Msg: message.Message{To: message.To{Project: "core-api"}}}}, "Send this to core-api? y / n"},
	} {
		ask := g.ask
		for _, c := range []struct {
			answered bool
			w        int
			line     string
			keys     string // the keys of every column, in order
		}{
			{false, 120, ask + " …", ""},
			{true, 120, ask + "  [ Yes ] [ No ]", "yyyyyyynnnnnn"},
			{true, len(ask) + 16, ask + "  [ Yes ] [ No ]", "yyyyyyynnnnnn"},
			{true, len(ask) + 15, ask, ""},
			{true, len(ask), ask, ""},
		} {
			b := g.g.bar(c.answered, c.w)
			if b.String() != c.line || keys(b, c.w) != c.keys {
				t.Errorf("answered %v, %d columns: %q with keys %q, want %q with %q", c.answered, c.w, b.String(), keys(b, c.w), c.line, c.keys)
			}
			if shown := ansi.Truncate(b.String(), c.w, "…"); c.keys != "" && !strings.HasSuffix(shown, "[ No ]") {
				t.Errorf("%d columns show %q: a button with a key is cut", c.w, shown)
			}
		}
	}
}

// TestGateBarNeverSends: no button on a gate screen's bar sends or
// delivers while it reads, nor while the answer form hands over: Approve
// and Deliver are in the actions menu, then [ Yes ] on the confirm line.
// A click, or the second of a double click from the form, presses none.
func TestGateBarNeverSends(t *testing.T) {
	for _, g := range []*gate{{}, {full: true}, {deliver: true}, {deliver: true, full: true}, {mode: 'h'}} {
		for x := range 120 {
			if k := g.bar(true, 120).at(x, 120); k == "a" || k == "d" || k == "y" {
				t.Errorf("gate %+v: column %d presses %s: %q", *g, x, k, g.bar(true, 120).String())
			}
		}
	}
}

// TestFormLines: the asker's and the agent's words, wrapped, keep the
// gutter on every line, their blanks one space: a run of spaces can't
// start a line that passes for rapt's own.
func TestFormLines(t *testing.T) {
	fake := "The agent's note to you, its words; it never goes out:"
	fm := &form{who: "Ada", project: "core-api", qs: []int{2}, q: map[int]string{2: "Which?" + strings.Repeat(" ", 60) + fake}, note: map[int]string{2: "a\tnote  " + fake}}
	var rapt int
	for _, l := range fm.lines(40) {
		switch l = ansi.Strip(l); {
		case strings.HasPrefix(l, "The agent's"):
			rapt++
		case l != "" && !strings.HasPrefix(l, flow.Gutter) && !strings.HasPrefix(l, "Ada asks") && !strings.HasPrefix(l, "Q2, in") && l != "Your answer:":
			t.Errorf("a line of theirs without the gutter: %q", l)
		}
	}
	if rapt != 1 {
		t.Errorf("%d lines start as rapt's 'The agent's note', want 1", rapt)
	}
	if got := strings.Join(fm.lines(200), "\n"); !strings.Contains(got, "│ Which? "+fake+"\n") || !strings.Contains(got, "│ a note "+fake) {
		t.Errorf("the blanks are not one space:\n%s", got)
	}
}

// TestOwners: the confirm line names everyone a message reaches: one
// owner, two, or the first and how many others.
func TestOwners(t *testing.T) {
	name := func(h string) string { return strings.ToUpper(h[:1]) + h[1:] }
	for _, c := range []struct {
		handles []string
		want    string
	}{
		{[]string{"bora"}, "Bora"},
		{[]string{"bora", "cem"}, "Bora and Cem"},
		{[]string{"bora", "cem", "dan"}, "Bora and 2 others"},
	} {
		if got := owners(c.handles, name); got != c.want {
			t.Errorf("%v: %q, want %q", c.handles, got, c.want)
		}
	}
}

// TestRecipients: the confirm line names who receives my draft: the
// project's owners, all of them, for the thread's opener, whether it opens
// the thread or replies in it; the opener for an owner's reply or answer.
func TestRecipients(t *testing.T) {
	name := func(h string) string { return strings.ToUpper(h[:1]) + h[1:] }
	to := message.To{Project: "core-api", Owners: []string{"bora", "cem"}}
	open := message.Message{Kind: message.KindDocument, Seq: 1, From: "kubilay", To: to}
	for _, c := range []struct {
		name string
		m    message.Message
		req  message.Message
		want string
	}{
		{"the opener's new thread", open, message.Message{}, "Bora and Cem (core-api)"},
		{"the opener's new thread, read back", open, open, "Bora and Cem (core-api)"},
		{"an owner's reply", message.Message{Kind: message.KindDocument, Seq: 2, From: "bora", To: to}, open, "Kubilay (core-api)"},
		{"the opener's reply", message.Message{Kind: message.KindDocument, Seq: 3, From: "kubilay", To: to}, open, "Bora and Cem (core-api)"},
		{"an owner's answer", message.Message{Kind: message.KindAnswer, Seq: 2, From: "cem", To: to}, message.Message{Kind: message.KindRequest, From: "ada", To: to}, "Ada (core-api)"},
		{"no owners", message.Message{Kind: message.KindNote, Seq: 2, From: "ada", To: message.To{Project: "core-api"}}, message.Message{From: "ada"}, "core-api"},
	} {
		if got := recipients(c.m, c.req, name); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
