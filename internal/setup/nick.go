package setup

import (
	"strings"
	"unicode"

	"github.com/kubilaygulacdi/rapt/internal/identity"
)

// fold is the plain ASCII of the letters names are written with most,
// lower case: what a nick keeps of them.
var fold = map[rune]string{
	'à': "a", 'á': "a", 'â': "a", 'ã': "a", 'ä': "a", 'å': "a", 'ā': "a", 'ă': "a", 'ą': "a",
	'æ': "ae", 'ç': "c", 'ć': "c", 'č': "c", 'ď': "d", 'đ': "d", 'ð': "d",
	'è': "e", 'é': "e", 'ê': "e", 'ë': "e", 'ē': "e", 'ė': "e", 'ę': "e", 'ě': "e",
	'ğ': "g", 'ì': "i", 'í': "i", 'î': "i", 'ï': "i", 'ī': "i", 'į': "i", 'ı': "i",
	'ł': "l", 'ľ': "l", 'ñ': "n", 'ń': "n", 'ň': "n",
	'ò': "o", 'ó': "o", 'ô': "o", 'õ': "o", 'ö': "o", 'ø': "o", 'ō': "o", 'ő': "o", 'œ': "oe",
	'ř': "r", 'ś': "s", 'š': "s", 'ş': "s", 'ș': "s", 'ß': "ss", 'ť': "t", 'ț': "t", 'þ': "th",
	'ù': "u", 'ú': "u", 'û': "u", 'ü': "u", 'ū': "u", 'ů': "u", 'ű': "u", 'ų': "u",
	'ý': "y", 'ÿ': "y", 'ź': "z", 'ż': "z", 'ž': "z",
}

// Nick is the nick rapt suggests for name, a person's name: its first
// word, folded to plain ASCII (Ada Yılmaz is ada), else its words joined
// with -; "" if that makes no valid nick (identity.ValidHandle), as for a
// name in another script.
func Nick(name string) string {
	var words []string
	for _, w := range strings.FieldsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || r == '-' || r == '.' || r == '_' }) {
		var b strings.Builder
		for _, r := range w {
			r = unicode.ToLower(r)
			switch {
			case r == 'i' && strings.HasSuffix(b.String(), "i̇"): // İ lowered is i and a dot
			case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
				b.WriteRune(r)
			case fold[r] != "":
				b.WriteString(fold[r])
			}
		}
		if b.Len() > 0 {
			words = append(words, b.String())
		}
	}
	for _, h := range []string{first(words), strings.Join(words, "-")} {
		if len(h) > 32 {
			h = strings.TrimRight(h[:32], "-")
		}
		if identity.ValidHandle(h) == nil {
			return h
		}
	}
	return ""
}

func first(l []string) string {
	if len(l) == 0 {
		return ""
	}
	return l[0]
}
