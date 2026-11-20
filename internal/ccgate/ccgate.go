// Package ccgate is the claude-gate experiment (RAPT_EXPERIMENT=claude-gate,
// docs/design.md §5): rapt's approval gate as a dialog in the person's own
// Claude Code session, an MCP form elicitation. A draft tool, once it saved
// a draft, returns the dialog as the MCP input requests of its result;
// Claude Code shows it to the person and calls the tool again with their
// choice, which Resume reads. The dialog's text is rapt's: flow.Ask, and
// flow.Summary of the exact bytes it binds to by their SHA-256. Send signs
// and pushes those bytes through flow.Approve, as the inbox's approve screen
// does. Whenever the dialog can't stand for the approve screen (a scanner
// flag, a client with no form dialog, a hook that could answer it, bytes
// that changed), nothing is sent and the draft waits in rapt's inbox. The
// agent learns only the outcome, in rapt's fixed words.
package ccgate

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

// Experiment is the RAPT_EXPERIMENT name that turns the gate on.
const Experiment = "claude-gate"

// Gate asks the person in a Claude Code dialog. Open syncs the hub and
// returns my flow; Hooks are where Claude Code reads what could answer a
// dialog for the person.
type Gate struct {
	Open  func(context.Context) (*flow.Flow, error)
	Hooks Settings

	mu    sync.Mutex
	asked map[string]shown // by the request state of a dialog shown, once
}

// shown is a dialog rapt showed: the draft it asks whether to send, and
// the SHA-256 of its bytes then. seen is the Hooks fingerprint.
type shown struct {
	thread       string
	seq, version int
	sum, seen    string
}

// Outcomes, all the agent learns of a dialog.
const (
	waits   = "nothing was sent: the draft waits in rapt's inbox for your human (%s)."
	notNow  = "rapt: your human chose not now; nothing was sent. The draft in %s waits in rapt's inbox."
	gone    = "rapt: your human discarded the draft in %s; nothing was sent."
	unknown = "rapt: nothing was sent: this answers no dialog rapt has open. Any draft waits in rapt's inbox."
)

func text(format string, a ...any) *sdk.CallToolResult {
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: fmt.Sprintf(format, a...)}}}
}

// Ask shows the person the dialog for m, my draft just saved: whether to
// send it.
func (g *Gate) Ask(ctx context.Context, req *sdk.CallToolRequest, m message.Message) *sdk.CallToolResult {
	saved := fmt.Sprintf("rapt: draft %s saved at seq %d; ", m.Thread, m.Seq)
	seen, why := g.check(req)
	if why != "" {
		return text(saved+waits, why)
	}
	f, err := g.Open(ctx)
	if err != nil {
		return text(saved+waits, err)
	}
	r, why := g.send(ctx, f, m, seen)
	if why != "" {
		return text(saved+waits, why)
	}
	return r
}

// Resume reads the person's choice in a dialog Ask or Resume showed, if
// req carries one, and acts on it; nil if req carries none.
func (g *Gate) Resume(ctx context.Context, req *sdk.CallToolRequest) *sdk.CallToolResult {
	if req.Params == nil || req.Params.InputResponses == nil {
		return nil
	}
	g.mu.Lock()
	s, ok := g.asked[req.Params.RequestState]
	delete(g.asked, req.Params.RequestState)
	g.mu.Unlock()
	if !ok {
		return text(unknown)
	}
	seen, why := g.check(req)
	if why == "" && seen != s.seen {
		why = "Claude Code's settings changed while the dialog was open"
	}
	if why != "" {
		return text("rapt: "+s.thread+": "+waits, why)
	}
	got := func(id string) *sdk.ElicitResult {
		r, _ := req.Params.InputResponses[id].(*sdk.ElicitResult)
		if r == nil || r.Action != "accept" {
			return nil
		}
		return r
	}
	r := got("send")
	if r == nil || r.Content["choice"] == "later" {
		return text(notNow, s.thread)
	}
	f, err := g.Open(ctx)
	unlock := func() {}
	if err == nil {
		unlock, err = f.Lock(s.thread)
	}
	if err != nil {
		return text("rapt: "+s.thread+": "+waits, err)
	}
	defer unlock()
	m, err := g.same(f, s)
	switch {
	case err != nil:
		return text("rapt: "+s.thread+": "+waits, err)
	case r.Content["choice"] == "discard":
		if err := f.Drafts.Delete(m.Thread, m.Seq, m.Version); err != nil {
			return text("rapt: "+s.thread+": "+waits, err)
		}
		return text(gone, s.thread)
	case r.Content["choice"] != "send":
		return text(notNow, s.thread)
	}
	o, err := f.Prepare(m)
	if err == nil && hash(o.Bytes) != s.sum {
		err = fmt.Errorf("the draft changed after the dialog showed it")
	} else if err == nil && len(scan.Scan(string(o.Bytes))) > 0 {
		err = fmt.Errorf("the scanner flags it: acknowledge each flag there")
	}
	if err != nil {
		return text("rapt: "+s.thread+": "+waits, err)
	}
	sent, commit, err := f.Approve(ctx, o, o.Msg.Thread)
	switch {
	case sent && err != nil:
		return text("rapt: your human sent it (%s, hub commit %s), but %v", o.Path, cmp.Or(commit, "unknown"), err)
	case sent:
		return text("rapt: your human sent it (%s, hub commit %s).", o.Path, cmp.Or(commit, "unknown"))
	}
	return text("rapt: "+s.thread+": "+waits, err)
}

