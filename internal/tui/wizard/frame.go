package wizard

import (
	"bytes"
	"io"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
)

// The screens are frames with a title in their top edge: on a step, the
// step list on the left and the step on the right; below them a note, or
// what runs, and the keys.

var (
	edge   = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	dim    = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	accent = lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Bold(true)
	tick   = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	rb     = lipgloss.RoundedBorder()
)

const (
	railW = 18  // the step list's frame
	wideW = 70  // a screen narrower than this has no step list
	maxW  = 100 // a wider screen draws its frames this wide
	mark  = "\x01"
)

// stepList are the wizard's steps, as the step list names them.
var stepList = []struct{ key, label string }{
	{"connect", "Claude Code"}, {"identity", "You"}, {"hub", "Hub"}, {"project", "This repo"},
}

// stepOf is the step a screen belongs to, counted from 1 (0 if none), and
// its name.
func stepOf(key string) (int, string) {
	for i, s := range stepList {
		if s.key == key {
			return i + 1, s.label
		}
	}
	return 0, key
}

// focus marks l as the line with the focus: a screen cut to the
// terminal's height keeps it in view.
func focus(l string) string { return mark + l }

// box is a frame w columns wide with title in its top edge around body,
// each line wrapped inside it, at least h lines tall inside.
func box(title string, body []string, w, h int) []string {
	in := max(w-4, 1)
	var lines []string
	for _, l := range body {
		f := strings.HasPrefix(l, mark)
		for i, s := range wrapAt(strings.TrimPrefix(l, mark), in) {
			if f && i == 0 {
				s = mark + s
			}
			lines = append(lines, s)
		}
	}
	for len(lines) < h {
		lines = append(lines, "")
	}
	t := ansi.Truncate(" "+title+" ", max(w-4, 0), "…")
	out := []string{edge.Render(rb.TopLeft+rb.Top) + bold.Styled(t) + edge.Render(strings.Repeat(rb.Top, max(w-3-ansi.StringWidth(t), 0))+rb.TopRight)}
	side := edge.Render(rb.Left)
	for _, l := range lines {
		f := strings.HasPrefix(l, mark)
		l = strings.TrimPrefix(l, mark)
		row := side + " " + l + ansi.ResetStyle + strings.Repeat(" ", max(in-ansi.StringWidth(l), 0)) + " " + side
		if f {
			row = mark + row
		}
		out = append(out, row)
	}
	return append(out, edge.Render(rb.BottomLeft+strings.Repeat(rb.Bottom, max(w-2, 0))+rb.BottomRight))
}

// beside is the frames a and b side by side, as tall as each other.
func beside(a, b []string) []string {
	out := make([]string, max(len(a), len(b)))
	for i := range out {
		if i < len(a) {
			out[i] = a[i]
		}
		if i < len(b) {
			out[i] += b[i]
		}
	}
	return out
}

// wrapAt is l wrapped at w columns, at spaces, each line in the style it
// had; a line that starts with \x00 is cut at w only, no character lost,
// as a join line: a frame can't show a line wider than itself, c copies
// it whole, and Final prints it whole.
func wrapAt(l string, w int) []string {
	w = max(w, 1)
	s, hard := strings.CutPrefix(l, "\x00")
	if hard {
		s = ansi.Hardwrap(s, w, true)
	} else {
		s = ansi.Wrap(s, w, "")
	}
	var b bytes.Buffer
	ww := lipgloss.NewWrapWriter(&b)
	_, _ = io.WriteString(ww, s)
	_ = ww.Close()
	return strings.Split(b.String(), "\n")
}

// frameW is how wide the screen draws its frames.
func (m *Model) frameW() int { return min(m.width, maxW) }

// layout is a screen: rows (its frames), then a note or what runs, and
// the keys, cut to the terminal's height around the line with the focus.
func (m *Model) layout(rows []string, keys string) string {
	w := m.frameW()
	tail := []string{""}
	switch {
	case m.busy != "":
		tail = append(tail, m.indent(dim.Render(m.busy), w)...)
	case m.note != "" && m.good:
		tail = append(tail, m.indent(green.Styled(flow.Printable(m.note)), w)...)
	case m.note != "":
		tail = append(tail, m.indent(noteStyle(flow.Printable(m.note)), w)...)
	}
	if !strings.Contains(keys, "quit") {
		keys += " · ctrl+c quit"
	}
	tail = append(tail, m.indent(dim.Render(keys), w)...)
	if m.height > 0 { // 0: the terminal did not say its height yet
		rows = cut(rows, m.height-len(tail))
		if len(tail) > m.height {
			tail = tail[len(tail)-m.height:]
		}
	}
	for i, r := range rows {
		rows[i] = strings.ReplaceAll(r, mark, "")
	}
	// No line end after the keys: the view would count one more line.
	return strings.Join(append(rows, tail...), "\n")
}

// indent is s, each line wrapped at w and indented two columns, as the
// keys below the frames.
func (m *Model) indent(s string, w int) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		for _, p := range wrapAt(l, w-2) {
			out = append(out, "  "+p)
		}
	}
	return out
}

// cut is rows cut to h lines, the line with the focus in view, and where
// lines are left out, a line that says so.
func cut(rows []string, h int) []string {
	if len(rows) <= h {
		return rows
	}
	if h <= 0 {
		return nil
	}
	f := 0
	for i, r := range rows {
		if strings.Contains(r, mark) {
			f = i
			break
		}
	}
	start := 0
	if f >= h-1 {
		start = min(f-h+2, len(rows)-h)
	}
	out := append([]string(nil), rows[start:start+h]...)
	if h >= 3 {
		if start > 0 {
			out[0] = dim.Render("  ↑ more")
		}
		if start+h < len(rows) {
			out[h-1] = dim.Render("  ↓ more")
		}
	}
	return out
}
