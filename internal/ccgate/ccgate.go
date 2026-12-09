// Package ccgate is the claude-gate experiment ('rapt experiment on
// claude-gate', docs/design.md §5): rapt's approval gate as a dialog in the
// person's own Claude Code session, an MCP form elicitation, only in a
// rapt ui pane's claude. A draft tool, once it saved
// a draft, returns the dialog as the MCP input requests of its result;
// Claude Code shows it to the person and calls the tool again with their
// choice, which Resume reads. The dialog's text is rapt's: flow.Ask, and
// flow.Summary of the exact bytes it binds to by their SHA-256. Accept
// signs and pushes those bytes through flow.Approve, as the inbox's approve screen
// does. Whenever the dialog can't stand for the approve screen (a scanner
// flag, a session rapt ui did not start, a client
// with no form dialog, a hook that could answer it, bytes that changed),
// nothing is sent and the draft waits in rapt's inbox. The
// agent learns only the outcome, in rapt's fixed words, short enough to
// pass on to the person in a line.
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
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	raptmcp "github.com/kubilaygulacdi/rapt/internal/mcp"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

// Experiment is the name 'rapt experiment on' takes for the gate.
const Experiment = "claude-gate"

// Gate asks the person in a Claude Code dialog. Open syncs the hub and
// returns my flow; Hooks are where Claude Code reads what could answer a
// dialog for the person. Session is why the Claude Code session this
// process serves can't have the gate, "" if it can, and what could
// answer the dialog when that session started (Settings.Find), which
// Claude Code then read for good. Show, if set, has rapt ui's inbox open
// my draft in thread by itself: rapt calls it when a hook keeps the dialog
// closed.
type Gate struct {
	Open    func(context.Context) (*flow.Flow, error)
	Hooks   Settings
	Session func() (why string, hook Hook)
	Show    func(thread string)
	// Write writes text, what the person typed in rapt's dialog, as
	// answer n of my draft answer in thread, if it is still the draft
	// with message id draft that answers the message answers, and returns
	// the draft and what is still left in it to them.
	Write func(ctx context.Context, thread string, n int, text, draft, answers string) (message.Message, []int, error)
	// Now is the clock, time.Now if nil.
	Now func() time.Time

	mu    sync.Mutex
	asked map[string]shown // by the request state of a dialog shown, once
}

// shown is a dialog rapt showed: whether to send a draft, the draft it is
// about and the SHA-256 of its bytes then; or, with n, the person's
// answer to question n of my draft answer in thread.
type shown struct {
	thread       string
	seq, version int
	sum          string
	box          string // where the draft waits in rapt's inbox (box)
	n            int
	draft        string    // with n: the draft's message id
	answers      string    // with n: the id of the message it answers
	at           time.Time // when rapt returned it
}

// quick is how soon after a send dialog showed an Accept counts as a key
// the person pressed before they could read it: Enter takes Accept (focus
// starts there), and a dialog that opens as they press Enter, after
// typing an answer or in Claude's prompt, would take theirs.
const quick = time.Second

// tooQuick heads a send dialog shown again after an Accept that came too
// quick.
const tooQuick = "Too quick: shown again so you can read it. "

// Outcomes, all the agent learns of a dialog; text adds how to tell the
// person.
const (
	waits   = "nothing was sent (%v). The draft waits for your human in rapt's %s."
	notNow  = "rapt: your human chose not now; nothing was sent. The draft in %s waits in rapt's inbox."
	unknown = "rapt: nothing was sent: this answers no dialog rapt has open. Any draft waits in rapt's inbox."
)

// box is the section of rapt's inbox where m, a draft, waits: Outbox for
// my request or follow-up, Inbox for my answer.
func box(m message.Message) string {
	if m.Kind == message.KindAnswer {
		return "Inbox"
	}
	return "Outbox"
}

// text is an outcome for the agent, with how to tell the person.
func text(format string, a ...any) *sdk.CallToolResult {
	return plain(format+" Tell your human "+message.Relay+".", a...)
}

// plain is a result for the agent, as it is.
func plain(format string, a ...any) *sdk.CallToolResult {
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: fmt.Sprintf(format, a...)}}}
}

