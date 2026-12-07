package message

import (
	"strings"
	"unicode"
)

// Hidden reports whether r, written right after prev (0 at the start of
// the text), is a rune a terminal does not show as written: a control or
// other non-printing rune, a default-ignorable one (format characters such
// as bidi controls and zero-width ones, variation selectors, the combining
// grapheme joiner, the Hangul fillers), or a printable rune fonts draw
// blank: the blank braille pattern U+2800, the Khitan filler U+16FE4 and
// the musical null notehead U+1D159. Newline and tab are not hidden.
//
// One exception: the style selectors U+FE0E and U+FE0F, once, right after
// a rune Unicode defines a text and an emoji style for (emojiBase), such as
// ⚠️, ✔️, ❤️ and ©️: the selector picks how that emoji is drawn, so it shows.
// Anywhere else (after ASCII, other punctuation, a letter, a space, another
// selector or at the start of the text) a terminal draws nothing for it,
// and whether it is there could carry text nobody sees. So keycaps such as
// 1️⃣ are refused: the selector after a digit shows only with the keycap,
// and a digit alone could carry one unseen.
//
// It is the one rule for text other people read: the approval gate, the
// responder's checks on an answer and a project's rules, and project cards.
func Hidden(prev, r rune) bool {
	if (r == 0xFE0E || r == 0xFE0F) && unicode.Is(emojiBase, prev) {
		return false
	}
	return r != '\n' && r != '\t' && (!unicode.IsPrint(r) || r == 0x2800 || r == 0x16FE4 || r == 0x1D159 ||
		unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point))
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
