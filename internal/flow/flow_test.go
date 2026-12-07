package flow

import "testing"

// TestPrintable: what a terminal shows as nothing, or as a blank it can't
// tell from others, is marked; everything else is kept as it is.
func TestPrintable(t *testing.T) {
	for in, want := range map[string]string{
		"plain text, tabs\tand é ü ö 中文 ↔\n":     "plain text, tabs\tand é ü ö 中文 ↔\n",
		"bidi \u202e and zero-width \u200b\n":    "bidi <U+202E> and zero-width <U+200B>\n",
		"selectors \ufe00\U000e0100\n":           "selectors <U+FE00><U+E0100>\n",
		"fillers \u115f\u1160\u3164\uffa0\n":     "fillers <U+115F><U+1160><U+3164><U+FFA0>\n",
		"cgj \u034f and braille \u2800\n":        "cgj <U+034F> and braille <U+2800>\n",
		"trailing  \t\nnext":                     "trailing<U+0020><U+0020><U+0009>\nnext",
		"khitan filler \U00016fe4\n":             "khitan filler <U+16FE4>\n",
		"escape \x1b[2J and nbsp \u00a0\n":       "escape <U+001B>[2J and nbsp <U+00A0>\n",
		"emoji ⚠️ ✔︎ ❤️\n":                       "emoji ⚠️ ✔︎ ❤️\n",
		"keycap 1\ufe0f\u20e3 and dot .\ufe0e\n": "keycap 1<U+FE0F>\u20e3 and dot .<U+FE0E>\n",
		"null notehead \U0001d159\n":             "null notehead <U+1D159>\n",
		"twice ⚠\ufe0f\ufe0f\n":                  "twice ⚠\ufe0f<U+FE0F>\n",
		"after a letter x\ufe0f\n":               "after a letter x<U+FE0F>\n",
		"\ufe0fat the start\n⚠\n\ufe0f":          "<U+FE0F>at the start\n⚠\n<U+FE0F>",
	} {
		if got := Printable(in); got != want {
			t.Errorf("Printable(%q) = %q, want %q", in, got, want)
		}
	}
}
