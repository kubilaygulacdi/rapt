package inbox

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// The reading screen's markdown: enough of it to read a long document
// comfortably, with no dependency beyond x/ansi. Each source line stays a
// line of its own (a paragraph's lines are not joined), wrapped at the
// width with its indent kept: headings bold, list items with their marker
// and a hanging indent, quotes and code blocks behind a faint bar, code
// lines never reflowed, tables with their columns aligned, **bold** bold.
// The text comes in printable (flow.Printable, flow.Tabs): this only
// adds styles.
//
// It drops some of a line's characters as markdown's marks, and cuts a
// few lines at the width: layout says when it did more than drop marks
// (hides), and the reading screen's read of my draft then counts for
// nothing at approve's popup (Model.reads).

var (
	mdHeading = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*\s*$`)
	mdItem    = regexp.MustCompile(`^(\s*)([-*+]|\d{1,9}[.)])\s+(.*)$`)
	mdQuote   = regexp.MustCompile(`^\s*>\s?(.*)$`)
	mdRule    = regexp.MustCompile(`^\s{0,3}([-*_])(\s*[-*_]){2,}\s*$`)
	mdFence   = regexp.MustCompile("^\\s*(```|~~~)")
	mdSep     = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$`)
)

// markdown lays out text, w columns wide, for reading.
func markdown(text string, w int) []string {
	out, _ := layout(text, w)
	return out
}

// layout is markdown's lines of text, w columns wide, and whether a
// person reading them can miss a character of text that is not one of
// markdown's marks: a heading's text ending in # (dropped as closing
// marks, as C# loses its #), ** or __ that touch a letter or digit
// outside the pair (dropped from inside a word, as snake__case__name
// shows snakecasename), a table's line of dashes other than its second
// (drawn as a rule, its cells gone), or a line cut at the width (a fence
// line, a list item indented as wide as the box).
func layout(text string, w int) (out []string, hides bool) {
	w = max(w, 8)
	hide := func(sp []span, touch bool) []span {
		hides = hides || touch
		return sp
	}
	src := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	fence := ""
	for i := 0; i < len(src); i++ {
		l := src[i]
		switch {
		case fence != "":
			if strings.HasPrefix(strings.TrimSpace(l), fence) {
				fence, hides = "", hides || ansi.StringWidth(l) > w
				out = append(out, faint.Styled(fit(l, w)))
				continue
			}
			for _, s := range hardwrap(l, w-2) {
				out = append(out, faint.Styled("│ ")+s)
			}
		case mdFence.MatchString(l):
			fence, hides = mdFence.FindStringSubmatch(l)[1], hides || ansi.StringWidth(l) > w
			out = append(out, faint.Styled(fit(l, w)))
		case strings.HasPrefix(strings.TrimSpace(l), "|"):
			j := i
			for j < len(src) && strings.HasPrefix(strings.TrimSpace(src[j]), "|") {
				if k := j - i; k != 1 && mdSep.MatchString(src[j]) && strings.Contains(src[j], "-") {
					hides = true // a rule, not the separator
				}
				j++
			}
			out = append(out, table(src[i:j], w)...)
			i = j - 1
		case mdHeading.MatchString(l):
			sm := mdHeading.FindStringSubmatch(l)
			st := bold
			if len(sm[1]) == 1 {
				st = ansi.Style{}.Bold().Underline(true)
			}
			hides = hides || strings.TrimSpace(l[len(sm[1]):]) != sm[2]
			out = append(out, wrap(hide(spans(sm[2])), w, "", "", st)...)
		case mdRule.MatchString(l):
			out = append(out, faint.Styled(strings.Repeat("─", w)))
		case mdItem.MatchString(l):
			sm := mdItem.FindStringSubmatch(l)
			mark := sm[2]
			if strings.Contains("-*+", mark) {
				mark = "•"
			}
			lead := sm[1] + mark + " "
			out = append(out, wrap(hide(spans(sm[3])), w, lead, strings.Repeat(" ", ansi.StringWidth(lead)), ansi.Style{})...)
		case mdQuote.MatchString(l):
			q := faint.Styled("│ ")
			out = append(out, wrap(hide(spans(mdQuote.FindStringSubmatch(l)[1])), w, q, q, ansi.Style{})...)
		default:
			rest := strings.TrimLeft(l, " ")
			ind := strings.Repeat(" ", min(len(l)-len(rest), w/2))
			out = append(out, wrap(hide(spans(rest)), w, ind, ind, ansi.Style{})...)
		}
	}
	for _, l := range out {
		hides = hides || ansi.StringWidth(l) > w // cut where it shows
	}
	return out, hides
}

// span is a piece of a line's text, bold or not.
type span struct {
	text string
	bold bool
}

// inline is s's spans: **…** and __…__ bold, with their marks dropped;
// a `code` span as it is, marks and all, nothing inside it bold.
func inline(s string) []span {
	out, _ := spans(s)
	return out
}

// spans is inline's spans of s, and whether a pair of marks it dropped
// touches a letter or digit outside it: inside a word, where the marks
// are the text's own.
func spans(s string) (out []span, touch bool) {
	word := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	prev := rune(0) // the last rune of the text before s
	add := func(t string, b bool) {
		if t == "" {
			return
		}
		prev, _ = utf8.DecodeLastRuneInString(t)
		if n := len(out); n > 0 && out[n-1].bold == b {
			out[n-1].text += t
			return
		}
		out = append(out, span{t, b})
	}
	for s != "" {
		i := strings.IndexAny(s, "`*_")
		if i < 0 {
			add(s, false)
			break
		}
		add(s[:i], false)
		s = s[i:]
		switch {
		case s[0] == '`':
			if j := strings.IndexByte(s[1:], '`'); j >= 0 {
				add(s[:j+2], false)
				s = s[j+2:]
				continue
			}
		case strings.HasPrefix(s, "**") || strings.HasPrefix(s, "__"):
			if j := strings.Index(s[2:], s[:2]); j > 0 {
				next, _ := utf8.DecodeRuneInString(s[j+4:])
				touch = touch || word(prev) || word(next)
				add(s[2:j+2], true)
				s = s[j+4:]
				continue
			}
		}
		add(s[:1], false)
		s = s[1:]
	}
	return out, touch
}

