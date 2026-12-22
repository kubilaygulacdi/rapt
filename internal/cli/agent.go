package cli

import (
	"bufio"
	"cmp"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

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

func mcpCmd() *command {
	var pane bool
	return &command{
		name:  "mcp",
		short: "Serve rapt's MCP tools to your coding agent on stdin and stdout",
		long: `Serve rapt's MCP tools to your coding agent on stdin and stdout:
rapt_directory lists the hub, rapt_draft_document drafts a document to a
teammate's project or a reply in a thread of documents, on this machine,
rapt_status shows your threads without any message's text, rapt_read reads
your threads of documents, but a document held until you give it (the
scanner flagged it, or it holds hidden characters), and the answers
delivered to the agent, and rapt_known lists what a project answered it in question threads
an older rapt asked. rapt_setup walks rapt's one-time setup (/rapt): each
step asks you in a Claude Code form, and acts only on your answers there;
it never approves a person or a project. No tool sends, approves, gives or
delivers: you do that in rapt, or with 'rapt approve' and 'rapt deliver' in
your own terminal. 'rapt --skill' prints the agent's guide; 'rapt
integration install claude' registers this server for Claude Code.

--pane, which only rapt ui's claude gets, words the tools for a person who
approves in rapt's inbox beside the session, and records which session
drafted in a thread, so a reply comes back to it.

When a newer rapt is out, one tool result of a session, the first after
rapt's check has its answer, says so in one line: you update it, with 'rapt update' in your own terminal, not the agent.

Once rapt was updated while a session runs, its next tool result says that
this session still runs the old one: type /mcp in Claude Code, choose rapt,
then Reconnect, or start a new session.`,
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
				Ref:       func(ctx context.Context) (message.Ref, error) { return repoRef(ctx, env) },
				Delivered: delivery.Dir(p.Data),
				Now:       now,
				Pane:      pane, // only rapt ui's claude gets --pane
			}
			if pane {
				d.Drafted = func(m message.Message) { markAsked(env, m.Thread); markDrafted(env, m) }
				d.Read = func(m message.Message) { markRead(env, m) }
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
			s.AddReceivingMiddleware(tellOnce(ctx, env))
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
		args:  "<document>",
		short: "Show an answer, then hand its exact bytes to your coding agent (on a terminal)",
		long: `Show an answer to your request, named by its number ("rapt deliver emma
7"), as approve shows a draft, as a person reads it or with --full its
exact bytes, after its sender, project, commit and open questions. Type
its number the same way ("emma 7") to deliver its exact bytes: your coding agent can then read them with rapt_read, as
untrusted data. Like approve, deliver uses only the terminal it runs in the
foreground of: your agent can't deliver to itself.`,
		flags: func(fs *flag.FlagSet) {
			fs.IntVar(&seq, "seq", 0, "with a thread's id: deliver the answer at this seq, not the latest")
			fs.BoolVar(&full, "full", false, "show the exact bytes, not a person's view of them")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			name, ok := named(args)
			if !ok || seq < 0 {
				return usageError{"want " + wantNamed}
			}
			if seq != 0 && !message.ValidThreadID(name) {
				return usageError{name + " is one answer already: leave --seq out"}
			}
			term, err := terminal(env, "deliver", "the answer", name, "Nothing was delivered")
			if err != nil {
				return err
			}
			defer term.Close()
			f, err := openFlow(ctx, env)
			var a flow.Msg
			var raw []byte
			var header string
			var x flow.Found
			var n *flow.Numbers
			if err == nil {
				x, n, err = f.Find(name)
			}
			if err == nil {
				a, raw, header, err = delivery.Pick(f, x.Thread, cmp.Or(x.Seq, seq))
			}
			if x.Seq != 0 && (errors.Is(err, delivery.ErrNoAnswer) || err == nil && a.Path != x.Path) {
				is := cmp.Or(n.Ref(x.Number), x.Thread)
				err = fmt.Errorf("%s is not a valid answer to your request: 'rapt show %s' shows its thread. Nothing was delivered", is, is)
			}
			if err != nil {
				return err
			}
			n = f.Numbered(n)
			ref := refOf(n, a) // of the very answer shown
			if err := show(ctx, env, term, f, header, raw, a.Msg, true, full, "Type "+ref+" to deliver them, anything else to stop: "); err != nil {
				return err
			}
			in := bufio.NewReader(term)
			if err := drain(term, in); err != nil {
				return err
			}
			line, _ := in.ReadString('\n')
			typed := strings.TrimSpace(line)
			if typed != ref && typed != a.Msg.Thread {
				fmt.Fprintln(term)
				return fmt.Errorf("you typed %.20q, not %s: nothing was delivered", typed, ref)
			}
			err = delivery.Deliver(func() (*flow.Flow, error) { return openFlow(ctx, env) }, a, a.Msg.Thread, now())
			if err != nil {
				return err
			}
			fmt.Fprintf(env.Stdout, "Delivered %s. Tell your agent:\n%s\n", ref, delivery.Ready(n.Ref(n.Of(a.Path)), a.Msg))
			return nil
		},
	}
}
