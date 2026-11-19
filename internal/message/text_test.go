package message

import "testing"

// TestHidden: the one rule for what a terminal does not show as written.
// A style selector is shown only once, right after a symbol, punctuation
// mark or digit.
func TestHidden(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want bool
	}{
		{"plain text, tabs\tand lines\n", false},
		{"é ü 中文 ↔ ✓", false},
		{"⚠️ ✔️ ❤️ ‼️ ©️ #️⃣ 1️⃣", false},
		{"text style ⚠︎", false},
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
	} {
		if got := HasHidden(tt.in); got != tt.want {
			t.Errorf("HasHidden(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
	if !HasHiddenOrBreak("a\nb") || !HasHiddenOrBreak("a\tb") || HasHiddenOrBreak("a ⚠️ b") {
		t.Error("HasHiddenOrBreak does not refuse exactly hidden runes, newlines and tabs")
	}
}
