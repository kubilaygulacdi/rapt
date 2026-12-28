package inbox

import (
	"math/rand/v2"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// TestHighlight: the colors of a code block's line never change its text.
func TestHighlight(t *testing.T) {
	for _, l := range []string{
		"", "POST /api/v1/refunds/webhook HTTP/1.1", `{"id": "re_1", "amount": 12.50, "ok": true}`, `"never closed`, `"esc \" aped" # x`,
		"func f(a int) string { return 'x' } // iğne: \"çok\"", "# don't", "status: failed # why", "+ added", "- removed", "@@ -1 +1 @@",
		"2026-12-28 1_000 v1.2.3 a.b-c", "SELECT id FROM refunds -- all", "ığ`ş` 'é' \\", "\\",
	} {
		for _, lang := range []string{"", "go", "json", "yaml", "sh", "sql", "diff", "http", "none"} {
			got := ""
			for _, s := range highlight(l, lang) {
				got += s.text
			}
			if got != l {
				t.Errorf("%s: %q became %q", lang, l, got)
			}
		}
	}
}

// TestZoom: z gives the reading screen the whole box, its text no wider
// than docW and in the middle; Esc goes back to the rows beside it, at the
// same line, then to the rows. It says how far down it is.
func TestZoom(t *testing.T) {
	for _, exact := range []bool{false, true} {
		x := doc(1, "bora", 0)
		x.Msg.Body = "# Doc 1\n\n" + strings.Repeat("One long paragraph of several words, which wraps onto a different number of lines at each width of the screen it shows on.\n\n", 60)
		f := newFolding(t, 160, 30, 0, x)
		f.press(tea.KeyEnter)
		if exact {
			f.press('f')
		}
		f.View()
		f.press(tea.KeyPgDown, tea.KeyDown, tea.KeyDown)
		before := f.View().Content
		if !strings.Contains(ansi.Strip(before), "z full screen") || !strings.Contains(before, "%") {
			t.Fatalf("no z key or no place:\n%s", ansi.Strip(before))
		}
		f.press('z')
		v := ansi.Strip(f.View().Content)
		if !f.Full() || strings.Contains(v, "NEEDS YOU") || !strings.Contains(v, "esc leaves full screen") {
			t.Fatalf("not full screen:\n%s", v)
		}
		for _, l := range strings.Split(v, "\n")[:f.body()] {
			if w := ansi.StringWidth(strings.TrimSpace(l)); !exact && w > docW {
				t.Fatalf("a line %d wide", w)
			}
		}
		f.press(tea.KeyEscape)
		if got := f.View().Content; f.Full() || !f.thread || got != before {
			t.Fatalf("exact %v: Esc did not restore the view:\n%s\nwant\n%s", exact, ansi.Strip(got), ansi.Strip(before))
		}
		f.press('z')
		f.View()
		f.press(tea.KeyEnd)
		if v := ansi.Strip(f.View().Content); !strings.HasSuffix(v, " 100%") {
			t.Fatalf("at the end:\n%s", v)
		}
		f.press(tea.KeyEscape, tea.KeyEscape)
		if f.thread || f.Full() {
			t.Fatal("a second Esc did not go back to the rows")
		}
	}
}

// TestZoomReads: my draft read to its end counts only at the width it was
// read at: z, and Esc back, ask for its end again, and full screen shows
// its end like any other.
func TestZoomReads(t *testing.T) {
	f := newFolding(t, 160, 30, 80)
	f.press(tea.KeyEnter, tea.KeyEnd)
	if f.View(); len(f.reads) != 1 {
		t.Fatal("the draft's end was not counted")
	}
	f.press(tea.KeyHome)
	f.View()
	f.press('z')
	if f.View(); len(f.reads) != 0 {
		t.Fatal("a read at another width still counts")
	}
	f.press(tea.KeyEnd)
	if f.View(); len(f.reads) != 1 {
		t.Fatal("the end read in full screen was not counted")
	}
	f.press(tea.KeyHome)
	f.View()
	f.press(tea.KeyEscape)
	if f.View(); len(f.reads) != 0 {
		t.Fatal("a read in full screen counts beside the rows")
	}
	f.press('z')
	if f.Focus(false); f.Full() || !f.thread {
		t.Fatal("losing the focus left the full screen on, or closed the thread")
	}
}

// TestZoomLazy: a frame of a long thread lays out no more of its exact text
// than it shows, in full screen too, and says about how far down it is.
func TestZoomLazy(t *testing.T) {
	f := newFolding(t, 160, 30, 0, doc(1, "bora", 20000))
	f.press(tea.KeyEnter, 'f')
	f.View()
	f.press(tea.KeyPgDown)
	f.View()
	f.press('z')
	if v := ansi.Strip(f.View().Content); !strings.Contains(v, "~") {
		t.Errorf("no guess of the place:\n%s", v)
	}
	if p := f.pane(f.selected(), f.paneW()); p.done() || len(p.lines) > 200 {
		t.Errorf("%d lines laid out", len(p.lines))
	}
}

// TestTableLossless: at every width a table shows each cell's words, in
// order and apart, unless layout says it hides something. Its cells hold
// runs of spaces, dashes and long words, its rows more or fewer cells.
func TestTableLossless(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	words := []string{"a", "10", "20", "-", "---", "word", "refund.failed", "é", strings.Repeat("x", 30), " ", "   ", "ığ"}
	for range 1500 {
		var b strings.Builder
		var want []string // the words of the lines but the separator, "|" apart
		columns := 1 + rnd.IntN(5)
		for i := range 2 + rnd.IntN(4) {
			if i == 1 {
				b.WriteString("|" + strings.Repeat("---|", columns) + "\n")
				continue
			}
			n := columns
			if rnd.IntN(8) == 0 {
				n = 1 + rnd.IntN(5)
			}
			b.WriteString("|")
			for range n {
				var c []string
				for range rnd.IntN(4) {
					c = append(c, words[rnd.IntN(len(words))])
				}
				b.WriteString(" " + strings.Join(c, "  ") + " |")
				want = append(want, strings.Fields(strings.Join(c, " "))...)
			}
			b.WriteString("\n")
		}
		for _, w := range []int{8, 12, 20, 34, 60, 92} {
			out, hides := layout(b.String(), w)
			if hides {
				continue
			}
			shown := ansi.Strip(strings.Join(out, "\n"))
			if strings.HasPrefix(shown, "|") { // as it is, cut anywhere
				if got, want := strings.ReplaceAll(shown, "\n", ""), strings.ReplaceAll(b.String(), "\n", ""); got != want {
					t.Fatalf("w %d: not as it is:\n%s\n%s", w, b.String(), shown)
				}
				continue
			}
			got := map[string]int{}
			for _, x := range strings.FieldsFunc(shown, func(r rune) bool { return strings.ContainsRune(" \n│|┼─:", r) }) {
				got[x]++
			}
			for _, x := range want {
				if len(x) > w-8 { // cut: its letters are counted below
					continue
				}
				if got[x]--; got[x] < 0 {
					t.Fatalf("w %d: %q is not shown as often as it is there:\n%s\n%s", w, x, b.String(), shown)
				}
			}
			if x := strings.Count(strings.Join(want, ""), "x"); strings.Count(shown, "x") < x {
				t.Fatalf("w %d: a long word is cut short:\n%s\n%s", w, b.String(), shown)
			}
		}
	}
}

// TestLayoutBounded: what a document as large as a message may be lays out
// to stays within a few times spare, and its text shown, whatever its tables
// repeat; a code line's colors take one look at it.
func TestLayoutBounded(t *testing.T) {
	const n = 250 << 10
	fill := func(s string) string { return strings.Repeat(s, n/len(s)) }
	wide := "|" + strings.Repeat("hhhh|", 40) + "\n|" + strings.Repeat("-|", 40) + "\n" + strings.Repeat("|"+strings.Repeat("a|", 40)+"\n", 20) + "\n"
	for name, s := range map[string]string{
		"a long name over many rows": "|" + strings.Repeat("h", 100<<10) + "|\n|-|\n" + strings.Repeat("|a|\n", 20000),
		"many columns":               fill("|a") + "|\n" + fill("|-")[:20] + "|\n|a|",
		"many tables":                fill(wide),
		"tall cells":                 "|" + strings.Repeat("h|", 10) + "\n|" + strings.Repeat("-|", 10) + "\n|" + strings.Repeat("a|", 9) + strings.Repeat("a ", n/2) + "|",
		"many rows":                  "|a a a a a a a a a a a a a a a a a a|b|\n|-|-|\n" + fill("|a|b|\n"),
		"escaped quotes":             "```go\n\"" + fill("\\\"") + "\n```",
	} {
		for _, w := range []int{34, 88} {
			size := 0
			for _, l := range markdown(s, w) {
				size += ansi.StringWidth(l)
			}
			if size > 8*spare {
				t.Errorf("%s, %d wide: laid out to %d columns", name, w, size)
			}
		}
	}
}

// TestCodeShown: a code block shows every character of its lines, long ones
// too, at any width, or hides: what its fence says when it does not fit.
func TestCodeShown(t *testing.T) {
	line := "curl  -H 'X-Key: ığ' https://example.com/" + strings.Repeat("a1/", 60) + " # end"
	for _, says := range []string{"", "sh", strings.Repeat("says ", 30)} {
		for w := 8; w < 120; w++ {
			out, hides := layout("```"+says+"\n"+line+"\n  # keep\n```", w)
			if hides {
				if says == "" || says == "sh" {
					t.Errorf("w %d: hides", w)
				}
				continue
			}
			got := ""
			for _, l := range out[1 : len(out)-1] {
				if ansi.StringWidth(l) > w {
					t.Fatalf("w %d: a line %d wide", w, ansi.StringWidth(l))
				}
				l = strings.TrimSpace(ansi.Strip(l))
				got += strings.TrimPrefix(strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(l, "│"), "│")), "↪ ")
			}
			squash := func(s string) string { return strings.ReplaceAll(s, " ", "") }
			if squash(got) != squash(line+"# keep") || !strings.Contains(squash(ansi.Strip(out[0])), squash(says)) {
				t.Fatalf("w %d: a character is not shown:\n%s", w, ansi.Strip(strings.Join(out, "\n")))
			}
		}
	}
}

// TestZoomStacked: Esc from full screen, at a table's names, stays at the
// table when it is stacked beside the rows, its names on no line of their
// own.
func TestZoomStacked(t *testing.T) {
	x := doc(1, "bora", 60)
	x.Msg.Body += "\n| " + strings.Repeat("name", 9) + " | " + strings.Repeat("other", 7) + " |\n|---|---|\n| first | row |\n| second | row |\n" + strings.Repeat("\nAfter.\n", 60)
	f := newFolding(t, 100, 20, 0, x)
	f.press(tea.KeyEnter)
	f.View()
	f.press('z')
	f.View()
	for range 200 {
		if f.at("name") == 0 {
			break
		}
		f.press(tea.KeyDown)
		f.View()
	}
	if f.at("name") != 0 {
		t.Fatal("the table's names never came to the top")
	}
	f.press(tea.KeyEscape)
	if v := f.screen(); !strings.HasPrefix(strings.TrimSpace(v[0]), "name") || !strings.Contains(strings.Join(v[:4], ""), ": first") {
		t.Errorf("not at the stacked table:\n%s", strings.Join(v, "\n"))
	}
}
