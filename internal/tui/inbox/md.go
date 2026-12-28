package inbox

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// The reading screen's markdown: enough of it to read a long document
// comfortably, with no dependency beyond x/ansi. Each source line stays a
// line of its own (a paragraph's lines are not joined), wrapped at the
// width with its indent kept: the title bold over a rule, a section's
// heading light blue after a bar with its text indented under it, list
// items with their marker and a hanging indent, quotes behind a bar
// (yellow for an important one), code in a frame, lightly colored
// (highlight), its lines never reflowed, tables with their columns
// aligned, **bold** bold, `code` violet. The text comes in printable
// (flow.Printable, flow.Tabs): this only adds styles.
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
	mdFence   = regexp.MustCompile("^\\s*(`{3,}|~{3,})(.*)$")
	mdAlert   = regexp.MustCompile(`(?i)^\W*(important|warning|caution|attention|breaking)\b`)
	mdSep     = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$`)
)

// markdown lays out text, w columns wide, for reading.
func markdown(text string, w int) []string { return typeset(text, w).out }

// layout is markdown's lines of text, w columns wide, and whether a
// person reading them can miss a character of the text, or read it as
// something else, beyond markdown's plain marks. It errs on the side of
// hiding: a heading's text ending in # (dropped as closing marks, as C#
// loses its #); a pair of ** that is not plain emphasis, or any pair of __
// (spans: x ** 2 + y ** 2 loses its operators, src/**/*.go its stars); a
// rule of mixed marks (-*-); a quote's > followed by text (>=5 reads as
// "=5"); a list item marked + (which may be a sum's); a table's line of
// dashes other than its second (drawn as a rule, its cells gone); a line
// that may not fit the width as flow.Screen counts it (cols: what a fence
// line says after its marks, a list item indented as wide as the box, wide
// text); a code block never closed.
func layout(text string, w int) (out []string, hides bool) {
	g := typeset(text, w)
	return g.out, g.hides
}

// Widths of the text itself: under sectionW a section's text is not
// indented under its heading, under frameW code has a bar, not a frame.
const sectionW, frameW = 56, 28

// page is text laid out w columns wide: its lines, the source line each
// comes from, and layout's hides.
type page struct {
	w     int
	in    int // the indent of the section's text
	out   []string
	from  []int
	hides bool
	used  int // of spare
}

// put adds lines from source line src, in columns from the left. One that
// may be cut where it shows, but for spaces at its end, hides.
func (g *page) put(src, in int, lines ...string) {
	for _, l := range lines {
		g.hides = g.hides || in+cols(strings.TrimRight(ansi.Strip(l), " ")) > g.w
		if l != "" {
			l = strings.Repeat(" ", in) + l
		}
		g.out, g.from = append(g.out, l), append(g.from, src)
	}
}

// spans is spans of s, noting what it may hide.
func (g *page) spans(s string) []span {
	sp, touch := spans(s)
	g.hides = g.hides || touch
	return sp
}

// typeset lays out text, w columns wide.
func typeset(text string, w int) *page {
	g := &page{w: max(w, 8)}
	src := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	alert := false // the section is an important one
	for i := 0; i < len(src); i++ {
		l, room := src[i], g.w-g.in
		switch {
		case opens(l):
			i = g.code(src, i)
		case strings.HasPrefix(strings.TrimSpace(l), "|"):
			j := i
			for j < len(src) && strings.HasPrefix(strings.TrimSpace(src[j]), "|") {
				if k := j - i; k != 1 && mdSep.MatchString(src[j]) && strings.Contains(src[j], "-") {
					g.hides = true // not where a separator goes: it may be meant for one
				}
				j++
			}
			g.table(src[i:j], i)
			i = j - 1
		case mdHeading.MatchString(l):
			sm := mdHeading.FindStringSubmatch(l)
			g.hides = g.hides || strings.TrimSpace(l[len(sm[1]):]) != sm[2]
			sp := g.spans(sm[2])
			alert = mdAlert.MatchString(sm[2])
			if n := len(g.out); n > 0 && g.out[n-1] != "" {
				g.put(i, 0, "")
			}
			switch level := len(sm[1]); {
			case level == 1:
				g.in = 0
				lines, tw := wrap(sp, g.w, "", "", bold), 0
				for _, t := range lines {
					tw = max(tw, ansi.StringWidth(t))
				}
				g.put(i, 0, lines...)
				g.put(i, 0, blue.Styled(strings.Repeat("─", min(tw, g.w))))
				continue
			case level == 2:
				if g.in = 0; g.w >= sectionW {
					g.in = 2
				}
				bar := blue.Styled("▌ ")
				g.put(i, 0, wrap(sp, g.w, bar, bar, section)...)
			case level == 3:
				g.put(i, g.in, wrap(sp, room, "", "", section)...)
			default:
				g.put(i, g.in, wrap(sp, room, "", "", blue)...)
			}
			for i+1 < len(src) && src[i+1] == "" { // its text goes right under it
				i++
			}
		case mdRule.MatchString(l):
			marks := strings.ReplaceAll(strings.TrimSpace(l), " ", "")
			g.hides = g.hides || strings.Trim(marks, marks[:1]) != "" // mixed: -*-
			g.put(i, g.in, faint.Styled(strings.Repeat("─", room)))
		case mdItem.MatchString(l):
			sm := mdItem.FindStringSubmatch(l)
			mark := sm[2]
			g.hides = g.hides || mark == "+" // + 1 may be a sum, not an item
			if strings.Contains("-*+", mark) {
				mark = "•"
			}
			lead := sm[1] + blue.Styled(mark) + " "
			g.put(i, g.in, wrap(g.spans(sm[3]), room, lead, strings.Repeat(" ", ansi.StringWidth(lead)), nil)...)
		case mdQuote.MatchString(l):
			bar, first := faint, mdQuote.FindStringSubmatch(l)[1]
			hot := alert || mdAlert.MatchString(first)
			for ; i < len(src) && mdQuote.MatchString(src[i]); i++ {
				if t := strings.TrimLeft(src[i], " \t")[1:]; t != "" && t[0] != ' ' {
					g.hides = true // >=5 shows as "│ =5"
				}
				t := mdQuote.FindStringSubmatch(src[i])[1]
				var st ansi.Style
				if hot {
					if bar = yellow; strings.HasPrefix(t, "[!") {
						st = important
					}
				}
				q := bar.Styled("│ ")
				g.put(i, g.in, wrap(g.spans(t), room, q, q, st)...)
			}
			i--
		default:
			rest := strings.TrimLeft(l, " ")
			ind := strings.Repeat(" ", min(len(l)-len(rest), room/2))
			g.put(i, g.in, wrap(g.spans(rest), room, ind, ind, nil)...)
		}
	}
	return g
}

// fence is the marks of l if it opens a code block, "" if not: three or more
// ` or ~, and what it says after them, the language. After ` marks that
// holds no `: ```x``` y is text.
func fence(l string) (mark, says string) {
	sm := mdFence.FindStringSubmatch(l)
	if sm == nil || sm[1][0] == '`' && strings.Contains(sm[2], "`") {
		return "", ""
	}
	return sm[1], strings.TrimSpace(sm[2])
}