// check is the Hooks fingerprint, and why no dialog may stand for the
// approve screen now, "" if one may.
func (g *Gate) check(req *sdk.CallToolRequest) (seen, why string) {
	var c *sdk.ElicitationCapabilities
	if req.Session != nil {
		if p := req.Session.InitializeParams(); p != nil && p.Capabilities != nil {
			c = p.Capabilities.Elicitation
		}
	}
	seen, hook := g.Hooks.Check()
	switch {
	case c == nil || c.Form == nil && c.URL != nil:
		return seen, "this client shows no form dialog"
	case hook != "":
		return seen, "an Elicitation hook could answer rapt's dialog instead of your human: " + hook
	}
	return seen, ""
}

// same is my draft s showed, unless it changed since: other bytes, or gone.
func (g *Gate) same(f *flow.Flow, s shown) (message.Message, error) {
	m, err := f.DraftAt(s.thread, s.seq)
	var b []byte
	if err == nil {
		b, err = message.Render(m)
	}
	if err == nil && (m.Version != s.version || hash(b) != s.sum) {
		err = fmt.Errorf("the draft changed after the dialog showed it")
	}
	return m, err
}

// send moves m to its thread's next seq if need be, prepares it and returns
// the send dialog for its exact bytes; why says why it can't.
func (g *Gate) send(ctx context.Context, f *flow.Flow, m message.Message, seen string) (*sdk.CallToolResult, string) {
	unlock, err := f.Lock(m.Thread)
	if err != nil {
		return nil, err.Error()
	}
	defer unlock()
	m, err = f.Renumber(m)
	var o flow.Outgoing
	if err == nil {
		o, err = f.Prepare(m)
	}
	if err != nil {
		return nil, err.Error()
	}
	if len(scan.Scan(string(o.Bytes))) > 0 {
		return nil, "the scanner flags it: acknowledge each flag there"
	}
	req, asked := f.About(m)
	var sum []string
	for _, l := range flow.Summary(m, asked, f.Name) {
		sum = append(sum, l.Lead+l.Text)
	}
	h := hash(o.Bytes)
	msg := fmt.Sprintf("%s\nrapt sends exactly these %d bytes, sha256 %s…; rapt's inbox shows every line.", flow.Ask(m, req, false, f.Name), len(o.Bytes), h[:16])
	schema := map[string]any{"type": "object", "required": []string{"choice"}, "properties": map[string]any{
		"choice": map[string]any{"type": "string", "title": "Send it?", "description": strings.Join(sum, "\n"), "oneOf": []any{
			map[string]any{"const": "send", "title": "Send it now"},
			map[string]any{"const": "later", "title": "Not now: it waits in rapt's inbox"},
			map[string]any{"const": "discard", "title": "Discard the draft"},
		}},
	}}
	return g.show(sdk.InputRequestMap{"send": &sdk.ElicitParams{Mode: "form", Message: msg, RequestedSchema: schema}},
		shown{thread: m.Thread, seq: m.Seq, version: m.Version, sum: h, seen: seen}), ""
}

// show returns reqs as the input requests of a result, under a request
// state new to this process, which Resume takes once.
func (g *Gate) show(reqs sdk.InputRequestMap, s shown) *sdk.CallToolResult {
	state := rand.Text()
	g.mu.Lock()
	if g.asked == nil {
		g.asked = map[string]shown{}
	}
	g.asked[state] = s
	g.mu.Unlock()
	return &sdk.CallToolResult{InputRequests: reqs, RequestState: state}
}

func hash(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
