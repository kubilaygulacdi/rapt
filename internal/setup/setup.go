// Package setup is rapt_setup, the one-time setup that the person's own
// Claude Code walks through /rapt: connecting rapt to Claude Code, the
// identity and its signing key, the hub, and the project of the repo the
// session works in. Each step asks the person in a Claude Code form, as
// the MCP input requests of the tool's result; Claude Code shows it and
// calls the tool again with their answers, which this process alone reads
// and acts on. The agent passes nothing a step uses, and learns only the
// outcome, in rapt's words. Where a form can't stand for the person (a
// client with no form dialog, a hook that could answer it), nothing changes
// and the agent gets the command the person runs in their own terminal
// instead. A step runs only if it is still the next one when the answers
// come back, so a second session, or setup done by hand meanwhile, never
// makes it run twice.
package setup

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"sync"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// A Step is what setup still needs. Name is its id; Message and Schema are
// its form; Manual is the command the person runs in their own terminal
// when no form may stand for them; Do acts on the form's answers and says,
// in rapt's words, what it did.
type Step struct {
	Name, Message, Manual string
	Schema                map[string]any
	Do                    func(ctx context.Context, in map[string]any) (string, error)
}

// Setup serves rapt_setup. Next returns the first step left, or nil and
// what is set up; register says the agent asked to register the repo it
// works in, which the person still confirms in the step's form. Hooks fingerprints the files Claude Code reads hooks
// from and names the first that could answer a form for the person, ""
// if none could (ccgate.Settings.Check).
type Setup struct {
	Next  func(ctx context.Context, register bool) (*Step, string, error)
	Hooks func() (seen, hook string)

	mu    sync.Mutex
	asked map[string]asked // by the request state of a form shown, once
}

// asked is a form shown: its step, the Hooks fingerprint then, and
// register.
type asked struct {
	step, seen string
	register   bool
}

// Outcomes the agent learns, with how to tell the person: briefly, as
// for every outcome of rapt's (message.Relay), but for terminal, where one
// command is the only way left.
const (
	relay    = " Tell your human " + message.Relay + "."
	again    = " Then call rapt_setup again for the next step."
	nothing  = "rapt: nothing was changed: %s." + relay + " Call rapt_setup to try again."
	notDone  = "rapt: the %s step did not finish: %s." + relay + " Call rapt_setup to try again."
	unknown  = "rapt: nothing was changed: this answers no form rapt has open. Call rapt_setup to try again."
	terminal = " Tell your human, in at most two short plain lines with no headings and no file paths, to run this one command in their own terminal; call rapt_setup again once they did:\n  %s"
	closed   = "rapt: your human closed the form; nothing was changed. If no form showed, this session can't show one." + terminal
	byHand   = "rapt: nothing was changed: %s, so your human sets this step up in their own terminal." + terminal
)

func text(format string, a ...any) *sdk.CallToolResult {
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: fmt.Sprintf(format, a...)}}}
}

// failed is nothing, for err.
func failed(err error) *sdk.CallToolResult {
	return text(nothing, strings.TrimSuffix(err.Error(), "."))
}

// Call is rapt_setup: the form of the next step, the outcome of the
// person's answers to one, or what is set up.
func (s *Setup) Call(ctx context.Context, req *sdk.CallToolRequest, register bool) *sdk.CallToolResult {
	if req.Params != nil && req.Params.InputResponses != nil {
		return s.resume(ctx, req)
	}
	st, done, err := s.Next(ctx, register)
	switch {
	case err != nil:
		return failed(err)
	case st == nil:
		return text("%s", strings.TrimSpace(done)+relay)
	}
	seen, why := s.check(req)
	if why != "" {
		return text(byHand, why, st.Manual)
	}
	state := rand.Text()
	s.mu.Lock()
	if s.asked == nil {
		s.asked = map[string]asked{}
	}
	s.asked[state] = asked{st.Name, seen, register}
	s.mu.Unlock()
	return &sdk.CallToolResult{RequestState: state, InputRequests: sdk.InputRequestMap{
		st.Name: &sdk.ElicitParams{Mode: "form", Message: st.Message, RequestedSchema: st.Schema}}}
}

// resume acts on the person's answers to a form Call showed.
func (s *Setup) resume(ctx context.Context, req *sdk.CallToolRequest) *sdk.CallToolResult {
	s.mu.Lock()
	a, ok := s.asked[req.Params.RequestState]
	delete(s.asked, req.Params.RequestState)
	s.mu.Unlock()
	if !ok {
		return text(unknown)
	}
	seen, why := s.check(req)
	if why == "" && seen != a.seen {
		why = "Claude Code's settings changed while the form was open"
	}
	if why != "" {
		return text(nothing, why)
	}
	st, _, err := s.Next(ctx, a.register)
	switch {
	case err != nil:
		return failed(err)
	case st == nil || st.Name != a.step:
		return text("rapt: that step is done already." + again)
	}
	r, _ := req.Params.InputResponses[a.step].(*sdk.ElicitResult)
	if r == nil || r.Action != "accept" {
		return text(closed, st.Manual)
	}
	out, err := st.Do(ctx, r.Content)
	if err != nil {
		return text(notDone, st.Name, strings.TrimSuffix(err.Error(), "."))
	}
	out = strings.TrimSpace(out)
	if strings.Contains(out, "\n") { // a line to show as it is: what to say goes below it
		return text("%s\n%s", out, strings.TrimSpace(relay+again))
	}
	return text("%s", out+relay+again)
}

// check is the Hooks fingerprint, and why no form may stand for the person
// now, "" if one may.
func (s *Setup) check(req *sdk.CallToolRequest) (seen, why string) {
	var c *sdk.ElicitationCapabilities
	if req.Session != nil {
		if p := req.Session.InitializeParams(); p != nil && p.Capabilities != nil {
			c = p.Capabilities.Elicitation
		}
	}
	seen, hook := s.Hooks()
	switch {
	case c == nil || c.Form == nil && c.URL != nil:
		return seen, "this client shows no form"
	case hook != "":
		return seen, "a hook file in Claude Code's settings could answer rapt's form instead of them"
	}
	return seen, ""
}

// Text is the answer named key of a form, trimmed; "" if none.
func Text(in map[string]any, key string) string {
	s, _ := in[key].(string)
	return strings.TrimSpace(s)
}