// opens reports whether l opens a code block.
func opens(l string) bool {
	mark, _ := fence(l)
	return mark != ""
}

// closes reports whether l ends the block that mark opened: nothing but as
// many of its marks, or more. Any other line is code, a shorter fence too.
func closes(l, mark string) bool {
	l = strings.TrimSpace(l)
	return len(l) >= len(mark) && strings.Trim(l, mark[:1]) == ""
}

// code lays out the code block that starts at src[i], to its closing fence
// or the text's end, and returns its last line: a frame as wide as its
// longest line that says its language, or, in a narrow box, the fences as
// they are with a bar before the code. What a long line wraps onto starts
// with ↪. A block never closed says so, and hides: the rest of the text is
// code only for want of a fence.
func (g *page) code(src []string, i int) int {
	mark, says := fence(src[i])
	lang, _, _ := strings.Cut(strings.ToLower(says), " ")
	end, long := i+1, cols(says)+2
	for ; end < len(src) && !closes(src[end], mark); end++ {
		long = max(long, cols(src[end]))
	}
	w, framed := g.w-g.in, g.w-g.in >= frameW
	inner := w - 2
	if framed {
		w = min(max(long+4, frameW), w)
		inner = w - 4
	}
	edge := func(at int, raw, left, t, right string) {
		if !framed {
			g.hides = g.hides || cols(raw) > w
			g.put(at, g.in, faint.Styled(fit(raw, w)))
			return
		}
		if t != "" {
			g.hides = g.hides || cols(t) > w-6
			t = " " + fit(t, w-6) + " "
		}
		g.put(at, g.in, faint.Styled(left+"─"+t+strings.Repeat("─", max(w-3-ansi.StringWidth(t), 0))+right))
	}
	edge(i, src[i], "┌", says, "┐")
	for at := i + 1; at < end; at++ {
		cs := cells(highlight(src[at], lang))
		rows := cut(cs, inner)
		if len(rows) > 1 {
			rows = append(rows[:1:1], cut(cs[len(rows[0]):], inner-2)...)
		}
		for n, r := range rows {
			more := ""
			if n > 0 {
				more = "↪ "
			}
			if !framed {
				g.put(at, g.in, faint.Styled("│ "+more)+paint(r, nil))
				continue
			}
			t := comment.on(block).Styled(more) + paint(r, block)
			fill := strings.Repeat(" ", max(inner-ansi.StringWidth(t), 0))
			// Only the frame's right side may be pushed over, never the code:
			// cut kept that within inner as cols counts it.
			g.out = append(g.out, strings.Repeat(" ", g.in)+faint.Styled("│")+block.Styled(" ")+t+block.Styled(fill+" ")+faint.Styled("│"))
			g.from = append(g.from, at)
		}
	}
	if end == len(src) {
		g.hides = true
		edge(end-1, "(not closed)", "└", "not closed", "┘")
		return end - 1
	}
	edge(end, src[end], "└", "", "┘")
	return end
}

