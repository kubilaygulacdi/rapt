// Package setup is rapt's setup steps and how they ask the person. The
// first-time steps (connecting rapt to Claude Code, the identity and its
// signing key, the hub, this repo) run in 'rapt setup', in the person's own
// terminal (internal/tui/wizard), never through an agent. In the person's
// Claude Code, rapt_setup only says what is set up, and rapt_add_repo
// registers a repo, on the person's Accept in a Claude Code form, as the
// MCP input requests of the tool's result; Claude Code shows it and calls
// the tool again with their answers, which this process alone reads and
// acts on. The agent passes nothing a step uses but the folder to
// register, which the form shows, and learns only the outcome, in rapt's
// words. Where a form can't stand for the person (a client with no form
// dialog, a hook that could answer it), nothing changes and the agent gets
// the command the person runs in their own terminal instead. A step runs
// only if it is still the next one when the answers come back, under a
// lock, so a second session, or the same step done by hand meanwhile,
// never makes it run twice.
package setup

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// A Step is what setup still needs. Name is its id; Message and Schema are
// its form; Manual is the command the person runs in their own terminal
// when no form may stand for them; Do acts on the form's answers and says,
// in rapt's words, what it did. Facts are what 'rapt setup' shows on the
// step's own screen in the terminal (a prefilled name, a fingerprint, the
// join line), by key; they never go to an agent.
type Step struct {
	Name, Message, Manual string
	Schema                map[string]any
	Do                    func(ctx context.Context, in map[string]any) (string, error)
	Facts                 map[string]string
	// Same, if set, says why what the form named is no longer what it
	// showed (nil if it is): a form's step is pinned to it when shown, and
	// its answers run the step shown, never one made again from what the
	// agent passed, which may now name something else.
	Same func(ctx context.Context) error
}

// Done is what is set up, when no step is left: Text, in rapt's words,
// and Commands, which the agent gives its person as they are: what only
// their terminal does, as approving a teammate. Facts are what 'rapt
// setup' shows on its done screen, by key; they never go to an agent.
type Done struct {
	Text     string
	Commands []string
	Facts    map[string]string
}

// ErrNickTaken is a hub step's error when the person's nick is someone
// else's on the hub they join: they pick another before joining.
var ErrNickTaken = errors.New("that nick is taken on this hub")

// ErrDone is Run's error when the step is no longer the next one: it was
// done meanwhile, by hand or by another session.
var ErrDone = errors.New("that step is done already")

// Setup serves rapt_setup and rapt_add_repo, and 'rapt setup”s steps
// (Run). Next returns the first step left for args, or nil and what is set
// up. Hooks names
// the first file Claude Code reads hooks from that could answer a form for
// the person, "" if none could (ccgate.Settings.Check). Lock, if set, is
// held from the check that a step is still the next one to the end of its
// Do, so two sessions never run one step twice.
type Setup struct {
	Next  func(ctx context.Context, a Args) (*Step, Done, error)
	Hooks func() (seen, hook string)
	Lock  func() (unlock func(), err error)

	mu    sync.Mutex
	asked map[string]asked // by the request state of a form shown, once
}

// Args are what the agent passed: Add asks to register a repo (rapt_add_repo),
// the one at Path, "" for the session's, which the person still confirms
// in the step's form.
type Args struct {
	Add  bool
	Path string
}

// asked is a form shown: its step, as shown, the agent's args, and when.
type asked struct {
	step *Step
	args Args
	at   time.Time
}

// openFor is how long a form shown waits for its answers. While one does,
// rapt shows no other, so no call of the agent's can close the person's
// form.
const openFor = 10 * time.Minute

// Outcomes the agent learns, with how to tell the person: briefly, as
// for every outcome of rapt's (message.Relay), but for terminal, where one
// command is the only way left.
const (
	relay    = " Tell your human " + message.Relay + "."
	nothing  = "rapt: nothing was changed: %s." + relay + " Call the same tool to try again."
	notDone  = "rapt: the %s step did not finish: %s." + relay + " Call the same tool to try again."
	unknown  = "rapt: nothing was changed: this answers no form rapt has open. Call the same tool to try again."
	busy     = "rapt: nothing was changed: a form of rapt's is open already. Your human answers or closes it first; then call the same tool again."
	terminal = " Tell your human, in at most two short plain lines with no headings and no file paths, to run this one command in their own terminal:\n  %s"
	declined = "rapt: your human declined in rapt's form; nothing was changed." + relay
	closed   = "rapt: your human closed the form; nothing was changed. If no form showed, this session can't show one." + terminal
	commands = " Tell your human in at most two short plain lines, with no headings, no sources and no file paths, and give them these commands as they are:"
	byHand   = "rapt: nothing was changed: %s, so your human sets this step up in their own terminal." + terminal
)

func text(format string, a ...any) *sdk.CallToolResult {
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: fmt.Sprintf(format, a...)}}}
}

// absPath is an absolute path in an error: from / (not //, as in a URL)
// or a drive (C:\ or C:/), at the start or after a space, a quote, a
// bracket, = or :, up to a space, a quote or a bracket, without the
// punctuation that ends it.
var absPath = regexp.MustCompile(`(^|[\s"'(=:])(?:/[^/\s"')]|/$|[A-Za-z]:[\\/])(?:[^\s"')]*[^\s"'):,;.])?`)

