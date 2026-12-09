package cli

import (
	"bufio"
	"context"
	_ "embed"
	"flag"
	"fmt"
	"io"
	"runtime"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/ccgate"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	raptmcp "github.com/kubilaygulacdi/rapt/internal/mcp"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/setup"
)

// skill is the guide 'rapt --skill' prints for the requester's agent.
//
//go:embed skill.md
var skill string

// gateNow is the clock of the gate in Claude Code: when it showed a send
// dialog, and whether an Accept came too quick after. Tests replace it.
var gateNow = time.Now

func mcpCmd() *command {
	var research bool
	return &command{
		name:  "mcp",
		short: "Serve rapt's MCP tools to your coding agent on stdin and stdout",
		long: `Serve rapt's MCP tools to your coding agent on stdin and stdout:
rapt_directory lists the hub, rapt_draft_request and rapt_draft_followup
draft a request or a follow-up on this machine, rapt_status shows your
threads' states without any message's text, rapt_read reads the answers
you delivered to the agent, and rapt_known lists all a project answered it
so far. rapt_setup walks rapt's one-time setup (/rapt): each step asks you
in a Claude Code form, and acts only on your answers there; it never
approves a person or a project. No tool sends, approves or delivers: you do
that with 'rapt approve' and 'rapt deliver', in your own terminal. 'rapt
--skill' prints the agent's guide; 'rapt integration install claude'
registers this server for Claude Code.

--research, which only rapt ui's claude gets, adds the tools of its
read-only rapt-research subagent, which rapt's hook lets only that
subagent call: rapt_request reads an incoming request to the repo's
project and rapt_draft_answer saves a draft answer to it; rapt_draft_status
tells, in rapt's words, whether one waits and what it leaves to you, which
the session asks you about: you type your answer in rapt's own dialog
(rapt_answer_left), or it sends the question back to the subagent with
a hint you typed (rapt_recheck), or asks the subagent, once per question,
to propose how your side could do or provide it (rapt_propose), which
goes into the draft only if you choose to send it. rapt_correct keeps a
correction of an answer you sent, with your reason, and the subagent
researches it again and drafts the corrected answer, which you approve as
any answer. rapt_read_incoming, the subagent's too, reads a thread asked of
your project when the session starts it to tell what was asked and what you
answered.`,
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&research, "research", false, "add the research subagent's tools (rapt ui's claude only)")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			p, err := config.Resolve(env.Getenv)
			if err != nil {
				return fmt.Errorf("resolve paths: %w", err)
			}
			d := raptmcp.Deps{
				Open:      func(ctx context.Context) (*flow.Flow, error) { return openFlow(ctx, env) },
				Ref:       func(ctx context.Context) (message.Ref, error) { return repoRef(ctx, env, "") },
				Delivered: delivery.Dir(p.Data),
				Now:       now,
				Pane:      research, // only rapt ui's claude gets --research
			}
			if research {
				d.Incoming = func(ctx context.Context, thread string) (raptmcp.Incoming, error) {
					in, _, _, err := incoming(ctx, env, thread)
					return in, err
				}
				d.Draft = func(ctx context.Context, thread string, answers []flow.AgentAnswer) (message.Message, error) {
					m, err := draftAnswer(ctx, env, thread, answers)
					if err == nil {
						markDrafted(env, m)
					}
					return m, err
				}
				d.Plan = func(ctx context.Context, thread string, seq int, qs []int, why string) (flow.Correction, error) {
					return planCorrection(ctx, env, thread, seq, qs, why)
				}
				d.Waiting = func(ctx context.Context, thread string) (bool, error) { return draftWaiting(ctx, env, thread) }
				d.Deleted = func(_ context.Context, thread string) (string, error) { return draftDeleted(p, thread) }
				d.Left = func(ctx context.Context, thread string) ([]raptmcp.Left, error) { return draftLeft(ctx, env, thread) }
				d.DontKnow = func(ctx context.Context, thread string, n int) (message.Message, []int, error) {
					return answerLeft(ctx, env, thread, n, "", true, "", "")
				}
				d.Recheck = func(ctx context.Context, thread string, a flow.AgentAnswer) (message.Message, error) {
					m, err := recheckAnswer(ctx, env, thread, a)
					if err == nil {
						markDrafted(env, m)
					}
					return m, err
				}
				d.Propose = func(ctx context.Context, thread string, a flow.AgentAnswer) error {
					return saveProposal(ctx, env, thread, a)
				}
				d.AskProposal = func(ctx context.Context, thread string, n int) error { return askProposal(ctx, env, thread, n) }
				d.UseProposal = func(ctx context.Context, thread string, n int) (message.Message, []int, error) {
					m, still, err := useProposal(ctx, env, thread, n)
					if err == nil {
						markDrafted(env, m)
					}
					return m, still, err
				}
				d.Drafted = func(m message.Message) { markAsked(env, m.Thread); markDrafted(env, m) }
			}
			// The gate only for a rapt ui pane's claude that has it as this
			// starts: a pane on Windows, of a workspace started before it was
			// on, or of a claude started with flags of the person's keeps the
			// plain words, as with the gate off.
			if session := gateSession(env, p); research && gateOn(runtime.GOOS, experimentOn(p, ccgate.Experiment)) {
				if why, _ := session(); why == "" {
					g := &ccgate.Gate{Open: d.Open, Hooks: claudeHooks(ctx, env), Session: session, Now: gateNow, Show: func(thread string) { markOpen(env, thread) }}
					g.Write = func(ctx context.Context, thread string, n int, text, draft, answers string) (message.Message, []int, error) {
						return answerLeft(ctx, env, thread, n, text, false, draft, answers)
					}
					d.Type = g.Type
					d.Ask, d.Resume = g.Ask, g.Resume
				}
			}
			steps := &setupSteps{env: env, pane: research}
			// What is set up is read from the hub: an error of that, a sync's, is
			// framed as data for the agent.
			next := func(ctx context.Context, a setup.Args) (*setup.Step, setup.Done, error) {
				st, done, err := steps.mcpNext(ctx, a)
				return st, done, raptmcp.FrameHubError(err)
			}
			u := &setup.Setup{Next: next, Hooks: claudeHooks(ctx, env).Check, Lock: steps.lock}
			d.Setup = func(ctx context.Context, req *sdk.CallToolRequest, add bool, path string) *sdk.CallToolResult {
				return u.Call(ctx, req, setup.Args{Add: add, Path: path})
			}
			s := raptmcp.New(d)
			return s.Run(ctx, &sdk.IOTransport{Reader: io.NopCloser(env.Stdin), Writer: nopCloser{env.Stdout}})
		},
	}
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