// cols is how many columns s, laid out by rapt, may take on a terminal,
// counted as flow.Screen counts the text so the terminal never cuts it: a
// rune outside ASCII two. The glyphs rapt draws itself (a gutter or a
// quote's │, a heading's ▌, a bullet, a rule, a table's or a frame's lines, a
// tab's →) count one, the
// width rapt draws them at, as every frame of rapt ui is drawn: md.go
// reserves that width for them before it wraps the text after them, so
// they never push a line over (flow.Screen counts its gutter's │ as two
// only because it counts every rune outside ASCII so).
func cols(s string) int {
	n := 0
	for _, r := range ansi.Strip(s) {
		n += runeCols(r)
	}
	return n
}

// runeCols is cols of r alone.
func runeCols(r rune) int {
	if r < 0x80 || strings.ContainsRune("│•─┼→↪▌┌┐└┘", r) {
		return 1
	}
	return 2
}

// span is a piece of a line's text in one ink.
type span struct {
	text string
	ink  ink
}

// inline is s's spans: **…** and __…__ bold, with their marks dropped;
// a `code` span violet, its marks kept, nothing inside it bold.
func inline(s string) []span {
	out, _ := spans(s)
	return out
}

// spans is inline's spans of s, and whether a pair of marks it dropped
// may be the text's own: any pair of __ (__init__ shows "init"), and a
// pair of ** but plain emphasis, its text starting and ending with no
// space, after the line's start or a space, before its end, a space or
// one of .,;:!?) (x ** 2 + y ** 2, src/**/*.go).
func spans(s string) (out []span, touch bool) {
	prev := rune(0) // the last rune of the text before s; 0 at the line's start
	add := func(t string, b ink) {
		if t == "" {
			return
		}
		prev, _ = utf8.DecodeLastRuneInString(t)
		if n := len(out); n > 0 && out[n-1].ink == b {
			out[n-1].text += t
			return
		}
		out = append(out, span{t, b})
	}
	for s != "" {
		i := strings.IndexAny(s, "`*_")
		if i < 0 {
			add(s, normal)
			break
		}
		add(s[:i], normal)
		s = s[i:]
		switch {
		case s[0] == '`':
			if j := strings.IndexByte(s[1:], '`'); j >= 0 {
				add("`", tick)
				add(s[1:j+1], code)
				add("`", tick)
				s = s[j+2:]
				continue
			}
		case strings.HasPrefix(s, "**") || strings.HasPrefix(s, "__"):
			if j := strings.Index(s[2:], s[:2]); j > 0 {
				inner, after := s[2:j+2], s[j+4:]
				first, _ := utf8.DecodeRuneInString(inner)
				last, _ := utf8.DecodeLastRuneInString(inner)
				next, _ := utf8.DecodeRuneInString(after)
				clean := s[:2] == "**" && !unicode.IsSpace(first) && !unicode.IsSpace(last) &&
					(prev == 0 || unicode.IsSpace(prev)) && (after == "" || unicode.IsSpace(next) || strings.ContainsRune(".,;:!?)", next))
				touch = touch || !clean
				add(inner, strong)
				s = s[j+4:]
				continue
			}
		}
		add(s[:1], normal)
		s = s[1:]
	}
	return out, touch
}