// fingerprint is a key's fingerprint in an error.
var fingerprint = regexp.MustCompile(`SHA256:[A-Za-z0-9+/]+`)

// why is err as the agent may learn it (Scrub), without a trailing period.
func why(err error) string { return strings.TrimSuffix(Scrub(err.Error()), ".") }

// Scrub is s as the agent may learn it: every absolute path in it as "a
// path", and every fingerprint as "a fingerprint", which the person reads
// in rapt's forms only.
func Scrub(s string) string {
	return absPath.ReplaceAllString(fingerprint.ReplaceAllString(s, "a fingerprint"), "${1}a path")
}

// say is d as the agent learns it, with how to tell the person.
func (d Done) say() string {
	t := strings.TrimSpace(d.Text)
	if len(d.Commands) == 0 {
		return t + relay
	}
	return t + commands + "\n  " + strings.Join(d.Commands, "\n  ")
}

// Call is rapt_setup: the form of the next step, the outcome of the
// person's answers to one, or what is set up.
func (s *Setup) Call(ctx context.Context, req *sdk.CallToolRequest, args Args) *sdk.CallToolResult {
	if req.Params != nil && req.Params.InputResponses != nil {
		return s.resume(ctx, req)
	}
	st, done, err := s.Next(ctx, args)
	switch {
	case err != nil:
		return text(nothing, why(err))
	case st == nil:
		return text("%s", done.say())
	}
	if no := s.check(req); no != "" {
		return text(byHand, no, st.Manual)
	}
	state := rand.Text()
	s.mu.Lock()
	for k, a := range s.asked {
		if time.Since(a.at) > openFor {
			delete(s.asked, k)
		}
	}
	if len(s.asked) > 0 {
		s.mu.Unlock()
		return text(busy)
	}
	if s.asked == nil {
		s.asked = map[string]asked{}
	}
	s.asked[state] = asked{st, args, time.Now()}
	s.mu.Unlock()
	return &sdk.CallToolResult{RequestState: state, InputRequests: sdk.InputRequestMap{
		st.Name: &sdk.ElicitParams{Mode: "form", Message: st.Message, RequestedSchema: st.Schema}}}
}

// resume acts on the person's answers to a form Call showed. The hook
// verdict is checked again, not the bytes of the files: another session
// rewrites some of them (its plugin lists) with no hook in them.
func (s *Setup) resume(ctx context.Context, req *sdk.CallToolRequest) *sdk.CallToolResult {
	s.mu.Lock()
	a, ok := s.asked[req.Params.RequestState]
	delete(s.asked, req.Params.RequestState)
	s.mu.Unlock()
	if !ok {
		return text(unknown)
	}
	if no := s.check(req); no != "" {
		return text(nothing, no)
	}
	if s.Lock != nil {
		unlock, err := s.Lock()
		if err != nil {
			return text(nothing, why(err))
		}
		defer unlock()
	}
	cur, _, err := s.Next(ctx, a.args)
	switch {
	case err != nil:
		return text(nothing, why(err))
	case cur == nil || cur.Name != a.step.Name:
		if a.step.Same != nil { // pinned: what the agent passed names something else now
			if err := a.step.Same(ctx); err != nil {
				return text(nothing, why(err))
			}
			return text(nothing, "what rapt's form showed changed after it showed it, so nothing was registered")
		}
		return text("rapt: that step is done already; nothing was changed." + relay)
	}
	st := a.step // what the form showed, not cur
	r, _ := req.Params.InputResponses[st.Name].(*sdk.ElicitResult)
	if r != nil && r.Action == "decline" {
		return text(declined)
	}
	if r == nil || r.Action != "accept" {
		return text(closed, st.Manual)
	}
	if st.Same != nil {
		if err := st.Same(ctx); err != nil {
			return text(nothing, why(err))
		}
	}
	out, err := st.Do(ctx, r.Content)
	if err != nil {
		return text(notDone, st.Name, why(err))
	}
	return text("%s", strings.TrimSpace(out)+relay)
}

// Run runs the step named name with the answers in, as resume does for a
// form's: only if it is still the next one (ErrDone if not), under Lock.
// 'rapt setup' runs its screens' steps with it.
func (s *Setup) Run(ctx context.Context, args Args, name string, in map[string]any) (string, error) {
	if s.Lock != nil {
		unlock, err := s.Lock()
		if err != nil {
			return "", err
		}
		defer unlock()
	}
	st, _, err := s.Next(ctx, args)
	switch {
	case err != nil:
		return "", err
	case st == nil || st.Name != name:
		return "", ErrDone
	}
	return st.Do(ctx, in)
}

// check is why no form may stand for the person now, "" if one may.
func (s *Setup) check(req *sdk.CallToolRequest) string {
	var c *sdk.ElicitationCapabilities
	if req.Session != nil {
		if p := req.Session.InitializeParams(); p != nil && p.Capabilities != nil {
			c = p.Capabilities.Elicitation
		}
	}
	_, hook := s.Hooks()
	switch {
	case c == nil || c.Form == nil && c.URL != nil:
		return "this client shows no form"
	case hook != "":
		return "a hook file in Claude Code's settings could answer rapt's form instead of them"
	}
	return ""
}

// Text is the answer named key of a form, trimmed; "" if none.
func Text(in map[string]any, key string) string {
	s, _ := in[key].(string)
	return strings.TrimSpace(s)
}
