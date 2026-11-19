package mcp

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// knownPage is the most bytes of answers one rapt_known page holds, past
// its first answer, and knownItem the most of one answer's text it shows.
const knownPage, knownItem = 16 << 10, 2 << 10

type knownArgs struct {
	Project string `json:"project" jsonschema:"the slug of the project, from rapt_directory"`
	Topic   string `json:"topic,omitempty" jsonschema:"one word, such as 'refund': only questions and answers that hold it, case aside, or whose thread's title does"`
	Page    int    `json:"page,omitempty" jsonschema:"the page, from 1; leave it out for the newest answers"`
}

// known lists what my side learned from a project: each answer delivered
// to me from my threads to it (delivery.Known), newest first, its
// provenance, then its thread's title and each question with its answer,
// copied from the messages, as data between delimiters holding a nonce
// new to this call. It pages at knownPage and cuts an answer at knownItem.
func (d Deps) known(ctx context.Context, _ *sdk.CallToolRequest, a knownArgs) (*sdk.CallToolResult, any, error) {
	if !message.ValidSlug(a.Project) {
		return nil, nil, fmt.Errorf("project %.50q is not a project slug: rapt_directory lists them", a.Project)
	}
	if a.Topic = strings.TrimSpace(a.Topic); strings.ContainsAny(a.Topic, " \t\n") || flow.Printable(a.Topic) != a.Topic {
		return nil, nil, fmt.Errorf("topic %.50q is not one plain word", a.Topic)
	}
	f, err := d.Open(ctx)
	if err == nil {
		p, perr := f.Reg.Project(a.Project)
		if err = perr; err == nil && p.Current == nil {
			err = fmt.Errorf("there is no project %s on the hub: rapt_directory lists them", a.Project)
		}
	}
	var all []delivery.Learned
	var stale int
	if err == nil {
		all, stale, err = delivery.Known(f, d.Delivered, a.Project, a.Topic)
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
		fmt.Fprintf(&b, "Nothing from %s%s has been delivered to you yet: ask it with rapt_draft_request.\n", a.Project, about)
	}
	nonce := rand.Text()
	var entries []string
	for _, l := range all {
		entries = append(entries, d.learned(l, nonce))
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
	if stale > 0 {
		fmt.Fprintf(&b, "%d delivered answer(s) are not shown: no longer a valid answer to your request on the hub, byte for byte as delivered.\n", stale)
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

// learned is one delivered answer as rapt_known shows it.
func (d Deps) learned(l delivery.Learned, nonce string) string {
	by := "by your human"
	if l.Arrived {
		by = "by rapt as it arrived, not read by your human first"
	}
	var b, data strings.Builder
	fmt.Fprintf(&b, "answer delivered to you %s\nfrom: %s\ncommit: %s\nsignature: signed by %s, verified with their current member key\nthread: %s\nseq: %d\nanswered at: %s, %s\n",
		by, l.From, l.Commit, l.From, l.Thread, l.Seq, l.Answered.UTC().Format(time.RFC3339), flow.Age(d.Now().Sub(l.Answered)))
	fmt.Fprintf(&data, "title: %s\n", l.Title)
	for _, it := range l.Items {
		ans := it.Answer
		if len(ans) > knownItem {
			ans = strings.ToValidUTF8(ans[:knownItem], "") + " …"
			fmt.Fprintf(&b, "cut: A%d is cut here; rapt_read with thread %s and seq %d has all of it\n", it.Q, l.Thread, l.Seq)
		}
		if w := it.Word(l.From); w != "" {
			ans = "(" + w + ") " + ans
		}
		fmt.Fprintf(&data, "\nQ%d. %s\nA%d. %s\n", it.Q, it.Question, it.Q, ans)
	}
	frame(&b, Preface, nonce, data.String())
	return b.String()
}