// Ask shows the person the dialog for m, my draft just saved: whether to
// send it. A draft answer with answers only a person can write
// ([needs_human]) gets none: the pane's main session asks them about each
// in Claude Code (rapt_draft_status), and the last answer written opens it.
func (g *Gate) Ask(ctx context.Context, req *sdk.CallToolRequest, m message.Message) *sdk.CallToolResult {
	saved := fmt.Sprintf("rapt: draft %s saved at seq %d; ", m.Thread, m.Seq)
	cant := "rapt's dialog couldn't open here: "
	if left := flow.Needs(m); len(left) > 0 {
		var qs []string
		for _, n := range left {
			qs = append(qs, fmt.Sprint("Q", n))
		}
		return text(saved+"nothing was sent. %s left to your human: rapt_draft_status says how the main session asks them.", strings.Join(qs, ", "))
	}
	why := g.check(req, m.Thread)
	if why != "" {
		return text(saved+waits, cant+why, box(m))
	}
	f, err := g.open(ctx)
	if err != nil {
		return text(saved+waits, cant+err.Error(), box(m))
	}
	r, why := g.send(ctx, f, m)
	if why != "" {
		return text(saved+waits, cant+why, box(m))
	}
	return r
}

// Resume reads the person's answer to a dialog Ask, Type or Resume
// showed, if req carries one, and acts on it: a send dialog's Accept
// sends, anything else is Not now; nil if req carries none.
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
	if s.n > 0 {
		return g.typed(ctx, req, s)
	}
	// The verdict again, not the bytes: another Claude Code session on the
	// machine rewrites files rapt reads (its plugin lists) without a hook.
	why := g.check(req, s.thread)
	r, _ := req.Params.InputResponses["send"].(*sdk.ElicitResult)
	if r != nil && r.Action != "accept" {
		r = nil
	}
	if why != "" {
		return text("rapt: "+s.thread+": "+waits, why, s.box)
	}
	if r == nil { // Decline, Esc (cancel), or none
		return text(notNow, s.thread)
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
	if g.now().Sub(s.at) < quick { // not read: shown again, never sent
		out, why := g.sendLocked(f, m, tooQuick)
		if why != "" {
			return text("rapt: "+s.thread+": "+waits, why, s.box)
		}
		return out
	}
	o, err := f.Prepare(m)
	if err == nil && hash(o.Bytes) != s.sum {
		err = fmt.Errorf("the draft changed after the dialog showed it")
	}
	return g.approve(ctx, f, s, o, err, waits)
}

// open is g.Open, its error, which syncing the hub can fill with the hub's
// or its git server's text, framed as data (mcp.FrameHubError).
func (g *Gate) open(ctx context.Context) (*flow.Flow, error) {
	f, err := g.Open(ctx)
	return f, raptmcp.FrameHubError(err)
}

// lock opens my flow and takes the approve lock of thread.
func (g *Gate) lock(ctx context.Context, thread string) (*flow.Flow, func(), error) {
	f, err := g.open(ctx)
	if err != nil {
		return nil, nil, err
	}
	unlock, err := f.Lock(thread)
	if err != nil {
		return nil, nil, err
	}
	return f, unlock, nil
}

// approve sends o, prepared from the draft s showed (err if it couldn't
// be), unless the scanner flags it, as the approve screen does, under the
// approve lock the caller holds; fallback is the outcome if nothing goes.
func (g *Gate) approve(ctx context.Context, f *flow.Flow, s shown, o flow.Outgoing, err error, fallback string) *sdk.CallToolResult {
	if err == nil && len(scan.Scan(string(o.Bytes))) > 0 {
		err = fmt.Errorf("the scanner flags it")
	}
	if err != nil {
		return text("rapt: "+s.thread+": "+fallback, err, s.box)
	}
	sent, commit, err := f.Approve(ctx, o, o.Msg.Thread)
	err = raptmcp.FrameHubError(err) // a push's error can hold the git server's remote: lines
	switch {
	case sent && err != nil:
		return text("rapt: your human sent it (%s, hub commit %s), but %v", o.Path, cmp.Or(commit, "unknown"), err)
	case sent:
		return text("rapt: your human sent it (%s, hub commit %s).", o.Path, cmp.Or(commit, "unknown"))
	}
	return text("rapt: "+s.thread+": "+fallback, err, s.box)
}

