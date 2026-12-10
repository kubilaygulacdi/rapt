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
	var pane bool
	return &command{
		name:  "mcp",
		short: "Serve rapt's MCP tools to your coding agent on stdin and stdout",
		long: `Serve rapt's MCP tools to your coding agent on stdin and stdout:
rapt_directory lists the hub, rapt_draft_document drafts a document to a
teammate's project or a reply in a thread of documents, on this machine,
rapt_status shows your threads without any message's text, rapt_read reads
the documents you gave to the agent and the replies and answers delivered
to it, and rapt_known lists what a project answered it in question threads.
rapt_draft_request and rapt_draft_followup still draft in older question
threads. rapt_setup walks rapt's one-time setup (/rapt): each step asks you
in a Claude Code form, and acts only on your answers there; it never
approves a person or a project. No tool sends, approves, gives or
delivers: you do that in rapt, or with 'rapt approve' and 'rapt deliver' in
your own terminal. 'rapt --skill' prints the agent's guide; 'rapt
integration install claude' registers this server for Claude Code.

--pane, which only rapt ui's claude gets, words the tools for a person who
approves in rapt's inbox beside the session, and records which session
drafted in a thread, so a reply comes back to it.`,
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&pane, "pane", false, "serve a rapt ui pane's claude")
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
				Pane:      pane, // only rapt ui's claude gets --pane
			}
			if pane {
				d.Drafted = func(m message.Message) { markAsked(env, m.Thread); markDrafted(env, m) }
			}
			// The gate only for a rapt ui pane's claude that has it as this
			// starts: a pane on Windows, of a workspace started before it was
			// on, or of a claude started with flags of the person's keeps the
			// plain words, as with the gate off.
			if session := gateSession(env, p); pane && gateOn(runtime.GOOS, experimentOn(p, ccgate.Experiment)) {
				if why, _ := session(); why == "" {
					g := &ccgate.Gate{Open: d.Open, Hooks: claudeHooks(ctx, env), Session: session, Now: gateNow, Show: func(thread string) { markOpen(env, thread) }}
					d.Ask, d.Resume = g.Ask, g.Resume
				}
			}
			steps := &setupSteps{env: env, pane: pane}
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
