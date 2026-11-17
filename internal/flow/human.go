package flow

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// Line is one line of a person's view of a message (docs/design.md §2.4).
// A head is rapt's own words, at column 0; every line of the message's
// text has a lead of at least two spaces, so none can pass for a head.
// Text is printable, one line with no tab.
type Line struct {
	Head bool
	Lead string // before the text; a wrapped line goes on under the text
	Text string
	Cut  bool // a summary: cut to one screen line, never wrapped
}

var (
	qText   = regexp.MustCompile(`^\*\*Q([0-9]+)\.\*\* ?(.*)$`)
	aText   = regexp.MustCompile(`^\*\*A([0-9]+)\.\*\* \[(answered|not_found|by_human|needs_human)\] ?(.*)$`)
	srcText = regexp.MustCompile(`^  Sources: (.+)$`)
)

// status says an answer status in plain words; answered says nothing.
var status = map[string]string{"not_found": "not found", "needs_human": "needs a person", "by_human": "answered by "}

// fixed is the text rapt writes for a section every time, by its heading:
// the requester added no rules, nothing is still open.
var fixed = map[string]string{"Rules for the answering agent": "None beyond rapt's mandatory rules.", "Still open": "None."}

// section is a "## " section of a body, its heading without "## " ("" for
// the lines before the first), and its lines that are not empty.
type section struct {
	head  string
	lines []string
}

func sections(body string) []section {
	secs := []section{{}}
	for l := range strings.Lines(body) {
		l = strings.TrimSuffix(l, "\n")
		if h, ok := strings.CutPrefix(l, "## "); ok {
			secs = append(secs, section{head: h})
		} else if l != "" {
			secs[len(secs)-1].lines = append(secs[len(secs)-1].lines, l)
		}
	}
	return secs
}

// isFixed reports whether s is all rapt's fixed text.
func (s section) isFixed() bool {
	t, ok := fixed[s.head]
	return ok && len(s.lines) == 1 && s.lines[0] == t
}

// clean is s, a line of a message, as a person's view shows it.
func clean(s string) string { return Tabs(Printable(s)) }

// Brief is a person's short view of m, a valid message: who did what, then
// its questions or answers in plain words, each section otherwise cut to
// its first line, and none of the text rapt writes every time. The exact
// text stays one key away. name gives a handle's display name, printable.
func Brief(m message.Message, name func(string) string) []Line {
	who, secs := name(m.From), sections(m.Body)
	out := []Line{{Head: true, Text: who + map[message.Kind]string{
		message.KindRequest: " asks about " + m.To.Project, message.KindFollowup: " follows up",
		message.KindAnswer: " answered", message.KindNote: " wrote", message.KindClose: " closed the thread"}[m.Kind]}}
	if m.Kind == message.KindRequest && m.Ref.Project != "" {
		out[0].Text += ", for " + m.Ref.Project
	}
	add := func(lead, text string, cut bool) { out = append(out, Line{Lead: lead, Text: clean(text), Cut: cut}) }
	more := func(lines []string) string { return map[bool]string{true: " …"}[len(lines) > 1] }
	switch m.Kind {
	case message.KindRequest, message.KindFollowup:
		for _, l := range secs[0].lines {
			if t, ok := strings.CutPrefix(l, "# "); ok {
				add("  ", t, true)
				break
			}
		}
		for l := range strings.Lines(m.Body) {
			if sm := qText.FindStringSubmatch(strings.TrimSuffix(l, "\n")); sm != nil {
				add(fmt.Sprintf("  %s. ", sm[1]), sm[2], false)
			}
		}
		for _, s := range secs[1:] {
			if !s.isFixed() && !strings.EqualFold(s.head, "Questions") && len(s.lines) > 0 {
				add("  ", s.head+": "+s.lines[0]+more(s.lines), true)
			}
		}
	case message.KindAnswer:
		lines := strings.Split(m.Body, "\n")
		for i, l := range lines {
			sm := aText.FindStringSubmatch(l)
			if sm == nil {
				continue
			}
			text, rest := sm[3], lines[i+1:]
			if w, ok := status[sm[2]]; ok {
				if sm[2] == "by_human" {
					w += who
				}
				text = strings.TrimSuffix(w+": "+text, ": ")
			}
			if len(rest) > 0 && strings.HasPrefix(rest[0], "    ") {
				text += " …"
			}
			lead := fmt.Sprintf("  %s. ", sm[1])
			add(lead, text, false)
			for _, r := range rest { // its text goes on indented, blank lines and all
				if src := srcText.FindStringSubmatch(r); src != nil {
					add(strings.Repeat(" ", len(lead)), sources(src[1]), true)
				}
				if r != "" && !strings.HasPrefix(r, "    ") {
					break
				}
			}
		}
	}
	if len(out) == 1 { // a note, a close, or a message with nothing above: its first line
		for _, s := range secs {
			if len(s.lines) > 0 {
				add("  ", s.lines[0]+more(s.lines), false)
				break
			}
		}
	}
	return out
}

// sources is a Sources line's list kept short: each file's name and lines
// without its commit, the first three, then how many more.
func sources(list string) string {
	var short []string
	all := strings.Split(list, ", ")
	for _, s := range all[:min(3, len(all))] {
		s, _, _ = strings.Cut(s, "@")
		short = append(short, path.Base(s))
	}
	if n := len(all) - len(short); n > 0 {
		short = append(short, fmt.Sprintf("and %d more", n))
	}
	return "sources: " + strings.Join(short, ", ")
}

// Lay lays lines out width columns wide: a head in bold, a cut line on one
// screen line, any other wrapped under its text.
func Lay(lines []Line, width int) []string {
	var out []string
	for _, l := range lines {
		switch {
		case l.Head:
			out = append(out, ansi.Style{}.Bold().Styled(ansi.Truncate(l.Text, width, "…")))
		case l.Cut:
			out = append(out, ansi.Truncate(l.Lead+l.Text, width, "…"))
		default:
			pad := strings.Repeat(" ", ansi.StringWidth(l.Lead))
			for i, s := range strings.Split(ansi.Wrap(l.Text, max(width-len(pad), 10), ""), "\n") {
				out = append(out, map[bool]string{true: l.Lead, false: pad}[i == 0]+s)
			}
		}
	}
	return out
}
