package message

import "testing"

// TestHidden: the one rule for what a terminal does not show as written.
// A style selector is shown only once, right after a rune Unicode defines
// an emoji style for.
func TestHidden(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want bool
	}{
		{"plain text, tabs\tand lines\n", false},
		{"é ü 中文 ↔ ✓", false},
		{"⚠️ ✔️ ❤️ ‼️ ©️ ↔️ ☺️ 🖥️", false},
		{"text style ⚠︎ ✔︎ ©︎", false},
		{"after a period .\ufe0e", true},
		{"after a comma ,\ufe0f", true},
		{"after a paren )\ufe0f", true},
		{"after a digit 1\ufe0f", true},
		{"keycap 1\ufe0f\u20e3", true},
		{"keycap #\ufe0f\u20e3", true},
		{"after punctuation outside ASCII …\ufe0f", true},
		{"after an arrow without an emoji style →\ufe0f", true},
		{"after a dash —\ufe0e", true},
		{"keycap without a selector 1\u20e3", false},
		{"️ at the start", true},
		{"after a letter a️", true},
		{"after a space ️", true},
		{"twice ⚠️️", true},
		{"other selector ⚠︀", true},
		{"supplementary selector ⚠\U000e0100", true},
		{"after a hidden rune ​️", true},
		{"bidi ‮", true},
		{"zero-width ​", true},
		{"tag \U000e0049", true},
		{"escape \x1b[2J", true},
		{"cr \r", true},
		{"nbsp  ", true},
		{"cgj ͏", true},
		{"filler ㅤ", true},
		{"braille blank ⠀", true},
		{"khitan filler \U00016fe4", true},
		{"null notehead \U0001d159", true},
	} {
		if got := HasHidden(tt.in); got != tt.want {
			t.Errorf("HasHidden(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
	if !HasHiddenOrBreak("a\nb") || !HasHiddenOrBreak("a\tb") || HasHiddenOrBreak("a ⚠️ b") {
		t.Error("HasHiddenOrBreak does not refuse exactly hidden runes, newlines and tabs")
	}
}