// check is why no dialog may stand for the approve screen now, "" if one
// may. When a hook is why, rapt ui's inbox opens my draft in thread
// (Show), unless thread is "": a draft answer with answers left to the
// person.
func (g *Gate) check(req *sdk.CallToolRequest, thread string) (why string) {
	var c *sdk.ElicitationCapabilities
	if req.Session != nil {
		if p := req.Session.InitializeParams(); p != nil && p.Capabilities != nil {
			c = p.Capabilities.Elicitation
		}
	}
	_, hook := g.Hooks.Find()
	why, first := "rapt can't tell this is a rapt ui pane's claude", Hook{}
	if g.Session != nil {
		why, first = g.Session()
	}
	switch {
	case why != "":
		return why
	case c == nil || c.Form == nil && c.URL != nil:
		return "this client shows no form dialog"
	case first.File == "" && hook.File == "":
		return ""
	}
	if g.Show != nil && thread != "" {
		g.Show(thread)
	}
	switch {
	case first.Mod:
		return first.mod(thread != "")
	case first.File != "":
		return "a hook file Claude Code read at its start could answer it: see 'rapt integration status', then restart claude"
	case hook.Mod:
		return hook.mod(thread != "")
	}
	return "a hook file could answer it: see 'rapt integration status'"
}

