package flow

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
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
	// Own says Text is the message's own text, not rapt's words; Hidden is
	// how many lines of the message's text the line stands for and does not
	// show whole: counted, cut short, or followed by " …" (Unshown).
	Own    bool
	Hidden int
}

var (
	qText   = regexp.MustCompile(`^\*\*Q([0-9]+)\.\*\* ?(.*)$`)
	aText   = regexp.MustCompile(`^\*\*A([0-9]+)\.\*\* \[(answered|not_found|by_human|needs_human)\] ?(.*)$`)
	srcText = regexp.MustCompile(`^  Sources: (.+)$`)
	// sentenceEnd ends a sentence: a '.', '?' or '!' before a blank.
	sentenceEnd = regexp.MustCompile(`[.?!][ \t]`)
)

// status says an answer status in plain words; answered says nothing.
var status = map[string]string{"not_found": "not found", "needs_human": "needs a person", "by_human": "answered by "}

// rulesHead is the heading of a request's rules for the answering agent,
// and noRules what rapt writes under it when its sender adds none.
const rulesHead, noRules = "Rules for the answering agent", "None beyond rapt's mandatory rules."

// shortQ, shortA and shortT are, in columns, the most a summary shows of
// a question before its answer and of an answer's first sentence, and a
// gate's question of a thread's title.
const shortQ, shortA, shortT = 40, 160, 50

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

// title is the "# " line m's body starts with, if it does, without "# ".
func title(m message.Message) string {
	if first := sections(m.Body)[0].lines; len(first) > 0 {
		t, _ := strings.CutPrefix(first[0], "# ")
		return map[bool]string{true: t}[t != first[0]]
	}
	return ""
}

// clean is s, a line of a message, as a person's view shows it.
func clean(s string) string { return Tabs(Printable(s)) }

// short is s cleaned and cut to n columns, at a space if one is past the
// middle, "…" marking the cut.
func short(s string, n int) string {
	if s = clean(s); ansi.StringWidth(s) <= n {
		return s
	}
	cut := ansi.Truncate(s, n-1, "")
	if i := strings.LastIndex(cut, " "); i > len(cut)/2 {
		cut = strings.TrimRight(cut[:i], " ")
	}
	return cut + "…"
}

// sentence is s's first sentence, and whether more follows it.
func sentence(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if at := sentenceEnd.FindStringIndex(s); at != nil {
		return s[:at[0]+1], true
	}
	return s, false
}

// count is n of a thing, its plural after any n but 1.
func count(n int, thing string) string {
	return fmt.Sprintf("%d %s%s", n, thing, map[bool]string{true: "s"}[n != 1])
}

// Brief is a person's short view of m, a valid message, in the thread
// view and 'rapt show': who did what, a request's or a follow-up's title,
// then its Summary. The exact text stays one key away. asked is the message
// m replies to, if known; name gives a handle's display name, printable.
func Brief(m, asked message.Message, name func(string) string) []Line {
	out := []Line{{Head: true, Text: name(m.From) + map[message.Kind]string{
		message.KindRequest: " asks about " + m.To.Project, message.KindFollowup: " follows up",
		message.KindAnswer: " answered", message.KindNote: " wrote", message.KindClose: " closed the thread",
		message.KindDocument: map[bool]string{true: " sent a document to " + m.To.Project, false: " replied with a document"}[m.Opens()]}[m.Kind]}}
	if m.Opens() && m.Ref.Project != "" {
		out[0].Text += ", for " + m.Ref.Project
	}
	if t := title(m); t != "" && (m.Kind == message.KindRequest || m.Kind == message.KindFollowup) {
		out = append(out, Line{Lead: "  ", Text: clean(t), Cut: true})
	}
	return append(out, Summary(m, asked, name)...)
}

// BriefIn is Brief of m among msgs, its thread's messages as Thread
// checked them: a corrected answer (CorrectsIn) says so; its
// "## Correction" section, which Summary shows, says which it corrects.
func BriefIn(m message.Message, msgs []Msg, name func(string) string) []Line {
	_, asked := About(m, msgs)
	out := Brief(m, asked, name)
	if _, ok := CorrectsIn(m, msgs); ok {
		out[0].Text = name(m.From) + " corrected an earlier answer"
	}
	return out
}

// unsaid is text without a lead that says w, a status, again: "(not
// found)", "Not found:", "not found -", "Not found."
func unsaid(text, w string) string {
	t := strings.TrimSpace(text)
	for _, p := range []string{"(" + w + ")", w + ":", w + " -", w + "."} {
		if len(t) >= len(p) && strings.EqualFold(t[:len(p)], p) {
			return strings.TrimSpace(t[len(p):])
		}
	}
	return text
}

