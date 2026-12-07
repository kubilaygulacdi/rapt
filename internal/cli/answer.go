package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/harness"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/responder"
)

// defaultBudget is what one 'rapt reply --agent' run may spend, in USD.
const defaultBudget = 0.50

// agentReply is 'rapt reply --agent': research, with its lines on stderr.
func agentReply(ctx context.Context, env Env, thread string, budget float64) error {
	r, err := research(ctx, env, thread, budget, func(s string) { fmt.Fprintln(env.Stderr, s) }, progress(env.Stderr))
	if r.runErr != nil {
		fmt.Fprintf(env.Stderr, "rapt reply: %v\n", r.runErr)
	}
	if err != nil {
		return err
	}
	drafted(env, r.draft)
	if r.stopped != "" {
		return fmt.Errorf("the agent's run stopped (%s), so the draft has no answer: answer each question with 'rapt approve --edit %s', or run 'rapt reply --agent %s' again", r.stopped, thread, thread)
	}
	if err := flow.Pending(r.draft); err != nil {
		fmt.Fprintf(env.Stdout, "%v.\n", err)
	}
	return nil
}

// researched is what a research run did: the draft it saved and, if the
// agent's run stopped short of an answer, why in fixed words (stopped) and
// the responder's error. Such a draft has no answer.
type researched struct {
	draft   message.Message
	stopped string
	runErr  error
}

// research is the pipeline of 'rapt reply --agent', which r in the inbox
// runs too: the responder answers the message of thread an answer replies
// to, from the tip of its project's mapped branch, and its answer becomes
// my draft. Nothing is sent. It writes nothing on env's streams: its own
// lines go to note and the agent's events to event, on its goroutine.
// Cancelling ctx stops the agent, and the hub's sync after the run then
// fails too: no draft.
func research(ctx context.Context, env Env, thread string, budget float64, note func(string), event func(harness.Event)) (researched, error) {
	var r researched
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return r, fmt.Errorf("resolve paths: %w", err)
	}
	f, err := openFlow(ctx, env)
	var q message.Message
	if err == nil {
		q, err = f.Asked(thread)
	}
	var projects map[string]responder.LocalProject
	if err == nil {
		projects, err = responder.LoadProjects(p)
	}
	l, ok := projects[q.To.Project]
	switch {
	case err != nil:
		return r, err
	case !ok:
		return r, fmt.Errorf("%s is not mapped to a repo on this machine: run 'rapt register project' in it", q.To.Project)
	case l.Branch == "":
		return r, fmt.Errorf("%s is mapped to %s with no branch, and the agent answers only from a branch's tip: run 'rapt register project' there on the branch to answer from", q.To.Project, l.Path)
	}
	var environ []string
	if env.Environ != nil {
		environ = env.Environ()
	}
	// The snapshot and its policy are the branch tip's, resolved exactly
	// and once here: never HEAD, a tag, or a commit the request names. The
	// snapshot also takes what the folder holds while it is on the branch.
	tip, err := responder.BranchTip(ctx, l.Path, l.Branch, environ)
	if err != nil {
		return r, fmt.Errorf("%s: %w", q.To.Project, err)
	}
	pol, err := responder.LoadPolicy(ctx, l.Path, tip, environ)
	req, rerr := message.Render(q)
	earlier, eerr := f.Earlier(thread)
	if err = errors.Join(err, rerr, eerr); err != nil {
		return r, err
	}
	h := env.Harness
	if h == nil {
		h = &harness.Claude{Env: environ}
	}
	from := "with what its folder holds over it"
	if on, where := responder.OnBranch(ctx, l.Path, l.Branch, environ); !on {
		from = "only its committed files: " + l.Path + " is on " + where
	}
	note(fmt.Sprintf("The agent answers %s of %s from %s at %.12s, the tip of %s, %s, for at most $%.2f. Nothing is sent.",
		strings.Join(qNames(q.Questions), ", "), thread, q.To.Project, pol.Commit, l.Branch, from, budget))
	res, err := responder.Run(ctx, responder.Opts{Paths: p, Harness: h, Repo: l.Path, Commit: pol.Commit, Branch: l.Branch, Request: req, Deny: pol.Deny,
		Include: pol.Include, Rules: pol.Rules, Earlier: earlier, BudgetUSD: budget, Env: environ, Progress: event})
	if res.Transcript != "" {
		note("Its transcript stays on this machine: " + res.Transcript)
	}
	run := flow.AgentRun{Commit: pol.Commit, TranscriptSHA256: res.TranscriptSHA256}
	if err != nil && (res.Outcome == "" || errors.Is(err, responder.ErrInvalid)) {
		return r, fmt.Errorf("no draft: %w", err)
	} else if err != nil {
		run.Stopped = strings.TrimPrefix(res.Outcome, "failed: ")
		r.stopped, r.runErr = run.Stopped, err
	}
	harnessID, version, _ := strings.Cut(res.Harness, " ")
	run.Agent = message.Agent{Harness: harnessID, Version: version, Model: res.Model}
	for _, a := range res.Answers {
		run.Answers = append(run.Answers, flow.AgentAnswer(a))
	}
	if f, err = openFlow(ctx, env); err != nil { // sync again: the run took a while
		return r, err
	}
	r.draft, err = f.AgentReply(q, run, now())
	return r, err
}

// progress shows what the agent does, one line per event, on w. The text
// is the agent's, so it goes through flow.Printable.
func progress(w io.Writer) func(harness.Event) {
	return func(ev harness.Event) {
		var s string
		switch ev.Kind {
		case harness.Init:
			s = "started, model " + ev.Model
		case harness.Tool:
			s = strings.Join(strings.Fields(strings.Join([]string{ev.Tool, ev.Pattern, ev.Glob, ev.Path}, " ")), " ")
		case harness.Result:
			s = fmt.Sprintf("finished: %s after %d turns, $%.4f", ev.Status, ev.Turns, ev.CostUSD)
		default:
			return
		}
		fmt.Fprintf(w, "  agent: %.200s\n", flow.Printable(s))
	}
}

func qNames(qs []int) []string {
	s := make([]string, len(qs))
	for i, q := range qs {
		s[i] = fmt.Sprint("Q", q)
	}
	return s
}
