// Package ccgate is the claude-gate experiment ('rapt experiment on
// claude-gate', docs/design.md §5): rapt's approval gate as a dialog in the
// person's own Claude Code session, an MCP form elicitation, only in a
// rapt ui pane's claude. A draft tool, once it saved
// a draft, returns the dialog as the MCP input requests of its result;
// Claude Code shows it to the person and calls the tool again with their
// choice, which Resume reads. The dialog's text is rapt's: flow.Ask, and
// flow.Summary of the exact bytes it binds to by their SHA-256. Send signs
// and pushes those bytes through flow.Approve, as the inbox's approve screen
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
	"regexp"
	"strings"
	"sync"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

// Experiment is the name 'rapt experiment on' takes for the gate.
const Experiment = "claude-gate"

// Gate asks the person in a Claude Code dialog. Open syncs the hub and
// returns my flow; Hooks are where Claude Code reads what could answer a
// dialog for the person. Session is why the Claude Code session this
// process serves can't have the gate, "" if it can, and the first file
// that could name an Elicitation hook when that session started, which
// Claude Code then read for good.
type Gate struct {
	Open    func(context.Context) (*flow.Flow, error)
	Hooks   Settings
	Session func() (why, hook string)

	mu    sync.Mutex
	asked map[string]shown // by the request state of a dialog shown, once
}

// shown is a dialog rapt showed, whether to send a draft: the draft it is
// about and the SHA-256 of its bytes then.
type shown struct {
	thread       string
	seq, version int
	sum          string
	box          string // where the draft waits in rapt's inbox (box)
}

// Outcomes, all the agent learns of a dialog; text adds how to tell the
// person.
const (
	waits   = "nothing was sent (%v). The draft waits for your human in rapt's %s."
	notNow  = "rapt: your human chose not now; nothing was sent. The draft in %s waits in rapt's inbox."
	gone    = "rapt: your human discarded the draft in %s; nothing was sent."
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
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: fmt.Sprintf(format, a...) + " Tell your human " + message.Relay + "."}}}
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
	why := g.check(req)
	if why != "" {
		return text(saved+waits, cant+why, box(m))
	}
	f, err := g.Open(ctx)
	if err != nil {
		return text(saved+waits, cant+err.Error(), box(m))
	}
	r, why := g.send(ctx, f, m)
	if why != "" {
		return text(saved+waits, cant+why, box(m))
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
	// The verdict again, not the bytes: another Claude Code session on the
	// machine rewrites files rapt reads (its plugin lists) without a hook.
	why := g.check(req)
	r, _ := req.Params.InputResponses["send"].(*sdk.ElicitResult)
	if r != nil && r.Action != "accept" {
		r = nil
	}
	if why != "" {
		return text("rapt: "+s.thread+": "+waits, why, s.box)
	}
	if r == nil || r.Content["choice"] != "send" && r.Content["choice"] != "discard" { // later, none, or any other
		return text(notNow, s.thread)
	}
	f, unlock, err := g.lock(ctx, s.thread)
	if err != nil {
		return text("rapt: "+s.thread+": "+waits, err, s.box)
	}
	defer unlock()
	m, err := g.same(f, s)
	switch {
	case err != nil:
		return text("rapt: "+s.thread+": "+waits, err, s.box)
	case r.Content["choice"] == "discard":
		if err := f.Drafts.Delete(m.Thread, m.Seq, m.Version); err != nil {
			return text("rapt: "+s.thread+": "+waits, err, s.box)
		}
		return text(gone, s.thread)
	}
	o, err := f.Prepare(m)
	if err == nil && hash(o.Bytes) != s.sum {
		err = fmt.Errorf("the draft changed after the dialog showed it")
	}
	return g.approve(ctx, f, s, o, err, waits)
}

// lock opens my flow and takes the approve lock of thread.
func (g *Gate) lock(ctx context.Context, thread string) (*flow.Flow, func(), error) {
	f, err := g.Open(ctx)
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
	switch {
	case sent && err != nil:
		return text("rapt: your human sent it (%s, hub commit %s), but %v", o.Path, cmp.Or(commit, "unknown"), err)
	case sent:
		return text("rapt: your human sent it (%s, hub commit %s).", o.Path, cmp.Or(commit, "unknown"))
	}
	return text("rapt: "+s.thread+": "+fallback, err, s.box)
}