// cell is one rune of a line to wrap, and whether it is bold.
type cell struct {
	r    rune
	w    int
	bold bool
}

// wrap lays out sp at most w columns wide, at spaces where it can, a word
// wider than a line cut where it must: the first line after first, the
// rest after rest (each prefix as wide as the other), in style st with
// the bold spans bold too.
func wrap(sp []span, w int, first, rest string, st ansi.Style) []string {
	var cs []cell
	for _, s := range sp {
		for _, r := range s.text {
			cs = append(cs, cell{r, max(ansi.StringWidth(string(r)), 0), s.bold})
		}
	}
	room := max(w-ansi.StringWidth(first), 4)
	var lines [][]cell
	var cur []cell
	width := 0
	for i := 0; i < len(cs); {
		j := i // a word, or a run of spaces
		for space := cs[i].r == ' '; j < len(cs) && (cs[j].r == ' ') == space; j++ {
		}
		word, ww := cs[i:j], 0
		for _, c := range word {
			ww += c.w
		}
		switch {
		case word[0].r == ' ' && width+ww > room: // spaces at a line's end go
		case width+ww <= room:
			cur, width = append(cur, word...), width+ww
		case width > 0 && ww <= room:
			lines, cur, width = append(lines, cur), clone(word), ww
		default: // wider than a line: cut it
			for _, c := range word {
				if width+c.w > room && width > 0 {
					lines, cur, width = append(lines, cur), nil, 0
				}
				cur, width = append(cur, c), width+c.w
			}
		}
		i = j
	}
	lines = append(lines, cur)
	out := make([]string, len(lines))
	for n, l := range lines {
		var b strings.Builder
		b.WriteString(map[bool]string{true: first, false: rest}[n == 0])
		for k := 0; k < len(l); {
			e := k
			for e < len(l) && l[e].bold == l[k].bold {
				e++
			}
			s := st
			if l[k].bold {
				s = append(ansi.Style(nil), st...).Bold()
			}
			var t strings.Builder
			for _, c := range l[k:e] {
				t.WriteRune(c.r)
			}
			if len(s) == 0 {
				b.WriteString(t.String())
			} else {
				b.WriteString(s.Styled(t.String()))
			}
			k = e
		}
		out[n] = b.String()
	}
	return out
}

// clone is a copy of cs, so a line never shares its backing array.
func clone(cs []cell) []cell { return append([]cell(nil), cs...) }

// hardwrap cuts l, which keeps its spaces, into lines w columns wide: a
// code line, never reflowed.
func hardwrap(l string, w int) []string {
	if l == "" {
		return []string{""}
	}
	return strings.Split(ansi.Hardwrap(l, max(w, 4), true), "\n")
}

// table lays out ls, the lines of a table, with its columns aligned and
// its separator line as a rule, if it fits in w; else each line wrapped
// as it is.
func table(ls []string, w int) []string {
	var rows [][]string
	sep := -1
	for i, l := range ls {
		if mdSep.MatchString(l) && strings.Contains(l, "-") {
			if sep < 0 {
				sep = i
			}
			rows = append(rows, nil)
			continue
		}
		rows = append(rows, cells(l))
	}
	var widths []int
	for _, r := range rows {
		for i, c := range r {
			if i >= len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], ansi.StringWidth(c))
		}
	}
	total := 0
	for _, cw := range widths {
		total += cw + 3
	}
	if len(widths) == 0 || total-1 > w {
		var out []string
		for _, l := range ls {
			out = append(out, hardwrap(l, w)...)
		}
		return out
	}
	var out []string
	for i, r := range rows {
		if r == nil {
			var parts []string
			for _, cw := range widths {
				parts = append(parts, strings.Repeat("─", cw+2))
			}
			out = append(out, faint.Styled(strings.Join(parts, "┼")))
			continue
		}
		var parts []string
		for k, cw := range widths {
			c := ""
			if k < len(r) {
				c = r[k]
			}
			c = " " + c + strings.Repeat(" ", cw-ansi.StringWidth(c)) + " "
			if sep > i {
				c = bold.Styled(c)
			}
			parts = append(parts, c)
		}
		out = append(out, strings.Join(parts, faint.Styled("│")))
	}
	return out
}

// cells is a table line's cells, trimmed, with its outer bars dropped; \|
// stays in its cell.
func cells(l string) []string {
	l = strings.TrimSpace(l)
	l = strings.TrimPrefix(l, "|")
	if strings.HasSuffix(l, "|") && !strings.HasSuffix(l, `\|`) {
		l = l[:len(l)-1]
	}
	var out []string
	var c strings.Builder
	for i := 0; i < len(l); i++ {
		switch {
		case l[i] == '\\' && i+1 < len(l) && l[i+1] == '|':
			c.WriteString(`\|`)
			i++
		case l[i] == '|':
			out, c = append(out, strings.TrimSpace(c.String())), strings.Builder{}
		default:
			c.WriteByte(l[i])
		}
	}
	return append(out, strings.TrimSpace(c.String()))
}
