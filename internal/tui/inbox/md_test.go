package inbox

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// TestMarkdown: the reading screen's markdown, w columns wide: each line
// stays a line, wrapped at spaces with its indent; headings bold, their
// marks gone; list items with a bullet and a hanging indent; **bold**
// bold; code never reflowed; tables aligned, or as they are when too wide.
func TestMarkdown(t *testing.T) {
	for _, c := range []struct {
		name, text string
		w          int
		want       []string
		styled     string // in the styled lines, if set
	}{
		{"a heading", "## What we need\n", 40, []string{"▌ What we need"}, section.Styled("What we need")},
		{"a title", "# Refund webhook\n", 40, []string{"Refund webhook", "──────────────"}, bold.Styled("Refund webhook")},
		{"a section's text is close to its heading, and set off from what is before", "a\n## B\n\nc\n### D\n", 60, []string{"a", "", "▌ B", "  c", "", "  D"}, ""},
		{"a section's text is not indented in a narrow box", "## B\n\nc\n", 40, []string{"▌ B", "c"}, ""},
		{"a paragraph wraps at spaces", "The job calls advance() when the provider says so.\n", 20,
			[]string{"The job calls", "advance() when the", "provider says so."}, ""},
		{"a word wider than the line is cut", "aaaaaaaaaabbbbbbbbbb\n", 12, []string{"aaaaaaaaaabb", "bbbbbbbb"}, ""},
		{"indent kept", "    see the job\n", 40, []string{"    see the job"}, ""},
		{"a list", "- first item that wraps\n2. second\n", 14, []string{"• first item", "  that wraps", "2. second"}, ""},
		{"a nested list", "  * inner\n", 20, []string{"  • inner"}, ""},
		{"bold", "**Q1.** Where?\n", 40, []string{"Q1. Where?"}, bold.Styled("Q1.") + " Where?"},
		{"code keeps its marks and spaces", "`a  **b**`\n", 40, []string{"`a  **b**`"}, code.on(nil).Styled("a  **b**")},
		{"a code block", "```go\nfunc  f()   {}\n```\n", 40, []string{"┌─ go " + strings.Repeat("─", 21) + "┐", "│ func  f()   {}" + strings.Repeat(" ", 11) + "│", "└" + strings.Repeat("─", 26) + "┘"}, keyword.on(block).Styled("func")},
		{"a code block in a narrow box", "```go\nx := 1\n```\n", 20, []string{"```go", "│ x := 1", "```"}, ""},
		{"a code block never closed", "~~~\nx\n", 28, []string{"┌" + strings.Repeat("─", 26) + "┐", "│ x" + strings.Repeat(" ", 24) + "│", "└─ not closed " + strings.Repeat("─", 13) + "┘"}, ""},
		{"a long code line in a frame", "```\n" + strings.Repeat("ab", 14) + "\n```\n", 28, []string{"┌" + strings.Repeat("─", 26) + "┐", "│ " + strings.Repeat("ab", 12) + " │", "│ ↪ abab" + strings.Repeat(" ", 19) + "│", "└" + strings.Repeat("─", 26) + "┘"}, ""},
		{"a fence in a longer one is code", "````md\n```sh\n# keep\n```\n````\nafter\n", 20, []string{"````md", "│ ```sh", "│ # keep", "│ ```", "````", "after"}, ""},
		{"a line that starts with a code span is text", "```rm -rf x``` removes it\n## B\n", 40, []string{"```rm -rf x``` removes it", "", "▌ B"}, ""},
		{"a long code line wraps hard", "```\nabcdefghijkl\n```\n", 10, []string{"```", "│ abcdefgh", "│ ↪ ijkl", "```"}, ""},
		{"a quote", "> said so\n", 40, []string{"│ said so"}, faint.Styled("│ ")},
		{"an important quote", "> [!WARNING]\n> Update first.\n", 40, []string{"│ [!WARNING]", "│ Update first."}, yellow.Styled("│ ") + "Update first."},
		{"a quote in an important section", "## Important\n> Update first.\n", 40, []string{"▌ Important", "│ Update first."}, yellow.Styled("│ ")},
		{"a rule", "---\n", 10, []string{"──────────"}, ""},
		{"a table", "| Field | Safe |\n|---|:-:|\n| amount | yes |\n| card \\| pan | no |\n", 40,
			[]string{" Field       │ Safe", "─────────────┼──────", " amount      │ yes", " card \\| pan │ no"}, ""},
		{"a column aligned right", "| a | sum |\n|---|--:|\n| x | 5 |\n", 40, []string{" a │ sum", "───┼─────", " x │   5"}, ""},
		{"a table too wide wraps its cells", "| a | b |\n|---|---|\n| one two three | y |\n| z | y |\n", 16,
			[]string{" a          │ b", "────────────┼───", " one two    │ y", " three      │", "────────────┼───", " z          │ y"}, ""},
		{"a table with no room for that lists its cells", "| Event | b |\n|---|---|\n| `refund.failed` | |\n| z | `y` |\n", 18,
			[]string{"Event:", "  `refund.failed`", "b:", strings.Repeat("─", 18), "Event: z", "b: `y`"}, ""},
		{"spaces cut at a line's end still part two words", "| a | b |\n|---|---|\n| 10   20 | y |\n", 10,
			[]string{" a    │ b", "──────┼───", " 10   │ y", " 20   │"}, ""},
		{"a too wide table with an empty column", "| a b c d | |\n|---|---|\n| 1 | |\n", 10, []string{" a b c │", " d     │", "───────┼──", " 1     │"}, ""},
		{"in a paragraph too", "abcdef  gh\n", 8, []string{"abcdef", "gh"}, ""},
		{"a too wide table's row of dashes is a row", "| " + strings.Repeat("h", 20) + " |\n|---|\n| - |\n", 16,
			[]string{strings.Repeat("h", 14), "  " + strings.Repeat("h", 6) + ": -"}, ""},
		{"a too wide table with a row of more cells", "| Event | b |\n|---|---|\n| `refund.failed` | 1 | 2 |\n", 18,
			[]string{"| Event | b |", "|---|---|", "| `refund.failed`", "| 1 | 2 |"}, ""},
		{"a separator of fewer cells", "| a | b |\n|---|\n| 1 | 2 |\n", 40, []string{"| a | b |", "|---|", "| 1 | 2 |"}, ""},
		{"such a table with no names", "| " + strings.Repeat("x", 20) + " | y |\n", 12,
			[]string{"| xxxxxxxxxx", "xxxxxxxxxx |", " y |"}, ""},
		{"blank lines kept", "a\n\nb\n", 40, []string{"a", "", "b"}, ""},
	} {
		lines := markdown(c.text, c.w)
		var plain []string
		for _, l := range lines {
			plain = append(plain, strings.TrimRight(ansi.Strip(l), " "))
			if ansi.StringWidth(l) > c.w {
				t.Errorf("%s: %q is wider than %d", c.name, ansi.Strip(l), c.w)
			}
		}
		if !slices.Equal(plain, c.want) {
			t.Errorf("%s:\n%q\nwant\n%q", c.name, plain, c.want)
		}
		if c.styled != "" && !strings.Contains(strings.Join(lines, "\n"), c.styled) {
			t.Errorf("%s: no %q in %q", c.name, c.styled, lines)
		}
	}
}