// cell is one rune of a line to wrap, and its ink.
type cell struct {
	r   rune
	w   int
	ink ink
}

// cells is sp as cells, as wide as cols counts them.
func cells(sp []span) (cs []cell) {
	for _, s := range sp {
		for _, r := range s.text {
			cs = append(cs, cell{r, runeCols(r), s.ink})
		}
	}
	return cs
}

// width is how many columns cs takes.
func width(cs []cell) (n int) {
	for _, c := range cs {
		n += c.w
	}
	return n
}

// paint is cs in style st, each ink over it.
func paint(cs []cell, st ansi.Style) string {
	var b strings.Builder
	for k := 0; k < len(cs); {
		var t strings.Builder
		e := k
		for ; e < len(cs) && cs[e].ink == cs[k].ink; e++ {
			t.WriteRune(cs[e].r)
		}
		if s := cs[k].ink.on(st); len(s) == 0 {
			b.WriteString(t.String())
		} else {
			b.WriteString(s.Styled(t.String()))
		}
		k = e
	}
	return b.String()
}

// wrap lays out sp at most w columns wide, at spaces where it can, a word
// wider than a line cut where it must: the first line after first, the
// rest after rest (each prefix as wide as the other), in style st with
// each span's ink over it. It measures as cols does, so a line it fills
// never counts as cut (layout): one with text outside ASCII ends a little
// early; ASCII text fills the line.
func wrap(sp []span, w int, first, rest string, st ansi.Style) []string {
	var out []string
	for n, l := range breaks(cells(sp), max(w-cols(first), 4)) {
		out = append(out, map[bool]string{true: first, false: rest}[n == 0]+paint(l, st))
	}
	return out
}

// breaks is wrap's lines of cs, room columns wide.
func breaks(cs []cell, room int) (lines [][]cell) {
	var cur []cell
	used := 0
	for i := 0; i < len(cs); {
		j := i // a word, or a run of spaces
		for space := cs[i].r == ' '; j < len(cs) && (cs[j].r == ' ') == space; j++ {
		}
		word, ww := cs[i:j], width(cs[i:j])
		switch {
		case word[0].r == ' ' && used+ww > room: // spaces at a line's end go, and the line ends
			if used > 0 && j < len(cs) {
				lines, cur, used = append(lines, cur), nil, 0
			}
		case used+ww <= room:
			cur, used = append(cur, word...), used+ww
		case used > 0 && ww <= room:
			lines, cur, used = append(lines, cur), slices.Clone(word), ww
		default: // wider than a line: cut it
			for _, c := range word {
				if used+c.w > room && used > 0 {
					lines, cur, used = append(lines, cur), nil, 0
				}
				cur, used = append(cur, c), used+c.w
			}
		}
		i = j
	}
	return append(lines, cur)
}

// cut cuts cs, which keeps its spaces, into lines w columns wide: a code
// line, never reflowed.
func cut(cs []cell, w int) (out [][]cell) {
	w = max(w, 4)
	at, n := 0, 0
	for i, c := range cs {
		if n+c.w > w && n > 0 {
			out, at, n = append(out, cs[at:i]), i, 0
		}
		n += c.w
	}
	return append(out, cs[at:])
}

// hardwrap is cut's lines of l, w columns wide as cols counts them.
func hardwrap(l string, w int) (out []string) {
	for _, cs := range cut(cells([]span{{l, normal}}), w) {
		out = append(out, paint(cs, nil))
	}
	return out
}

// spare is how many columns of text a page's wrapped and stacked tables may
// take, all together: far more than a document a person reads, and a bound
// for one that repeats long names over many rows.
const spare = 1 << 20

