package inbox

import (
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
