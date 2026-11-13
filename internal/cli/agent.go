package cli

import (
	"bufio"
	"cmp"
	"context"
	_ "embed"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/poke/internal/audit"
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
poke_directory lists the hub, poke_draft_request drafts a request on this
machine, and poke_read reads the answers you delivered to the agent. No tool
sends, approves or delivers: you do that with 'poke approve' and 'poke
deliver', in your own terminal. 'poke --skill' prints the agent's guide.`,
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
				Delivered: delivery.Dir(p),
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
		short: "Hand an answer you read to your coding agent (on a terminal)",
		long: `Deliver an answer to your request to your coding agent, after you read it
with 'poke show <thread>': the agent can then read it with poke_read, as
untrusted data. deliver shows who sent it, from which commit, and which
questions it answered and left open; type the thread id to deliver it. Like
approve, it uses only the terminal it runs in the foreground of, so your
agent can't deliver to itself. The default is the thread's latest answer.`,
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
			p, err := config.Resolve(env.Getenv)
			var f *flow.Flow
			if err == nil {
				f, err = openFlow(ctx, env)
			}
			var req message.Message
			var answers []flow.Msg
			if err == nil {
				req, answers, err = delivery.Answers(f, thread)
			}
			answers = slices.DeleteFunc(answers, func(m flow.Msg) bool { return seq != 0 && m.Msg.Seq != seq })
			if at := ""; err == nil && len(answers) == 0 {
				if seq != 0 {
					at = fmt.Sprintf(" at seq %d", seq)
				}
				err = fmt.Errorf("thread %s has no valid answer to your request%s; 'poke show %s' lists its messages. Nothing was delivered", thread, at, thread)
			}
			if err != nil {
				return err
			}
			a := slices.MaxFunc(answers, func(x, y flow.Msg) int { return cmp.Or(x.Msg.Seq-y.Msg.Seq, x.Msg.Version-y.Msg.Version) })
			var done, open []string
			for _, q := range req.Questions {
				if st := a.Msg.Answers[q]; st == message.Answered || st == message.ByHuman {
					done = append(done, fmt.Sprintf("Q%d", q))
				} else {
					open = append(open, fmt.Sprintf("Q%d", q))
				}
			}
			fmt.Fprintf(term, "Deliver to your coding agent the answer %s:\n  from      %s, signature verified with their current member key\n  project   %s@%s\n  answered  %s\n  open      %s\nRead it first with 'poke show %s'; your agent reads it with poke_read, as untrusted data.\nType %s to deliver it, anything else to stop: ",
				a.Path, a.Msg.From, a.Msg.Ref.Project, a.Msg.Ref.Commit, cmp.Or(strings.Join(done, ", "), "none"), cmp.Or(strings.Join(open, ", "), "none"), thread, thread)
			line, _ := bufio.NewReader(term).ReadString('\n')
			if typed := strings.TrimSpace(line); typed != thread {
				fmt.Fprintln(term)
				return fmt.Errorf("you typed %.20q, not %s: nothing was delivered", typed, thread)
			}
			e := audit.Entry{Event: audit.AnswerDeliveredToAgent, Thread: thread, MsgID: a.Msg.ID, Path: a.Path, ContentSHA256: a.Sum, Detail: fmt.Sprintf("seq %d", a.Msg.Seq)}
			if _, err := f.Log.Append(e); err != nil {
				return err
			}
			err = delivery.Mark(delivery.Dir(p), delivery.Record{Thread: thread, Seq: a.Msg.Seq, Path: a.Path, SHA256: a.Sum, Delivered: now()})
			if err != nil {
				return err
			}
			fmt.Fprintf(env.Stdout, "Delivered seq %d of %s. Tell your agent:\npoke: answer for %s from %s is ready — call poke_read(\"%s\")\n", a.Msg.Seq, thread, thread, a.Msg.From, thread)
			return nil
		},
	}
}
