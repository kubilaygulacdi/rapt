package ccgate

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

// questions returns the one dialog for m, my draft answer with left, its
// answers a person must still write: a field for each, the question framed
// as the asker's words and the agent's note as its own, and the send
// choice. It moves m to its thread's next seq first if need be, under the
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
	who := f.Name(req.From)
	props := map[string]any{}
	var names []string
	for _, n := range left {
		names = append(names, fmt.Sprint("Q", n))
		// One text field and nothing else: Claude Code 2.1.332 showed an
		// "I don't know" checkbox left alone as checked, and returned it so.
		props[fmt.Sprint("A", n)] = map[string]any{"type": "string", "title": fmt.Sprintf("Q%d: your answer", n),
			"description": fmt.Sprintf("Q%d, in %s's words: %s\nThe agent's note to you, its words, never sent: %s\nLeave it empty if you don't know: on Send, Q%d goes as not found, still open.",
				n, who, cmp.Or(qs[n], "(not found)"), cmp.Or(notes[n], "none"), n)}
	}
	h := hash(b)
	props["choice"] = choice(f, m, asked)
	msg := fmt.Sprintf("%s\n%s left to you: write your answer below, then choose.\nrapt sends this draft (%d bytes, sha256 %s…) with your answers written in; rapt's inbox shows every line.",
		flow.Ask(m, req, false, f.Name), strings.Join(names, ", "), len(b), h[:16])
	return g.show(sdk.InputRequestMap{"send": &sdk.ElicitParams{Mode: "form", Message: msg, RequestedSchema: map[string]any{
		"type": "object", "required": []string{"choice"}, "properties": props}}},
		shown{thread: m.Thread, seq: m.Seq, version: m.Version, sum: h, box: box(m), left: left}), ""
}

// answered acts on r, the person's form for s, a draft answer: their text
// goes into the draft as 'rapt approve --edit' would, through flow.Fill,
// [by_human] for each answer typed and, on Send, [not_found] for each left
// empty; then Send sends it, Not now leaves it, Discard deletes it, all
// under the thread's approve lock. Unless why says why no dialog may stand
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
	pick, _ := r.Content["choice"].(string)
	send := pick == "send" && why == ""
	mine := map[int]flow.Human{}
	for _, n := range s.left {
		a, _ := r.Content[fmt.Sprint("A", n)].(string)
		switch t := flow.Typed(a); {
		case t != "":
			mine[n] = flow.Human{Text: t}
		case send:
			mine[n] = flow.Human{DontKnow: true}
		}
	}
	f, unlock, err := g.lock(ctx, s.thread)
	if err != nil {
		return text("rapt: "+s.thread+": "+waits, err, s.box)
	}
	defer unlock()
	m, err := g.same(f, s)
	if err != nil {
		return text("rapt: "+s.thread+": "+waits, err, s.box)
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