// TestReadingScreen: Open shows the thread's messages in order, each under
// a line naming who wrote it, what it is and when, its full text as
// markdown, printable; my draft, not sent yet, last. The arrows, PgDn,
// End and Home scroll it, the wheel too; Esc goes back to the rows.
func TestReadingScreen(t *testing.T) {
	at := time.Date(2026, 12, 3, 10, 4, 0, 0, time.Local)
	req := message.Message{Thread: "T-1", Kind: message.KindRequest, Seq: 1, From: "ada", Created: at, To: message.To{Project: "core-api", Owners: []string{"bora"}},
		Body: "# Refund webhook\n\n## Questions\n\n**Q1.** Where does a refund change state?\n\x1b[31mred\x1b[m\n" + strings.Repeat("Context line.\n", 40)}
	ans := message.Message{Thread: "T-1", Kind: message.KindAnswer, Seq: 2, From: "bora", Created: at.Add(time.Hour), Body: "**A1.** [answered] In advance().\n"}
	draft := message.Message{Thread: "T-1", Kind: message.KindFollowup, Seq: 3, From: "ada", Created: at.Add(2 * time.Hour), Body: "**Q2.** And the fields?\n"}
	m := New(context.Background(), Deps{Now: func() time.Time { return clock }})
	m.synced, m.focused = true, true
	m.snap.secs[0] = []row{{kind: 'D', thread: "T-1", seq: 3, title: "Refund webhook", project: "core-api", who: "Bora", glyph: needs, full: "Ready: check and send"}}
	m.snap.states = map[string]message.Thread{"T-1": {ID: "T-1", Messages: []message.Message{req, ans}}}
	m.snap.views = map[string][]flow.Msg{"T-1": {{Path: "1", Msg: req}, {Path: "2", Msg: ans}}}
	m.snap.drafts = map[string]message.Message{"T-1": draft}
	m.snap.names = map[string]string{"ada": "Ada", "bora": "Bora"}
	m.SetSize(70, 30)
	m.cur = 1
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.thread || !m.Wide() {
		t.Fatal("Enter did not open the reading screen")
	}
	// An older rapt's thread folds nothing, and opens at its last message.
	v := ansi.Strip(m.View().Content)
	if !strings.Contains(v, "── Bora · answer · 3 Dec 11:04") || strings.Contains(v, "▸") {
		t.Errorf("not opened at the answer:\n%s", v)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyHome})
	v = ansi.Strip(m.View().Content)
	for _, w := range []string{"│Ready: check and send", "│core-api\n", "│── Ada · request · 3 Dec 10:04 ──", "│ Refund webhook", "│ ▌ Questions",
		"│ Q1. Where does a refund change state?", "│ <U+001B>[31mred<U+001B>[m", "esc back"} {
		if !strings.Contains(v, w) {
			t.Errorf("the reading screen lacks %q:\n%s", w, v)
		}
	}
	if strings.Contains(v, "**Q1.**") || strings.Contains(v, "In advance()") {
		t.Errorf("marks shown, or a message below the first screen:\n%s", v)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	v = ansi.Strip(m.View().Content)
	for _, w := range []string{"── Bora · answer · 3 Dec 11:04", "A1. [answered] In advance().", "── draft · Your follow-up, not sent yet", "Q2. And the fields?"} {
		if !strings.Contains(v, w) {
			t.Errorf("at the end, the reading screen lacks %q:\n%s", w, v)
		}
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyHome})
	if v = ansi.Strip(m.View().Content); !strings.Contains(v, "Ada · request") {
		t.Errorf("Home did not go back to the top:\n%s", v)
	}
	m.Update(tea.MouseWheelMsg{X: 50, Y: 5, Button: tea.MouseWheelDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if m.View(); m.scroll != 4 {
		t.Errorf("the wheel and a line down scrolled to %d, want 4", m.scroll)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.thread {
		t.Error("Esc left the reading screen open")
	}

	// A box too narrow for the rows beside it: the reading screen alone,
	// at the last message again.
	m.SetSize(30, 20)
	m.Update(tea.MouseClickMsg{X: 4, Y: 2, Button: tea.MouseLeft})
	if v = ansi.Strip(m.View().Content); !m.thread || !strings.Contains(v, "── Bora · answer") || strings.Contains(v, "NEEDS YOU") {
		t.Errorf("a click in a narrow box:\n%s", v)
	}
}

// turkish is a paragraph of Turkish, which wraps several times at 40
// columns and holds runes outside ASCII near every edge.
const turkish = "Ödeme iadesi durumu değiştiğinde core-api bir çağrı yapar; şu alanları gönderir — tutar, para birimi, iade kimliği ve işlemin zamanı. Ayrıca ’kısmi’ iadeler için ayrı bir olay üretir, her olayı imzalar ve sıralı numaralandırır: ığdır, şişli, çağlayan, öğüt."

// TestLayoutHides: layout says when the reading screen's markdown can hide
// a character that is not one of its marks, so a read there does not
// count at approve's popup, erring on the side of hiding: a heading ending
// in #, any __ pair, a ** pair but plain emphasis, a rule of mixed marks,
// a quote's > followed by text, an item marked +, a table's line of dashes
// other than its second, a line that may not fit the width as flow.Screen
// counts it. Plain marks, HTML comments and links (shown as written),
// code lines (wrapped) hide nothing. Its lines are markdown's.
func TestLayoutHides(t *testing.T) {
	for _, l := range []string{"", "x", strings.Repeat("ab cd ", 30), strings.Repeat("y", 81)} { // ASCII code lines cut as before
		for _, w := range []int{4, 9, 38, 80} {
			if got, want := hardwrap(l, w), strings.Split(ansi.Hardwrap(l, w, true), "\n"); strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("hardwrap(%q, %d) = %q, want %q", l, w, got, want)
			}
		}
	}
	long := strings.Repeat("word ", 12)
	for _, c := range []struct {
		text  string
		hides bool
	}{
		{"# Title\n\nSome **bold** text, and **this**.", false},
		{"a __strong__ one", true},
		{"# Use C#", true},
		{"## Pay ref 12##", true},
		{"# Closing marks #", true},
		{"```sh " + long + "\ncode\n```", true},
		{"```\ncode\n``` " + long, true},
		{"```\n" + long + long + "\n```", false},
		{"```\nnever closed", true},
		{"````md\n```sh\n# keep\n```\n````\nafter", false},
		{"```x``` is text", false},
		{"- an item\n  - a nested one", false},
		{strings.Repeat(" ", 40) + "- an item indented as wide as the box", true},
		{"call snake__case__name here", true},
		{"2**3**4", true},
		{"__init__ is a method", true},
		{"x ** 2 + y ** 2", true},
		{"a ** b ** c", true},
		{"src/**/*.go and lib/**/*.ts", true},
		{"(**bold**)", true},
		{`use "**" globs`, false}, // one ** alone: shown as written
		{"-*-", true},
		{"_-_", true},
		{"---", false},
		{">=5 retries", true},
		{"+ 1", true},
		{"* an item", false},
		{"```" + strings.Repeat("é", 30), true}, // a fence line, never wrapped: fits as ansi measures it, not as flow.Screen counts it
		{strings.Repeat("é", 30), false},        // wrapped as cols counts it
		{turkish, false},
		{"> " + turkish, false},
		{"- " + turkish, false},
		{"```\n" + turkish + "\n```", false},
		{"a **b**, c", false},
		{"| a | b |\n|---|---|\n| 1 | 2 |", false},
		{"| a | b |\n|---|---|\n| - | - |", true},
		{"|---|\n| a |", true},
		{"<!-- a comment --> [a link](https://example.com/x)", false},
		{"> a quote", false},
	} {
		out, hides := layout(c.text, 40)
		if hides != c.hides {
			t.Errorf("%q: hides %v, want %v:\n%s", c.text, hides, c.hides, strings.Join(out, "\n"))
		}
		if md := markdown(c.text, 40); strings.Join(md, "\n") != strings.Join(out, "\n") {
			t.Errorf("%q: layout's lines are not markdown's", c.text)
		}
	}
	for _, c := range []struct {
		body  string
		w     int
		full  bool
		shows bool
	}{
		{"# Title\n" + long, 40, false, true},
		{"# Use C#\n", 40, false, false},
		{"# Use C#\n" + long, 40, true, true}, // the exact text, wrapped
		{long, 15, true, false},               // narrower than the gutter's wrap
	} {
		if got := shows(c.body, c.w, c.full); got != c.shows {
			t.Errorf("shows(%q, %d, full %v) = %v", c.body, c.w, c.full, got)
		}
	}
}