// Summary is what m, a valid message, says, short, as a gate's short view
// and the thread view show it (docs/design.md §2.4). A request or a
// follow-up: each question on one line, how many other lines of text it
// has (a heading rapt does not write counted too), and how many rules for
// the answering agent its sender added. An answer: the first two lines of
// a corrected answer's "## Correction" section, each on its own (what it
// corrects, and why); each answer as its question in short, its status
// unless answered, and its first sentence, how many lines of it are not
// shown, and the lines and size of its detail for the asking agent, if it
// has one; then how many lines that rapt does not write are in no answer,
// in any section, the rest of that section too, and the files its
// sources cite, each named whole, wrapped, never cut, and marked
// message.Uncommitted where a source on it is. A note or a close: its
// first line, " …" if any other line, a heading too, follows. " …" ends
// what has more. asked is the message m answers, for its questions; name
// gives a handle's display name, printable. A document: its title, " …"
// if any other line follows, and those lines counted as not shown.
func Summary(m, asked message.Message, name func(string) string) (out []Line) {
	add := func(lead, text string, cut bool) { out = append(out, Line{Lead: lead, Text: text, Cut: cut}) }
	// own adds text of the message's own, hidden lines of it not shown
	// whole; hide counts n lines of it on the last line added.
	own := func(lead, text string, cut bool, hidden int) {
		out = append(out, Line{Lead: lead, Text: text, Cut: cut, Own: true, Hidden: hidden})
	}
	hide := func(n int) { out[len(out)-1].Hidden = n }
	more := map[bool]string{true: " …"}
	switch m.Kind {
	case message.KindDocument:
		n := -1 // its lines that are not empty, the title aside
		for l := range strings.Lines(m.Body) {
			if strings.TrimSpace(l) != "" {
				n++
			}
		}
		t, _ := message.Title(m.Body)
		own("  ", clean(t)+more[n > 0], true, n)
	case message.KindRequest, message.KindFollowup:
		other, rules, titled := 0, 0, title(m) != ""
		for i, s := range sections(m.Body) {
			if i > 0 && !slices.Contains(requestHeads, s.head) && s.head != "What we need from "+m.To.Project {
				other++ // a heading rapt does not write is text too
			}
			for j, l := range s.lines {
				switch q := qText.FindStringSubmatch(l); {
				case q != nil:
					own("  "+q[1]+". ", clean(q[2]), true, 0)
				case s.head == rulesHead:
					if len(s.lines) > 1 || l != noRules {
						rules++
					}
				case i > 0 || j > 0 || !titled:
					other++
				}
			}
		}
		if other > 0 {
			add("  ", "context: "+count(other, "line"), true)
			hide(other)
		}
		if rules > 0 {
			add("  ", "+ "+count(rules, "extra rule")+" from "+name(m.From), true)
			hide(rules)
		}
	case message.KindAnswer:
		qs := map[string]string{}
		for l := range strings.Lines(asked.Body) {
			if q := qText.FindStringSubmatch(strings.TrimSuffix(l, "\n")); q != nil {
				qs[q[1]] = q[2]
			}
		}
		var files []string
		cited := map[string]bool{}  // files, as a set: an answer may cite tens of thousands
		marked := map[string]bool{} // the files a source marked uncommitted cites
		var loose [][2]string       // the lines in no answer, not empty, with their section
		lines, head, shown := strings.Split(m.Body, "\n"), "", 0
		for i := 0; i < len(lines); i++ {
			l := lines[i]
			a := aText.FindStringSubmatch(l)
			if a == nil {
				h, isHead := strings.CutPrefix(l, "## ")
				if isHead {
					head = h
				}
				if !isHead && head == CorrectionHead && strings.TrimSpace(l) != "" && shown < 2 {
					own("  ", clean(l), true, 0) // what it corrects, and why; more is other text
					shown++
					continue
				}
				if strings.TrimSpace(l) != "" {
					loose = append(loose, [2]string{head, l})
				}
				continue
			}
			b := block(lines[i+1:])
			i += b.n
			for _, f := range b.files {
				if !cited[f] {
					files, cited[f] = append(files, f), true
				}
			}
			for _, f := range b.uncommitted {
				marked[f] = true
			}
			said := a[3]
			if w, ok := status[a[2]]; ok && a[2] != "by_human" {
				said = unsaid(said, w) // "not found: (not found) …" says it once
			}
			first, after := sentence(said)
			text := short(first, shortA)
			cut := text != clean(first)
			rest := (after || b.more > 0) && !cut
			if w, ok := status[a[2]]; ok {
				if a[2] == "by_human" {
					w += name(m.From)
				}
				text = strings.TrimSuffix(w+": "+text, ": ")
			}
			if q, ok := qs[a[1]]; ok {
				q, _ = sentence(q)
				text = short(q, shortQ) + " — " + text
			}
			own("  "+a[1]+". ", text+more[rest], false, map[bool]int{true: 1}[cut || after])
			pad := strings.Repeat(" ", len(a[1])+4)
			if b.more > 0 {
				add(pad, "more: "+count(b.more, "line"), true)
				hide(b.more)
			}
			if b.detail {
				add(pad, "detail: "+count(b.lines, "line")+", "+size(b.size), true)
				hide(b.lines)
			}
		}
		other := 0
		for _, x := range loose {
			if !generated(x[0], x[1], cited) {
				other++
			}
		}
		if other > 0 {
			add("  ", "other text: "+count(other, "line"), true)
			hide(other)
		}
		if len(files) > 0 { // each name whole: a path is text its author chose
			named := slices.Clone(files)
			for i, f := range named {
				if marked[f] {
					named[i] += message.Uncommitted
				}
			}
			add("  ", "sources: "+clean(strings.Join(named, ", ")), false)
		}
	default:
		var lines []string
		for l := range strings.Lines(m.Body) {
			if l = strings.TrimSuffix(l, "\n"); l != "" {
				lines = append(lines, l)
			}
		}
		if len(lines) > 0 {
			own("  ", clean(lines[0])+more[len(lines) > 1], false, len(lines)-1)
		}
	}
	return out
}

