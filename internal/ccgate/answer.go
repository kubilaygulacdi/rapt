package ccgate

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

// questions returns the one dialog for m, my draft answer with left, its
// answers a person could still write (flow.Unanswered): a field for each,
// the question framed as the asker's words and, for one the person must
// write, the agent's note as its own; and the send choice. Every answer
// the agent found nothing for gets a field too: whether the person knows
// is not the agent's call. It moves m to its thread's next seq first if need be, under the
// thread's approve lock.
func (g *Gate) questions(f *flow.Flow, m message.Message, left []int) (*sdk.CallToolResult, string) {
	unlock, err := f.Lock(m.Thread)
	if err != nil {
		return nil, err.Error()
	}
	defer unlock()
	m, err = f.Renumber(m)
	var b []byte
	if err == nil {
		b, err = message.Render(m)
	}
	if err != nil {
		return nil, err.Error()
	}
	if len(scan.Scan(string(b))) > 0 {
		return nil, "the scanner flags it"
	}
	req, asked := f.About(m)
	qs, notes := flow.Asks(asked, m)
	who, must := f.Name(req.From), flow.Needs(m)
	props := map[string]any{}
	var names []string
	for _, n := range left {
		names = append(names, fmt.Sprint("Q", n))
		desc := fmt.Sprintf("Q%d, in %s's words: %s\nThe agent's note to you, its words, never sent: %s\nLeave it empty if you don't know: on Send, Q%d goes as not found, still open.",
			n, who, cmp.Or(qs[n], "(no question text)"), cmp.Or(notes[n], "none"), n)
		if !slices.Contains(must, n) {
			desc = fmt.Sprintf("Q%d, in %s's words: %s\nNot in the code. Add it if you know; leave empty to send it as not found.", n, who, cmp.Or(qs[n], "(no question text)"))
		}
		// One text field and nothing else: Claude Code 2.1.332 showed an
		// "I don't know" checkbox left alone as checked, and returned it so.
		props[fmt.Sprint("A", n)] = map[string]any{"type": "string", "title": fmt.Sprintf("Q%d: your answer", n), "description": desc}
	}
	h := hash(b)
	props["choice"] = choice(f, m, asked)
	// Claude Code shows a message's first 3 lines: the keys, what it asks,
	// and what is left to the person, then what rapt sends.
	msg := fmt.Sprintf("%s\n%s\n%s left to you: write your answer below, then choose. rapt sends this draft (%d bytes, sha256 %s…) with your answers written in and its TODO(rapt) lines removed; rapt's inbox shows every line.",
		keys, flow.Ask(m, req, false, f.Name), strings.Join(names, ", "), len(b), h[:16])
	return g.show(sdk.InputRequestMap{"send": &sdk.ElicitParams{Mode: "form", Message: msg, RequestedSchema: map[string]any{
		"type": "object", "required": []string{"choice"}, "properties": props}}},
		shown{thread: m.Thread, seq: m.Seq, version: m.Version, sum: h, box: box(m), left: left}), ""
}

// answered acts on r, the person's form for s, a draft answer: their text
// goes into the draft as 'rapt approve --edit' would, through flow.Fill,
// [by_human] for each answer typed and, on Send, [not_found] for each one
// they must write left empty (one the agent found nothing for stays as
// it was); a field left out counts as left empty. Then Send sends it, Not
// now leaves it, Discard deletes it, all under the thread's approve lock. Unless why says why no dialog may stand
// for the approve screen now: then what they typed waits in the draft,
// unsent, and the approve screen shows every line before anything goes;
// if a hook could have answered (hooked), the text may be the hook's, not
// the person's, and none of it goes into the draft. r is nil when they
// declined or cancelled the form.
func (g *Gate) answered(ctx context.Context, s shown, r *sdk.ElicitResult, why string, hooked bool) *sdk.CallToolResult {
	if hooked {
		return text("rapt: "+s.thread+": "+dropped, why, s.box)
	}
	if r == nil {
		if why != "" {
			return text("rapt: "+s.thread+": "+waits, why, s.box)
		}
		return text(notNow, s.thread)
	}
	// A field left out is one the person left empty: Claude Code 2.1.332
	// returns no untouched text field. A choice left out, or a field that
	// is no text, sends nothing; what they typed is still written.
	pick, ok := r.Content["choice"].(string)
	if !ok {
		why = cmp.Or(why, "the dialog gave back no choice")
	}
	for _, n := range s.left {
		if v, ok := r.Content[fmt.Sprint("A", n)]; ok {
			if _, ok := v.(string); !ok {
				why = cmp.Or(why, fmt.Sprintf("the dialog gave back no text for Q%d", n))
			}
		}
	}
	send := pick == "send" && why == ""
	f, unlock, err := g.lock(ctx, s.thread)
	if err != nil {
		return text("rapt: "+s.thread+": "+waits, err, s.box)
	}
	defer unlock()
	m, err := g.same(f, s)
	if err != nil {
		return text("rapt: "+s.thread+": "+waits, err, s.box)
	}
	mine, must := map[int]flow.Human{}, flow.Needs(m)
	for _, n := range s.left {
		a, _ := r.Content[fmt.Sprint("A", n)].(string)
		switch t := flow.Typed(a); {
		case t != "":
			mine[n] = flow.Human{Text: t}
		case send && slices.Contains(must, n):
			mine[n] = flow.Human{DontKnow: true}
		}
	}
	if pick == "discard" && why == "" {
		if err := f.Drafts.Delete(m.Thread, m.Seq, m.Version); err != nil {
			return text("rapt: "+s.thread+": "+waits, err, s.box)
		}
		return text(gone, s.thread)
	}
	after := waits
	if len(mine) > 0 {
		e := m
		e.Body = flow.Fill(m.Body, mine)
		var b []byte
		if b, err = message.Render(e); err == nil {
			m, err = f.Edit(m, b)
		}
		if err != nil {
			return text("rapt: "+s.thread+": "+waits, err, s.box)
		}
		after = kept
	}
	switch {
	case why != "":
		return text("rapt: "+s.thread+": "+after, why, s.box)
	case !send && len(mine) > 0:
		return text(notNowKept, s.thread)
	case !send:
		return text(notNow, s.thread)
	}
	o, err := f.Prepare(m)
	return g.approve(ctx, f, s, o, err, kept)
}
