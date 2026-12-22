package mcp

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// knownPage is the most bytes of answers one rapt_known page holds, each
// answer's whole entry included, and knownItem the most of one answer's
// text it shows, each counted as the agent reads it, after Printable.
const knownPage, knownItem = 16 << 10, 2 << 10

// lastNote is the most bytes of the note that names the answers an entry
// leaves out, with the blank line after the notes.
const lastNote = 128

type knownArgs struct {
	Project string `json:"project" jsonschema:"the slug of the project, from rapt_directory"`
	Topic   string `json:"topic,omitempty" jsonschema:"one word, such as 'refund': only questions and answers that hold it, case aside, or whose thread's title does"`
	Page    int    `json:"page,omitempty" jsonschema:"the page, from 1; leave it out for the newest answers"`
}

// known lists what my side learned from a project: each answer delivered
// to me from my threads to it (delivery.Known), newest delivery first, its
// provenance, then its thread's title and each question with its answer,
// copied from the messages, as data between delimiters holding a nonce
// new to this call. Pages hold at most knownPage bytes of entries.
func (d Deps) known(ctx context.Context, _ *sdk.CallToolRequest, a knownArgs) (*sdk.CallToolResult, any, error) {
	if !message.ValidSlug(a.Project) {
		return nil, nil, fmt.Errorf("project %.50q is not a project slug: rapt_directory lists them", a.Project)
	}
	a.Topic = strings.TrimSpace(a.Topic)
	f, err := d.open(ctx)
	if err == nil {
		p, perr := f.Reg.Project(a.Project)
		if err = perr; err == nil && p.Current == nil {
			err = fmt.Errorf("there is no project %s on the hub: rapt_directory lists them", a.Project)
		}
	}
	var all []delivery.Learned
	var hidden int
	if err == nil {
		all, hidden, err = delivery.Known(f, d.Delivered, a.Project, a.Topic)
	}
	var n *flow.Numbers
	if err == nil {
		n, err = f.Numbers()
	}
	if err != nil {
		return nil, nil, err
	}
	about := ""
	if a.Topic != "" {
		about = fmt.Sprintf(" about %q", a.Topic)
	}
	var b strings.Builder
	if len(all) == 0 {
		fmt.Fprintf(&b, "Nothing from %s%s has been delivered to you yet: send it a document with rapt_draft_document.\n", a.Project, about)
	}
	nonce := rand.Text()
	var entries []string
	for _, l := range all {
		entries = append(entries, d.learned(n, l, nonce))
	}
	pages := paged(entries, knownPage)
	page := max(a.Page, 1)
	if len(all) > 0 && page > len(pages) {
		return nil, nil, fmt.Errorf("there is no page %d: what %s answered you fills %d", page, a.Project, len(pages))
	}
	if len(all) > 0 {
		fmt.Fprintf(&b, "What %s answered you%s: %d answer(s) delivered to you, newest first; page %d of %d.", a.Project, about, len(all), page, len(pages))
		if page < len(pages) {
			fmt.Fprintf(&b, " Older ones: rapt_known with page %d.", page+1)
		}
		b.WriteString("\n\n" + pages[page-1])
	}
	if hidden > 0 {
		fmt.Fprintf(&b, "%d delivered answer(s) are not shown: no longer a valid answer to your request on the hub, byte for byte as delivered, or with no answer line rapt reads.\n", hidden)
	}
	return text(b.String()), nil, nil
}

// paged puts entries on pages of at most limit bytes, each with at least
// one entry, in order.
func paged(entries []string, limit int) (pages []string) {
	for _, e := range entries {
		if n := len(pages); n == 0 || len(pages[n-1])+len(e) > limit {
			pages = append(pages, "")
		}
		pages[len(pages)-1] += e
	}
	return pages
}

// learned is one delivered answer as rapt_known shows it, at most
// knownPage bytes: the data is measured as the agent reads it, after
// Printable, each answer cut at knownItem, and the answers that don't fit
// left out, saying so.
func (d Deps) learned(n *flow.Numbers, l delivery.Learned, nonce string) string {
	by := "by your human"
	if l.Arrived {
		by = "by rapt as it arrived, not read by your human first"
	}
	ref := n.Ref(n.Of(l.Path))
	read := fmt.Sprintf("document %q", ref)
	if ref == "" {
		ref = fmt.Sprintf("seq %d of thread %s", l.Seq, l.Thread)
		read = fmt.Sprintf("thread %s and seq %d", l.Thread, l.Seq)
	}
	var b, data strings.Builder
	fmt.Fprintf(&b, "answer delivered to you %s\nnumber: %s\nfrom: %s\ncommit: %s\nsignature: signed by %s, verified with their current member key\ndelivered at: %s, %s\n",
		by, ref, l.From, l.Commit, l.From, l.Delivered.UTC().Format(time.RFC3339), l.Age(d.Now()))
	// What the entry may give its data and its notes: the page less the
	// header, the frame around the data and the last note.
	room := knownPage - b.Len() - (len(Preface) + 30 + 2*len(nonce)) - lastNote
	note := func(what string) string {
		return fmt.Sprintf("cut: %s; rapt_read with %s has all of it\n", what, read)
	}
	data.WriteString(line("title:", l.Title, 200) + "\n")
	var notes string
	for _, it := range l.Items {
		ans, n := flow.Printable(it.Answer), ""
		if c := cut(ans, knownItem); c != ans {
			ans, n = c+" …", note(fmt.Sprintf("A%d is cut here", it.Q))
		}
		if w := it.Word(l.From); w != "" {
			ans = join("("+w+")", ans)
		}
		e := "\n" + line(fmt.Sprintf("Q%d.", it.Q), it.Question, 500) + "\n" + line(fmt.Sprintf("A%d.", it.Q), ans, knownItem+100) + "\n"
		if data.Len()+len(notes)+len(e)+len(n) > room {
			notes += note(fmt.Sprintf("A%d to A%d are not shown here", it.Q, l.Items[len(l.Items)-1].Q))
			break
		}
		data.WriteString(e)
		notes += n
	}
	frame(&b, Preface, nonce, data.String())
	if notes != "" {
		b.WriteString(notes + "\n")
	}
	return b.String()
}

// join is head, then s after a blank unless s is empty or starts a new
// line, so no line ends in a blank.
func join(head, s string) string {
	if s == "" || s[0] == '\n' {
		return head + s
	}
	return head + " " + s
}

// line is head and s, through Printable, cut to n bytes, with no blank at
// its end.
func line(head, s string, n int) string {
	return strings.TrimRight(cut(join(head, strings.TrimRight(flow.Printable(s), " ")), n), " ")
}

// cut is s cut to at most n bytes, at a rune, and never inside a <U+XXXX>
// mark of Printable's.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	if i := strings.LastIndex(s, "<U+"); i >= 0 && !strings.Contains(s[i:], ">") {
		s = s[:i]
	}
	return s
}