// Unshown is how many lines of m's text, a valid message, a short view of
// it does not show whole: sum, m's Summary, laid out w columns wide by Lay,
// after ask, rapt's question (Ask), on one line w columns wide. Each line
// sum counts (context, extra rules, more, detail, other text), cuts short
// or follows with " …" counts, and so does a question of m's cut at the
// width, and a request's or a follow-up's title unless ask ends with it
// whole. None: the short view shows every line of m's text, the exact
// bytes' front matter aside, rapt's own; else the person sees the exact
// bytes before they approve or deliver them (docs/design.md §5).
func Unshown(m message.Message, sum []Line, ask string, w int) (n int) {
	for _, l := range sum {
		n += l.Hidden
		if l.Own && l.Cut && ansi.StringWidth(l.Lead+l.Text) > w {
			n++
		}
	}
	t := title(m)
	if t != "" && (m.Kind == message.KindRequest || m.Kind == message.KindFollowup) &&
		(!strings.HasSuffix(ask, " — "+clean(t)+"?") || ansi.StringWidth(ask) > w) {
		n++
	}
	return n
}

var (
	// requestHeads are the sections rapt writes in a request or a
	// follow-up, with "What we need from <the project asked>".
	requestHeads = []string{"Context", "What we plan", "What we need", "Questions", rulesHead, "Answer format", "Why"}
	// answerHeads are the sections rapt writes in an answer (AnswerBody),
	// and a corrected answer's (CorrectionBody).
	answerHeads = []string{"Sources used", "Read first", "Answers", "Still open", CorrectionHead}
	// The other lines rapt writes in an answer, outside its answers: its
	// title, and each section's lines. A file on a list must be one the
	// answers' sources cite.
	answerTitle = regexp.MustCompile(`^# Answers to Q[0-9]+(?:-Q[0-9]+)? of T-[0-9a-z]+$`)
	commitLine  = regexp.MustCompile(`^Each at commit [0-9a-f]{4,64}(?:, plus uncommitted changes in [0-9]+ files?)?\.$`)
	usedLine    = regexp.MustCompile(`^- (\S+) \(A[0-9]+(?:, A[0-9]+)*\)$`)
	firstLine   = regexp.MustCompile(`^- (\S+), cited by [0-9]+ of the answers$`)
	openLine    = regexp.MustCompile(`^Q[0-9]+(?:, Q[0-9]+)*\.?$`)
	// srcItem is one source on a "  Sources:" line: path:line or
	// path:start-end, at a commit, uncommitted (message.Uncommitted) or
	// neither, the path with no blank.
	srcItem = regexp.MustCompile(`^(\S+):[0-9]+(?:-[0-9]+)?(?:@[0-9a-f]{4,64}| \(uncommitted\))?$`)
)

