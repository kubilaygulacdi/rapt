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

// TestConfirmBar (review of #29): the confirm line has [ y ] and [ n ]
// once the terminal answered its query, and only if both fit; else it says
// y / n and has no buttons, and the keys still work.
func TestConfirmBar(t *testing.T) {
	g := &gate{deliver: true, mode: confirming, ans: flow.Msg{Msg: message.Message{Thread: "T-7f3k9q", Seq: 2, From: "bora"}}}
	ask := "Deliver T-7f3k9q answer 2 from bora to your agent? "
	keys := func(b bar, w int) (out string) {
		for x := -2; x < w+2; x++ {
			out += b.at(x, w)
		}
		return out
	}
	for _, c := range []struct {
		answered bool
		w        int
		line     string
		keys     string // the keys of every column, in order
	}{
		{false, 120, ask + "…", ""},
		{true, 120, ask + "[ y ] [ n ]", "yyyyynnnnn"},
		{true, len(ask) + 11, ask + "[ y ] [ n ]", "yyyyynnnnn"},
		{true, len(ask) + 10, ask + "y / n", ""},
		{true, len(ask), ask + "y / n", ""},
	} {
		b := g.bar(c.answered, c.w)
		if b.String() != c.line || keys(b, c.w) != c.keys {
			t.Errorf("answered %v, %d columns: %q with keys %q, want %q with %q", c.answered, c.w, b.String(), keys(b, c.w), c.line, c.keys)
		}
		if shown := ansi.Truncate(b.String(), c.w, "…"); c.keys != "" && !strings.HasSuffix(shown, "[ n ]") {
			t.Errorf("%d columns show %q: a button with a key is cut", c.w, shown)
		}
	}
}

// TestFormBarAwayFromSend: no form button that leaves the form sits where
// the send screen it hands over to has [ Send ]: the second click of a
// double click lands on none that sends.
func TestFormBarAwayFromSend(t *testing.T) {
	send, fm := (&gate{}).bar(true, 80), &form{}
	for x := range 80 {
		if k := fm.bar().at(x, 80); send.at(x, 80) == "a" && (k == "save" || k == "unknown" || k == "editor") {
			t.Errorf("column %d: [ Send ] under the form's %s", x, k)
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
