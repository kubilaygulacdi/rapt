package message

import (
	"strings"
	"unicode"
)

// Hidden reports whether r, written right after prev (0 at the start of
// the text), is a rune a terminal does not show as written: a control or
// other non-printing rune, a default-ignorable one (format characters such
// as bidi controls and zero-width ones, variation selectors, the combining
// grapheme joiner, the Hangul fillers), the blank braille pattern U+2800 or
// the Khitan filler U+16FE4. Newline and tab are not hidden.
//
// One exception: the style selectors U+FE0E and U+FE0F, once, right after
// a symbol, punctuation mark or digit. Emoji such as ⚠️, ✔️, ❤️ and 1️⃣ are
// written with them, and the selector only picks how its emoji is drawn.
// Anywhere else (a second selector, one after a letter, a space or the
// start of the text) a selector could carry text nobody sees.
//
// It is the one rule for text other people read: the approval gate, the
// responder's checks on an answer and a project's rules, and project cards.
func Hidden(prev, r rune) bool {
	if (r == 0xFE0E || r == 0xFE0F) && styled(prev) {
		return false
	}
	return r != '\n' && r != '\t' && (!unicode.IsPrint(r) || r == 0x2800 || r == 0x16FE4 ||
		unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point))
}

// styled reports whether r may take a style selector: a shown symbol,
// punctuation mark or ASCII digit.
func styled(r rune) bool {
	return ('0' <= r && r <= '9' || unicode.In(r, unicode.S, unicode.P)) && !Hidden(0, r)
}

// HasHidden reports whether s holds a Hidden rune.
func HasHidden(s string) bool {
	prev := rune(0)
	for _, r := range s {
		if Hidden(prev, r) {
			return true
		}
		prev = r
	}
	return false
}

// HasHiddenOrBreak reports whether s holds a Hidden rune, a newline or a
// tab: text meant for one line.
func HasHiddenOrBreak(s string) bool { return HasHidden(s) || strings.ContainsAny(s, "\n\t") }