// generated reports whether l, a line of an answer in no answer's block,
// in the section head, is one rapt writes there (AnswerBody), so the short
// view need not count it as other text: files are those the answers'
// sources cite.
func generated(head, l string, files map[string]bool) bool {
	listed := func(re *regexp.Regexp) bool {
		m := re.FindStringSubmatch(l)
		return m != nil && files[m[1]]
	}
	if h, ok := strings.CutPrefix(l, "## "); ok {
		return slices.Contains(answerHeads, h)
	}
	switch head {
	case "":
		return answerTitle.MatchString(l)
	case "Sources used":
		return l == "None." || commitLine.MatchString(l) || listed(usedLine)
	case "Read first":
		return l == "None." || listed(firstLine)
	case "Still open":
		return l == "None." || openLine.MatchString(l)
	}
	return false
}

// sources is the files a "  Sources:" line's list s cites, those of them
// a source marked uncommitted cites, and whether each of its items is a
// source, path:line or path:start-end.
func sources(s string) (files, uncommitted []string, ok bool) {
	for _, it := range strings.Split(s, ", ") {
		m := srcItem.FindStringSubmatch(it)
		if m == nil {
			return nil, nil, false
		}
		files = append(files, m[1])
		if strings.HasSuffix(it, message.Uncommitted) {
			uncommitted = append(uncommitted, m[1])
		}
	}
	return files, uncommitted, true
}

// answerBlock is what an answer's lines after its **A<n>.** line hold,
// up to the next answer or "## " heading: how many lines it has (n), how
// many lines that are not empty a person's view does not show (more), the
// files its "  Sources:" line cites (uncommitted: those its sources marked
// message.Uncommitted cite), and whether it has a detail block,
// from its "  Detail:" line on, with how many lines that are not empty and
// how many bytes. A "  Sources:" line with an item that is not a source,
// or a second one, is one more line not shown.
type answerBlock struct {
	n, more, lines, size int
	files, uncommitted   []string
	detail               bool
}

func block(lines []string) (b answerBlock) {
	cited := false
	for _, l := range lines {
		switch src := srcText.FindStringSubmatch(l); {
		case aText.MatchString(l) || strings.HasPrefix(l, "## "):
			return b
		case l == detailHead && !b.detail:
			b.detail = true
		case strings.TrimSpace(l) == "":
		case b.detail:
			b.lines, b.size = b.lines+1, b.size+len(l)+1
		case src != nil && !cited:
			files, uncommitted, ok := sources(src[1])
			if cited, b.files, b.uncommitted = ok, files, uncommitted; !ok {
				b.more++
			}
		default:
			b.more++
		}
		b.n++
	}
	return b
}

// size is n bytes in words: bytes up to 1 KiB, else KiB rounded up.
func size(n int) string {
	if n < 1<<10 {
		return count(n, "byte")
	}
	return fmt.Sprintf("%d KiB", (n+1<<10-1)>>10)
}

// Ask is what a gate asks a person to confirm about m, in plain words:
// what confirming does, with whom, and the thread's title, from req, its
// request (m itself for a request). With deliver it delivers m, an answer,
// to the person's agent. name gives a handle's display name, printable.
// AskIn names a corrected answer as one.
func Ask(m, req message.Message, deliver bool, name func(string) string) string {
	return ask(m, req, false, deliver, name)
}

// AskIn is Ask of m among msgs, its thread's messages as Thread checked
// them (m, a draft, need not be one of them): req is their request, and an
// answer that corrects one of them (Corrects) is a corrected answer, as
// BriefIn, the deliver header, rapt_status and rapt_read say.
func AskIn(m message.Message, msgs []Msg, deliver bool, name func(string) string) string {
	req, _ := About(m, msgs)
	_, corrected := CorrectsIn(m, msgs)
	return ask(m, req, corrected, deliver, name)
}

