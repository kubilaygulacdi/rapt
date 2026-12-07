package cli

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/harness"
	"github.com/kubilaygulacdi/rapt/internal/responder"
)

func responderCmd() *command {
	c := &command{name: "responder", short: "Run the read-only responder agent"}
	c.add(responderRunCmd())
	return c
}

func responderRunCmd() *command {
	var repo, request, commit string
	var budget float64
	return &command{
		name:  "run",
		short: "Answer a request file from a repo, read-only, and print the answer JSON",
		long: `Run the responder once, locally: answer the questions of a request (or
follow-up) message file from a snapshot of the repo, and print the validated
answer JSON. This is for trying the responder out; nothing is sent and no
draft is made.

The snapshot is 'git archive' of the commit, minus denied paths such as .env
files and keys, in a temp directory that is removed afterwards. Claude Code
runs on it headless, with Read, Grep and Glob only, and every permission
prompt denied. Output that does not match the answer schema fails the run.
The transcript of what the agent did goes to transcripts/ in the data
directory, and each step to the audit log.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&repo, "repo", "", "the project's local git `repo` (required)")
			fs.StringVar(&request, "request", "", "the request message `file` (required)")
			fs.StringVar(&commit, "commit", "HEAD", "the `revision` to answer from")
			fs.Float64Var(&budget, "budget", 2, "the most the run may spend, in `USD`")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			if repo == "" || request == "" {
				return usageError{"--repo and --request are required"}
			}
			p, err := config.Resolve(env.Getenv)
			if err != nil {
				return fmt.Errorf("resolve paths: %w", err)
			}
			req, err := os.ReadFile(request)
			if err != nil {
				return fmt.Errorf("read request: %w", err)
			}
			var environ []string
			if env.Environ != nil {
				environ = env.Environ()
			}
			res, err := responder.Run(ctx, responder.Opts{
				Paths: p, Harness: &harness.Claude{Env: environ}, Repo: repo, Commit: commit,
				Request: req, BudgetUSD: budget, Env: environ,
			})
			if res.RunID != "" {
				cost := "unknown"
				if res.CostUSD != nil {
					cost = fmt.Sprintf("$%.4f", *res.CostUSD)
				}
				fmt.Fprintf(env.Stderr, "run %s, cost %s, transcript %s\n", res.RunID, cost, res.Transcript)
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(env.Stdout, "%s\n", res.JSON)
			return nil
		},
	}
}
