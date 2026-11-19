package cli

import (
	"context"
	"fmt"

	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

func knownCmd() *command {
	return &command{
		name:  "known",
		args:  "<project> [<topic>]",
		short: "Show what a project already answered you, one line per question",
		long: `Show what a project already answered you: each answer delivered to your
agent from your threads to it, newest first, one line per question: the
thread's title, the answer's age, the question in short and the answer's
first sentence. With a topic word, only the questions and answers that hold
it, or whose thread's title does. Your agent reads the same with rapt_known.`,
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) < 1 || len(args) > 2 || !message.ValidSlug(args[0]) {
				return usageError{"want a <project> slug, and at most one <topic> word"}
			}
			topic := ""
			if len(args) == 2 {
				topic = args[1]
			}
			f, err := openFlow(ctx, env)
			var all []delivery.Learned
			var stale int
			if err == nil {
				all, stale, err = delivery.Known(f, delivery.Dir(f.Data), args[0], topic)
			}
			if err != nil {
				return err
			}
			if len(all) == 0 {
				fmt.Fprintf(env.Stdout, "Nothing from %s has been delivered to you yet.\n", args[0])
			}
			for _, l := range all {
				for _, it := range l.Items {
					fmt.Fprintln(env.Stdout, it.Line(l.Title, flow.Age(now().Sub(l.Answered)), l.From))
				}
			}
			if stale > 0 {
				fmt.Fprintf(env.Stdout, "%d delivered answer(s) not shown: no longer valid on the hub as delivered.\n", stale)
			}
			return nil
		},
	}
}