// mod is why h, a plugin's hook module, keeps the dialog closed, and what
// the person can do, in a line for the agent: approve in rapt, where it
// opens, or else use rapt.
func (h Hook) mod(opens bool) string {
	p, what := "a plugin", "whose mod rapt can't read"
	if h.Plugin != "" {
		p = "the plugin " + h.Plugin
	}
	if h.What != "" {
		what = "whose mod handles " + h.What
	}
	do := "they use rapt instead"
	if opens {
		do = "they approve in rapt, where it opens by itself"
	}
	return p + ", " + what + ", could answer it in your human's place; " + do + ", or remove that plugin and restart claude"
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
func (g *Gate) send(ctx context.Context, f *flow.Flow, m message.Message) (*sdk.CallToolResult, string) {
	unlock, err := f.Lock(m.Thread)
	if err != nil {
		return nil, err.Error()
	}
	defer unlock()
	return g.sendLocked(f, m, "")
}

// sendLocked is send, under the approve lock of m's thread, which the
// caller holds.
func (g *Gate) sendLocked(f *flow.Flow, m message.Message, head string) (*sdk.CallToolResult, string) {
	m, err := f.Renumber(m)
	var o flow.Outgoing
	if err == nil {
		o, err = f.Prepare(m)
	}
	if err != nil {
		return nil, err.Error()
	}
	if len(scan.Scan(string(o.Bytes))) > 0 {
		return nil, "the scanner flags it"
	}
	_, msgs, _ := f.Thread(m.Thread)
	_, asked := flow.About(m, msgs)
	h := hash(o.Bytes)
	var sum []string
	for _, l := range flow.Summary(m, asked, f.Name) {
		sum = append(sum, strings.TrimSpace(l.Lead+l.Text))
	}
	msg := strings.Join([]string{head + flow.AskIn(m, msgs, false, f.Name), line(strings.Join(sum, " · ")),
		fmt.Sprintf("Accept sends it; Decline leaves it in rapt's inbox. %d bytes, sha256 %s…", len(o.Bytes), h[:16])}, "\n")
	return g.show(sdk.InputRequestMap{"send": &sdk.ElicitParams{Mode: "form", Message: msg, RequestedSchema: noFields}},
		shown{thread: m.Thread, seq: m.Seq, version: m.Version, sum: h, box: box(m)}), ""
}

// Claude Code 2.1.332 shows a dialog's message as its first 3 lines,
// then "… (+N more lines)", and each line, title and description on one
// line cut at the terminal's width, a line break in a description as
// U+FFFD, whatever the terminal's size (checked live). So a dialog's
// message is 3 lines, with no more than a line of the short view, and
// each description one short line; rapt's inbox shows the rest.

// line is s, printable, as one line of at most 300 bytes.
func line(s string) string {
	s = flow.Printable(strings.Join(strings.Fields(s), " "))
	if len(s) > 300 {
		s = strings.ToValidUTF8(s[:300], "") + " …"
	}
	return s
}

// noFields is the send dialog's schema: no field, only Claude Code's own
// Accept and Decline (decided 2026-11-27). Accept sends the bytes shown;
// Decline and Esc (cancel) leave the draft in rapt's inbox. In Claude
// Code 2.1.332 (checked live) focus starts on Accept, so Enter sends.
var noFields = map[string]any{"type": "object", "properties": map[string]any{}}

// Type shows the person a dialog to type their answer to question n of
// my draft answer in thread, one the draft leaves to them: what they type
// goes from Claude Code's dialog to rapt, never through the model. Resume
// writes it (Write) and, once none is left, shows the send dialog.
func (g *Gate) Type(ctx context.Context, req *sdk.CallToolRequest, thread string, n int) *sdk.CallToolResult {
	inbox := fmt.Sprintf("Your human can answer Q%d in rapt's Inbox, where the draft waits.", n)
	if why := g.check(req, ""); why != "" {
		return text("rapt: nothing was written (rapt's dialog couldn't open here: %s). %s", why, inbox)
	}
	f, err := g.open(ctx)
	var m message.Message
	if err == nil {
		m, err = answerDraft(f, thread)
	}
	if err != nil {
		return text("rapt: nothing was written (%v). %s", err, inbox)
	}
	_, asked := f.About(m)
	qs, _ := flow.Asks(asked, m)
	msg := strings.Join([]string{"Type your answer, then Enter to finish it and Enter on Accept.",
		line(fmt.Sprintf("Q%d, %s asked: %s", n, f.Name(asked.From), qs[n])),
		"It goes straight to rapt, as you type it; nothing is sent until you Accept sending it."}, "\n")
	schema := map[string]any{"type": "object", "required": []string{"answer"}, "properties": map[string]any{"answer": map[string]any{
		"type": "string", "minLength": 1, "title": fmt.Sprintf("Your answer to Q%d", n), "description": "rapt writes it in your draft answer as yours."}}}
	return g.show(sdk.InputRequestMap{"answer": &sdk.ElicitParams{Mode: "form", Message: msg, RequestedSchema: schema}}, shown{thread: thread, n: n, box: "Inbox", draft: m.ID, answers: m.InReplyTo})
}

// typed writes what the person typed in the dialog s, Type's, and shows
// the send dialog once no answer is left to them.
func (g *Gate) typed(ctx context.Context, req *sdk.CallToolRequest, s shown) *sdk.CallToolResult {
	if why := g.check(req, ""); why != "" {
		return text("rapt: nothing was written (%s). Your human can answer Q%d in rapt's Inbox, where the draft waits.", why, s.n)
	}
	r, _ := req.Params.InputResponses["answer"].(*sdk.ElicitResult)
	t := ""
	if r != nil && r.Action == "accept" {
		t, _ = r.Content["answer"].(string)
	}
	if t = flow.Typed(t); t == "" {
		return plain("rapt: your human typed no answer to Q%d; nothing was written or sent. Ask them what they want to do about it, as rapt_draft_status said.", s.n)
	}
	if g.Write == nil {
		return text(unknown)
	}
	m, left, err := g.Write(ctx, s.thread, s.n, t, s.draft, s.answers)
	if err != nil {
		return plain("rapt: nothing was written: %v", err)
	}
	if len(left) > 0 {
		var qs []string
		for _, l := range left {
			qs = append(qs, fmt.Sprint("Q", l))
		}
		return plain("rapt: your human's answer to Q%d is in the draft answer %s; nothing was sent. Still left to your human: %s. Ask them as rapt_draft_status said.", s.n, s.thread, strings.Join(qs, ", "))
	}
	f, err := g.open(ctx)
	if err != nil {
		return text("rapt: "+s.thread+": "+waits, err, s.box)
	}
	out, why := g.send(ctx, f, m)
	if why != "" {
		return text("rapt: "+s.thread+": "+waits, "rapt's dialog couldn't open here: "+why, s.box)
	}
	return out
}

// answerDraft is my draft answer in thread.
func answerDraft(f *flow.Flow, thread string) (message.Message, error) {
	ds, err := f.Drafts.List()
	for _, d := range ds {
		if d.Thread == thread && d.Kind == message.KindAnswer {
			return d, nil
		}
	}
	return message.Message{}, cmp.Or(err, fmt.Errorf("no draft answer to %s waits in rapt", thread))
}

// show returns reqs as the input requests of a result, under a request
// state new to this process, which Resume takes once.
func (g *Gate) show(reqs sdk.InputRequestMap, s shown) *sdk.CallToolResult {
	state := rand.Text()
	s.at = g.now()
	g.mu.Lock()
	if g.asked == nil {
		g.asked = map[string]shown{}
	}
	g.asked[state] = s
	g.mu.Unlock()
	return &sdk.CallToolResult{InputRequests: reqs, RequestState: state}
}

// now is g's clock.
func (g *Gate) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

func hash(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