// table lays out ls, the lines of a table from source line src on, with its
// columns aligned and its separator, its second line, as a rule. One too
// wide wraps its widest columns between words, with a rule between its
// rows; with no room for that either, each row is a list of its cells after
// their column's name (stack). Those two take a plain table alone, each line
// with as many cells as the first and a separator, within spare: any other
// too wide, and one whose separator has not as many, is wrapped as it is.
func (g *page) table(ls []string, src int) {
	w := g.w - g.in
	raw := func() {
		for i, l := range ls {
			g.put(src+i, g.in, hardwrap(l, w)...)
		}
	}
	rows := make([][][]cell, len(ls))
	var widths, least []int // by column, and its longest word
	var right []bool        // by column, aligned right
	sep, even := false, true
	for i, l := range ls {
		parts := split(l)
		if i == 1 && mdSep.MatchString(l) && strings.Contains(l, "-") {
			if len(parts) != len(widths) {
				raw()
				return
			}
			sep = true
			for _, c := range parts {
				right = append(right, strings.HasSuffix(c, ":") && !strings.HasPrefix(c, ":"))
			}
			continue
		}
		even = even && (i == 0 || len(parts) == len(widths))
		for k, c := range parts {
			sp, touch := spans(c)
			if touch { // what may be the text's own stays
				sp = []span{{c, normal}}
			}
			cs := cells(sp)
			if rows[i] = append(rows[i], cs); k >= len(widths) {
				widths, least = append(widths, 0), append(least, 0)
			}
			widths[k] = max(widths[k], width(cs))
			word := 0
			for _, c := range cs {
				if word += c.w; c.r == ' ' {
					word = 0
				}
				least[k] = max(least[k], word)
			}
		}
	}
	total, need := -1, -1
	for k, cw := range widths {
		total, need = total+cw+3, need+least[k]+3
	}
	wraps := total > w
	switch {
	case !wraps:
	case !sep || !even || len(ls) < 3:
		raw()
		return
	case need > w:
		if !g.stack(rows, src) {
			raw()
		}
		return
	}
	for ; total > w; total-- {
		k := -1
		for i, cw := range widths {
			if cw > least[i] && (k < 0 || cw > widths[k]) {
				k = i
			}
		}
		widths[k]--
	}
	if wraps {
		cost := 0
		for _, r := range rows {
			high := 1
			for k := range r { // two lines hold more than one's width
				high = max(high, 2*width(r[k])/max(widths[k], 1)+1)
			}
			cost += (high + 1) * w
		}
		if !g.afford(cost) {
			raw()
			return
		}
	}
	var dashes []string
	for _, cw := range widths {
		dashes = append(dashes, strings.Repeat("─", cw+2))
	}
	rule := faint.Styled(strings.Join(dashes, "┼"))
	for i, r := range rows {
		if sep && i == 1 || wraps && i > 2 {
			g.put(src+i, g.in, rule)
		}
		if sep && i == 1 {
			continue
		}
		var st ansi.Style
		if sep && i == 0 {
			st = bold
		}
		texts, high := make([][][]cell, len(widths)), 1
		for k := range r {
			texts[k] = breaks(r[k], widths[k])
			high = max(high, len(texts[k]))
		}
		for n := range high {
			var parts []string
			for k, cw := range widths {
				t := ""
				if n < len(texts[k]) {
					t = paint(texts[k][n], st)
				}
				fill := strings.Repeat(" ", max(cw-ansi.StringWidth(t), 0))
				if k < len(right) && right[k] {
					t, fill = fill+t, ""
				}
				parts = append(parts, " "+t+fill+" ")
			}
			g.put(src+i, g.in, strings.Join(parts, faint.Styled("│")))
		}
	}
}

// afford takes n columns of text from the page's spare, if it has them.
func (g *page) afford(n int) bool {
	if g.used+n > spare {
		return false
	}
	g.used += n
	return true
}

// stack lays out a plain table's rows, its names, its separator and at least
// one more, one cell under the other, "Event: failed", with a rule between
// two rows; ok false, and nothing laid out, past the page's spare.
func (g *page) stack(rows [][][]cell, src int) (ok bool) {
	w, names, cost := g.w-g.in, make([][]cell, len(rows[0])), 0
	for k, n := range rows[0] {
		if len(n) == 0 {
			continue
		}
		for _, c := range n {
			names[k] = append(names[k], cell{c.r, c.w, strong})
		}
		names[k] = append(names[k], cell{':', 1, strong}, cell{' ', 1, normal})
		cost += len(names[k])
	}
	if !g.afford((cost + len(names) + w) * (len(rows) - 2)) {
		return false
	}
	for i, r := range rows[2:] {
		if i > 0 {
			g.put(src+2+i, g.in, faint.Styled(strings.Repeat("─", w)))
		}
		for k, c := range r {
			for n, l := range breaks(slices.Concat(names[k], c), max(w-2, 4)) {
				g.put(src+2+i, g.in, strings.Repeat(" ", min(n, 1)*2)+paint(l, nil))
			}
		}
	}
	return true
}

// split is a table line's cells, trimmed, with its outer bars dropped; \|
// stays in its cell.
func split(l string) []string {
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
