package ccgate

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

var (
	needsLine = regexp.MustCompile(`(?m)^\*\*A([0-9]+)\.\*\* \[needs_human\][ \t]*$`)
	noteLine  = regexp.MustCompile(`(?m)^TODO\(rapt\) A([0-9]+): the agent's note: (.*)$`)
	qLine     = regexp.MustCompile(`(?m)^\*\*Q([0-9]+)\.\*\* (.*)$`)
)

// needed is the numbers of body's [needs_human] answers.
func needed(body string) (left []int) {
	for _, sm := range needsLine.FindAllStringSubmatch(body, -1) {
		n, _ := strconv.Atoi(sm[1])
		left = append(left, n)
	}
	return left
}

// questions returns one dialog for each of left, m's [needs_human]
// answers: the question, framed as the asker's words, the agent's note,
// framed as its own, and a field for the person's answer.
func (g *Gate) questions(f *flow.Flow, m message.Message, left []int, saved string) *sdk.CallToolResult {
	b, err := message.Render(m)
	if err != nil {
		return text(saved+waits, "rapt's dialog couldn't open here: "+err.Error(), box(m))
	}
	req, asked := f.About(m)
	qs, notes := map[string]string{}, map[string]string{}
	for _, sm := range qLine.FindAllStringSubmatch(asked.Body, -1) {
		qs[sm[1]] = flow.Printable(sm[2])
	}
	for _, sm := range noteLine.FindAllStringSubmatch(m.Body, -1) {
		notes[sm[1]] = flow.Printable(sm[2])
	}
	reqs := sdk.InputRequestMap{}
	for _, n := range left {
		a := strconv.Itoa(n)
		who := f.Name(req.From)
		msg := fmt.Sprintf("%s asks %s: Q%s is left to you.\nQ%s. %s\nrapt sends nothing before you confirm your answer in the next dialog.", who, req.To.Project, a, a, qs[a])
		desc := fmt.Sprintf("Q%s, in %s's words: %s\nThe agent's note to you, its words, never sent: %s\nLeave it empty if you don't know: Q%s goes as not found, still open.", a, who, cmp.Or(qs[a], "(not found)"), cmp.Or(notes[a], "none"), a)
		// One field and nothing else: Claude Code 2.1.332 showed an "I
		// don't know" checkbox left alone as checked, and returned it so.
		reqs["A"+a] = &sdk.ElicitParams{Mode: "form", Message: msg, RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{
			"answer": map[string]any{"type": "string", "title": "Your answer", "description": desc},
		}}}
	}
	return g.show(reqs, shown{thread: m.Thread, seq: m.Seq, version: m.Version, sum: hash(b), box: box(m), left: left})
}

// answered writes the person's answers into the draft s showed, as
// 'rapt approve --edit' would, then shows the send dialog for it, all
// under the thread's approve lock; unless why says why no dialog may stand
// for the approve screen now: then the answers wait in the draft, unsent,
// and the approve screen shows every line of them before anything goes.
// If the reason is a hook (hooked), the text may be the hook's, not the
// person's: none of it goes into the draft.
func (g *Gate) answered(ctx context.Context, s shown, got func(string) *sdk.ElicitResult, why string, hooked bool) *sdk.CallToolResult {
	if hooked {
		return text("rapt: "+s.thread+": "+dropped, why, s.box)
	}
	mine := map[int]human{}
	for _, n := range s.left {
		r := got(fmt.Sprint("A", n))
		if r == nil {
			return text(notNow, s.thread)
		}
		a, _ := r.Content["answer"].(string)
		h := human{text: lines(a)} // typed: [by_human]; left empty: not found, still open
		h.dontKnow = h.text == ""
		mine[n] = h
	}
	f, err := g.Open(ctx)
	unlock := func() {}
	if err == nil {
		unlock, err = f.Lock(s.thread)
	}
	if err != nil {
		return text("rapt: "+s.thread+": "+waits, err, s.box)
	}
	m, err := g.same(f, s)
	if err == nil {
		e := m
		e.Body = Fill(m.Body, mine)
		var b []byte
		if b, err = message.Render(e); err == nil {
			m, err = f.Edit(m, b)
		}
	}
	if err != nil {
		unlock()
		return text("rapt: "+s.thread+": "+waits, err, s.box)
	}
	if why != "" {
		unlock()
		return text("rapt: "+s.thread+": "+kept, why, s.box)
	}
	// Still under the lock: the bytes the send dialog shows are the
	// answers just written, with nothing between.
	r, why := g.sendLocked(f, m)
	unlock()
	if why != "" {
		return text("rapt: "+s.thread+": "+kept, why, s.box)
	}
	return r
}

// human is the person's answer to a [needs_human] question: text, or
// that they don't know, with text if they wrote any.
type human struct {
	text     string
	dontKnow bool
}

// lines is s, typed in a dialog, with its line ends LF, trailing blanks
// and blank lines at either end gone.
func lines(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
	var out []string
	for l := range strings.Lines(s) {
		out = append(out, strings.TrimRight(l, " \t\n"))
	}
	return strings.Trim(strings.Join(out, "\n"), "\n")
}

// Fill is body, a draft answer, with each of its [needs_human] answers in
// mine made [by_human] with the person's text, or [not_found] and added to
// Still open; every TODO(rapt) line goes. Every line of the text after
// its first is indented four spaces, so none starts a line rapt reads.
func Fill(body string, mine map[int]human) string {
	var out []string
	var open []int
	ls := strings.Split(body, "\n")
	for i := 0; i < len(ls); i++ {
		l := ls[i]
		if strings.HasPrefix(l, "TODO(rapt)") {
			if i+1 < len(ls) && ls[i+1] == "" && len(out) > 0 && out[len(out)-1] == "" {
				i++
			}
			continue
		}
		if sm := needsLine.FindStringSubmatch(l); sm != nil {
			n, _ := strconv.Atoi(sm[1])
			h, ok := mine[n]
			switch {
			case !ok:
			case h.dontKnow:
				l, open = fmt.Sprintf("**A%d.** [not_found]", n), append(open, n)
			default:
				l = fmt.Sprintf("**A%d.** [by_human]", n)
			}
			if ok && h.text != "" {
				tl := strings.Split(h.text, "\n")
				for j := 1; j < len(tl); j++ {
					if tl[j] != "" {
						tl[j] = "    " + tl[j]
					}
				}
				l += " " + strings.Join(tl, "\n")
			}
		}
		out = append(out, l)
	}
	body = strings.Join(out, "\n")
	const head = "\n## Still open\n\n"
	i := strings.LastIndex(body, head)
	if i < 0 || len(open) == 0 {
		return body
	}
	line, after, _ := strings.Cut(body[i+len(head):], "\n")
	var qs []int
	for _, q := range strings.Split(line, ", ") {
		if n, err := strconv.Atoi(strings.TrimPrefix(q, "Q")); err == nil {
			qs = append(qs, n)
		}
	}
	qs = append(qs, open...)
	slices.Sort(qs)
	var names []string
	for _, n := range slices.Compact(qs) {
		names = append(names, fmt.Sprint("Q", n))
	}
	return body[:i+len(head)] + strings.Join(names, ", ") + "\n" + after
}
