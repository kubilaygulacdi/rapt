package cli

import (
	"bufio"
	"context"
	_ "embed"
	"flag"
	"fmt"
	"io"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/poke/internal/config"
	"github.com/kubilaygulacdi/poke/internal/delivery"
	"github.com/kubilaygulacdi/poke/internal/flow"
	pokemcp "github.com/kubilaygulacdi/poke/internal/mcp"
	"github.com/kubilaygulacdi/poke/internal/message"
)

// skill is the guide 'poke --skill' prints for the requester's agent.
//
//go:embed skill.md
var skill string

func mcpCmd() *command {
	return &command{
		name:  "mcp",
		short: "Serve poke's MCP tools to your coding agent on stdin and stdout",
		long: `Serve poke's MCP tools to your coding agent on stdin and stdout:
poke_directory lists the hub, poke_draft_request and poke_draft_followup
draft a request or a follow-up on this machine, poke_status shows your
threads' states without any message's text, and poke_read reads the answers
you delivered to the agent. No tool sends, approves or delivers: you do that
with 'poke approve' and 'poke deliver', in your own terminal. 'poke --skill'
prints the agent's guide; 'poke integration install claude' registers this
server for Claude Code.`,
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			p, err := config.Resolve(env.Getenv)
			if err != nil {
				return fmt.Errorf("resolve paths: %w", err)
			}
			s := pokemcp.New(pokemcp.Deps{
				Open:      func(ctx context.Context) (*flow.Flow, error) { return openFlow(ctx, env) },
				Ref:       func(ctx context.Context) (message.Ref, error) { return repoRef(ctx, env, "") },
				Delivered: delivery.Dir(p.Data),
				Now:       now,
			})
			return s.Run(ctx, &sdk.IOTransport{Reader: io.NopCloser(env.Stdin), Writer: nopCloser{env.Stdout}})
		},
	}
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

func deliverCmd() *command {
	var seq int
	return &command{
		name:  "deliver",
		args:  "<thread>",
		short: "Show an answer's exact bytes, then hand them to your coding agent (on a terminal)",
		long: `Show the exact bytes of an answer to your request (by default the latest),
as approve shows a draft, after its sender, project, commit and open
questions. Type the thread id to deliver them: your coding agent can then
read them with poke_read, as untrusted data. Like approve, deliver uses only
the terminal it runs in the foreground of: your agent can't deliver to itself.`,
		flags: func(fs *flag.FlagSet) { fs.IntVar(&seq, "seq", 0, "deliver the answer at this seq instead") },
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
			if err := show(ctx, env, term, header, raw, "Type "+thread+" to deliver them, anything else to stop: "); err != nil {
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
			fmt.Fprintf(env.Stdout, "Delivered seq %d of %s. Tell your agent:\npoke: answer for %s from %s is ready — call poke_read(\"%s\")\n", a.Msg.Seq, thread, thread, a.Msg.From, thread)
			return nil
		},
	}
}