func deliverCmd() *command {
	var seq int
	var full bool
	return &command{
		name:  "deliver",
		args:  "<thread>",
		short: "Show an answer, then hand its exact bytes to your coding agent (on a terminal)",
		long: `Show an answer to your request (by default the latest) as approve shows a
draft, as a person reads it or with --full its exact bytes, after its
sender, project, commit and open questions. Type the thread id to deliver
its exact bytes: your coding agent can then read them with rapt_read, as
untrusted data. Like approve, deliver uses only the terminal it runs in the
foreground of: your agent can't deliver to itself.`,
		flags: func(fs *flag.FlagSet) {
			fs.IntVar(&seq, "seq", 0, "deliver the answer at this seq instead")
			fs.BoolVar(&full, "full", false, "show the exact bytes, not a person's view of them")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 1 || !message.ValidThreadID(args[0]) || seq < 0 {
				return usageError{"want one argument, a <thread> id like T-7f3k9q, and at most a positive --seq"}
			}
			thread := args[0]
			term, err := terminal(env, "deliver", "the answer", thread, "Nothing was delivered")
			if err != nil {
				return err
			}
			defer term.Close()
			f, err := openFlow(ctx, env)
			var a flow.Msg
			var raw []byte
			var header string
			if err == nil {
				a, raw, header, err = delivery.Pick(f, thread, seq)
			}
			if err != nil {
				return err
			}
			if err := show(ctx, env, term, f, header, raw, a.Msg, true, full, "Type "+thread+" to deliver them, anything else to stop: "); err != nil {
				return err
			}
			in := bufio.NewReader(term)
			if err := drain(term, in); err != nil {
				return err
			}
			line, _ := in.ReadString('\n')
			if strings.TrimSpace(line) != thread {
				fmt.Fprintln(term)
			}
			err = delivery.Deliver(func() (*flow.Flow, error) { return openFlow(ctx, env) }, a, strings.TrimSpace(line), now())
			if err != nil {
				return err
			}
			fmt.Fprintf(env.Stdout, "Delivered seq %d of %s. Tell your agent:\nrapt: answer for %s from %s is ready — call rapt_read(\"%s\")\n", a.Msg.Seq, thread, thread, a.Msg.From, thread)
			return nil
		},
	}
}