func ask(m, req message.Message, corrected, deliver bool, name func(string) string) string {
	if req.From == "" {
		req = m
	}
	t, who := title(req), name(req.From)
	if t != "" {
		t = " — " + short(t, shortT)
	}
	if m.From == req.From {
		var owners []string
		for _, o := range m.To.Owners {
			owners = append(owners, name(o))
		}
		who = strings.Join(owners, ", ")
		if n := len(owners); n > 1 {
			who = strings.Join(owners[:n-1], ", ") + " and " + owners[n-1]
		}
	}
	p, answer := " ("+m.To.Project+")", "answer"
	if corrected {
		answer = "corrected answer"
	}
	switch {
	case deliver && t != "":
		return "Deliver " + name(m.From) + "'s " + answer + t + " — to your agent?"
	case deliver:
		return "Deliver " + name(m.From) + "'s " + answer + " to your agent?"
	case m.Kind == message.KindRequest:
		return "Ask " + who + " about " + m.To.Project + t + "?"
	case m.Kind == message.KindFollowup:
		return "Follow up with " + who + " on " + m.To.Project + t + "?"
	case m.Kind == message.KindAnswer:
		return "Send your " + answer + " to " + who + t + p + "?"
	case m.Kind == message.KindDocument:
		return "Send your document to " + who + " — " + short(title(m), shortT) + p + "?"
	case m.Kind == message.KindNote:
		return "Send a note to " + who + t + p + "?"
	}
	return "Close the thread with " + who + t + p + "?"
}

// About is, of msgs, a thread's messages, its valid request or document
// that opens it (m itself if m opens it) and the valid message m replies
// to: what a person's view of m names.
func About(m message.Message, msgs []Msg) (req, asked message.Message) {
	if m.Opens() {
		req = m
	}
	for _, x := range msgs {
		if x.Err == nil && x.Msg.Opens() && req.ID == "" {
			req = x.Msg
		}
		if x.Err == nil && m.InReplyTo != "" && x.Msg.ID == m.InReplyTo {
			asked = x.Msg
		}
	}
	return req, asked
}

// About is About of m in its thread on the hub, as far as it reads.
func (f *Flow) About(m message.Message) (req, asked message.Message) {
	_, msgs, _ := f.Thread(m.Thread)
	return About(m, msgs)
}

// Name is handle's display name, from its people card on the hub, else
// the handle: printable, one line.
func (f *Flow) Name(handle string) string {
	if p, err := f.Reg.Person(handle); err == nil && p.Current != nil && p.Current.Card.Name != "" {
		return strings.ReplaceAll(Printable(p.Current.Card.Name), "\n", " ")
	}
	return handle
}

// Lay lays lines out width columns wide: a head or a cut line on one
// screen line, any other wrapped under its text.
func Lay(lines []Line, width int) []string {
	var out []string
	for _, l := range lines {
		switch {
		case l.Head || l.Cut:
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

// Shown is line N of a message file, through Printable, as a gate shows
// it.
type Shown struct {
	N    int
	Text string
}

// Matches reports whether data is m's file, byte for byte: only then does
// a short view of m stand for data.
func Matches(m message.Message, data []byte) bool {
	b, err := message.Render(m)
	return err == nil && bytes.Equal(b, data)
}

// Flagged is the lines of data numbered in ns, through Printable, each
// once, in the order of ns: on a gate's short view, the lines with a
// scanner flag, shown in full.
func Flagged(data []byte, ns []int) (lines []Shown) {
	all := Exact(data)
	for _, n := range ns {
		if n >= 1 && n <= len(all) && !slices.Contains(lines, all[n-1]) {
			lines = append(lines, all[n-1])
		}
	}
	return lines
}

// lead is the indent, and the number, a line starts with.
var lead = regexp.MustCompile(`^ *(?:[0-9]+\. )?`)

// Wrap lays l out w columns wide as Screen lays out a line, after the
// gutter, but wrapped at spaces where it can, each wrapped line after the
// continuation gutter and under the text. A line with a tab is Screen's.
func (l Shown) Wrap(w int) []string {
	screen := func(s string) []string { return strings.Split(strings.TrimSuffix(Screen(s+"\n", w), "\n"), "\n") }
	lead := lead.FindString(l.Text)
	if strings.Contains(l.Text, "\t") {
		return screen(l.Text)
	}
	var out []string
	for i, s := range strings.Split(ansi.Wrap(l.Text[len(lead):], max(w-5-len(lead), 10), ""), "\n") {
		if i == 0 {
			out = append(out, screen(lead+s)...)
			continue
		}
		next := screen(strings.Repeat(" ", len(lead)) + s)
		next[0] = More + strings.TrimPrefix(next[0], Gutter)
		out = append(out, next...)
	}
	return out
}

// Exact is each line of data, through Printable, as a gate shows the exact
// bytes.
func Exact(data []byte) (lines []Shown) {
	for n, l := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		lines = append(lines, Shown{N: n + 1, Text: Printable(l)})
	}
	return lines
}
