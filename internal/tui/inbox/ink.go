package inbox

import (
	"regexp"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// The reading screen's colors: few, so the text stays the text. A code
// block sets both its text's color and its background, so it reads on a
// light terminal too.
var (
	blue      = ansi.Style{}.ForegroundColor(ansi.IndexedColor(75))
	section   = ansi.Style{}.Bold().ForegroundColor(ansi.IndexedColor(75))
	important = ansi.Style{}.Bold().ForegroundColor(ansi.Yellow)
	block     = ansi.Style{}.ForegroundColor(ansi.IndexedColor(252)).BackgroundColor(ansi.IndexedColor(236))
)

// ink is what a piece of text is, and so its color.
type ink byte

const (
	normal  ink = iota
	strong      // **bold**
	code        // a `code` span
	tick        // its marks
	keyword     // the rest in a code block: a word of the language's
	quoted      // a string
	figure      // a number
	key         // a field's name
	comment     // a comment
	added       // a diff's lines
	removed
)

// inks are the colors of the inks that only have one.
var inks = map[ink]ansi.IndexedColor{code: 141, tick: 97, keyword: 110, quoted: 150, figure: 180, key: 110, comment: 245, added: 114, removed: 174}

// on is k over style st.
func (k ink) on(st ansi.Style) ansi.Style {
	if k == strong {
		return slices.Clone(st).Bold()
	} else if c, ok := inks[k]; ok {
		return slices.Clone(st).ForegroundColor(c)
	}
	return st
}

// remarks is what starts a comment, by language.
var remarks = map[string]string{}

// words are the languages' words, one set for all: a light touch, not a
// parser.
var words = map[string]bool{}

func init() {
	for mark, langs := range map[string]string{
		"#":  "sh bash zsh shell console py python yaml yml toml rb ruby dockerfile make makefile ini env",
		"//": "go js javascript ts typescript jsx tsx java kotlin kt swift rust rs c cpp cs csharp php json5 jsonc proto scss",
		"--": "sql lua",
	} {
		for _, l := range strings.Fields(langs) {
			remarks[l] = mark
		}
	}
	for _, w := range strings.Fields(`func function def fn return if then else elif fi for range while do done in case switch esac break continue
		var let const type struct interface enum class package import export from as new try catch finally except raise throw throws
		async await public private protected static void defer go chan map select insert into values update set delete create alter table
		where join left inner on and or not order by group having limit begin commit message service rpc`) {
		words[w] = true
	}
}

var (
	codeKey    = regexp.MustCompile(`^(\s*(?:- )?)([A-Za-z_][\w.-]*)(:(?:\s|$))`)
	codeNumber = regexp.MustCompile(`^\d+(?:[._]\d+)*`)
	codeWord   = regexp.MustCompile(`^[A-Za-z_]\w*`)
	codeMethod = regexp.MustCompile(`^(\s*)(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)(\s)`)
)

// highlight is l, a line of a code block in lang, "" if it says none, in
// inks. The spans' text joined is l: it only colors. It looks at one line
// alone, so a string or comment over several is plain after its first.
func highlight(l, lang string) (out []span) {
	add := func(t string, k ink) {
		if t != "" {
			out = append(out, span{t, k})
		}
	}
	if lang == "diff" || lang == "patch" {
		switch {
		case strings.HasPrefix(l, "+"):
			return []span{{l, added}}
		case strings.HasPrefix(l, "-"):
			return []span{{l, removed}}
		case strings.HasPrefix(l, "@@"):
			return []span{{l, comment}}
		}
		return []span{{l, normal}}
	}
	i := 0
	if m := codeMethod.FindStringSubmatch(l); m != nil {
		add(m[1], normal)
		add(m[2], keyword)
		i = len(m[1] + m[2])
	} else if m := codeKey.FindStringSubmatch(l); m != nil && (lang == "yaml" || lang == "yml" || lang == "http") {
		add(m[1], normal)
		add(m[2], key)
		i = len(m[1] + m[2])
	}
	inWord := func(b byte) bool {
		return b == '_' || b == '-' || b == '.' || b >= '0' && b <= '9' || b|0x20 >= 'a' && b|0x20 <= 'z' || b >= 0x80
	}
	mark, start := remarks[lang], i // start: of the plain text not added yet
	open := map[byte]bool{}         // the quotes not closed in l: one look at its end for each
	take := func(n int, k ink) {
		add(l[start:i], normal)
		add(l[i:i+n], k)
		i += n
		start = i
	}
	for i < len(l) {
		c, edge := l[i], i == 0 || !inWord(l[i-1])
		switch {
		case mark != "" && strings.HasPrefix(l[i:], mark) && (i == 0 || l[i-1] == ' '):
			take(len(l)-i, comment)
		case c == '"' || (c == '\'' || c == '`') && edge && lang != "":
			n := 0
			if !open[c] {
				n = closing(l[i:])
			}
			if n == 0 {
				open[c] = true
				i++
				continue
			}
			k := quoted
			if strings.HasPrefix(strings.TrimLeft(l[i+n:], " "), ":") {
				k = key
			}
			take(n, k)
		case edge && c >= '0' && c <= '9':
			n := len(codeNumber.FindString(l[i:]))
			if i+n < len(l) && inWord(l[i+n]) { // an id, a date, a version
				i += n
				continue
			}
			take(n, figure)
		case edge && codeWord.MatchString(l[i:]):
			w := codeWord.FindString(l[i:])
			switch low := strings.ToLower(w); {
			case low == "true" || low == "false" || low == "null" || low == "nil" || low == "none":
				take(len(w), figure)
			case mark != "" && (words[w] || lang == "sql" && words[low]):
				take(len(w), keyword)
			default:
				i += len(w)
			}
		default:
			i++
		}
	}
	add(l[start:], normal)
	return out
}

// closing is the length of the string s starts with, its quotes too, 0 if
// it does not end in s.
func closing(s string) int {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case s[0]:
			return i + 1
		}
	}
	return 0
}