// check is why no dialog may stand for the approve screen now, "" if one
// may.
func (g *Gate) check(req *sdk.CallToolRequest) (why string) {
	var c *sdk.ElicitationCapabilities
	if req.Session != nil {
		if p := req.Session.InitializeParams(); p != nil && p.Capabilities != nil {
			c = p.Capabilities.Elicitation
		}
	}
	_, hook := g.Hooks.Check()
	why, first := "rapt can't tell this is a rapt ui pane's claude", ""
	if g.Session != nil {
		why, first = g.Session()
	}
	switch {
	case why != "":
		return why
	case c == nil || c.Form == nil && c.URL != nil:
		return "this client shows no form dialog"
	case first != "":
		return "a hook file Claude Code read at its start could answer it: see 'rapt integration status', then restart claude"
	case hook != "":
		return "a hook file could answer it: see 'rapt integration status'"
	}
	return ""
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
	return g.sendLocked(f, m)
}

// sendLocked is send, under the approve lock of m's thread, which the
// caller holds.
func (g *Gate) sendLocked(f *flow.Flow, m message.Message) (*sdk.CallToolResult, string) {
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
	req, asked := f.About(m)
	h := hash(o.Bytes)
	msg := fmt.Sprintf("%s\n%s\nrapt sends exactly these %d bytes, sha256 %s…; rapt's inbox shows every line.", keys, flow.Ask(m, req, false, f.Name), len(o.Bytes), h[:16])
	schema := map[string]any{"type": "object", "required": []string{"choice"}, "properties": map[string]any{"choice": choice(f, m, asked)}}
	return g.show(sdk.InputRequestMap{"send": &sdk.ElicitParams{Mode: "form", Message: msg, RequestedSchema: schema}},
		shown{thread: m.Thread, seq: m.Seq, version: m.Version, sum: h, box: box(m)}), ""
}

// keys is a dialog's first line: how to choose. In Claude Code 2.1.332
// Enter on the choice's row goes to Accept and never opens it; → does.
const keys = "Press → to choose, then Enter."

// choice is a dialog's send choice for m, my draft, with flow.Summary of
// it, the short view the approve screen shows, as its description. It has
// no default, and the schema requires it: Claude Code 2.1.332 then refuses
// Accept until the person picks one ("This field is required"), so Enter,
// Enter never takes a choice they didn't make (a default Not now did, and
// read as Send to someone who meant it). Send is last, chosen on purpose.
func choice(f *flow.Flow, m, asked message.Message) map[string]any {
	var sum []string
	for _, l := range flow.Summary(m, asked, f.Name) {
		sum = append(sum, l.Lead+l.Text)
	}
	if mine := byHuman(m.Body); len(mine) > 0 {
		// Written in through rapt_answer_left, from what the person told
		// Claude: rapt can't tell their words from the model's, so each
		// shows in full here, before anything goes.
		sum = append(sum, "Written in as your answers, through Claude: check each.")
		sum = append(sum, mine...)
	}
	return map[string]any{"type": "string", "title": "Send it?", "description": strings.Join(sum, "\n"), "oneOf": []any{
		map[string]any{"const": "later", "title": "Not now: it waits in rapt's inbox"},
		map[string]any{"const": "discard", "title": "Discard the draft"},
		map[string]any{"const": "send", "title": "Send it now"},
	}}
}

// byHumanRe is a [by_human] answer's line.
var byHumanRe = regexp.MustCompile(`^\*\*A([0-9]+)\.\*\* \[by_human\] ?(.*)$`)

// byHuman is each [by_human] answer of body, in full, printable: "  A2. "
// and its text, its further lines indented as written.
func byHuman(body string) (out []string) {
	ls := strings.Split(body, "\n")
	for i := 0; i < len(ls); i++ {
		sm := byHumanRe.FindStringSubmatch(ls[i])
		if sm == nil {
			continue
		}
		t := []string{"  A" + sm[1] + ". " + flow.Printable(sm[2])}
		for i+1 < len(ls) && (strings.HasPrefix(ls[i+1], "    ") || ls[i+1] == "" && i+2 < len(ls) && strings.HasPrefix(ls[i+2], "    ")) {
			i++
			if ls[i] == "" {
				t = append(t, "")
			} else {
				t = append(t, "    "+flow.Printable(strings.TrimPrefix(ls[i], "    ")))
			}
		}
		out = append(out, strings.Join(t, "\n"))
	}
	return out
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
