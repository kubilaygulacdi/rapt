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

// agentReply is 'rapt reply --agent': the responder answers the message of
// thread an answer replies to, from the tip of its project's mapped branch,
// and its answer becomes my draft. Nothing is sent.
func agentReply(ctx context.Context, env Env, thread string, budget float64) error {
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return fmt.Errorf("resolve paths: %w", err)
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
		return err
	case !ok:
		return fmt.Errorf("%s is not mapped to a repo on this machine: run 'rapt register project' in it", q.To.Project)
	case l.Branch == "":
		return fmt.Errorf("%s is mapped to %s with no branch, and the agent answers only from a branch's tip: run 'rapt register project' there on the branch to answer from", q.To.Project, l.Path)
	}
	var environ []string
	if env.Environ != nil {
		environ = env.Environ()
	}
	// The snapshot and its policy are the branch tip's, resolved exactly
	// and once here: never HEAD, a tag, or a commit the request names.
	tip, err := responder.BranchTip(ctx, l.Path, l.Branch, environ)
	if err != nil {
		return fmt.Errorf("%s: %w", q.To.Project, err)
	}
	pol, err := responder.LoadPolicy(ctx, l.Path, tip, environ)
	req, rerr := message.Render(q)
	if err = errors.Join(err, rerr); err != nil {
		return err
	}
	h := env.Harness
	if h == nil {
		h = &harness.Claude{Env: environ}
	}
	fmt.Fprintf(env.Stderr, "The agent answers %s of %s from %s at %.12s, the tip of %s, for at most $%.2f. Nothing is sent.\n",
		strings.Join(qNames(q.Questions), ", "), thread, q.To.Project, pol.Commit, l.Branch, budget)
	res, err := responder.Run(ctx, responder.Opts{Paths: p, Harness: h, Repo: l.Path, Commit: pol.Commit, Request: req, Deny: pol.Deny,
		Rules: pol.Rules, BudgetUSD: budget, Env: environ, Progress: progress(env.Stderr)})
	if res.Transcript != "" {
		fmt.Fprintf(env.Stderr, "Its transcript stays on this machine: %s\n", res.Transcript)
	}
	run := flow.AgentRun{Commit: pol.Commit, TranscriptSHA256: res.TranscriptSHA256}
	if err != nil && (res.Outcome == "" || errors.Is(err, responder.ErrInvalid)) {
		return fmt.Errorf("no draft: %w", err)
	} else if err != nil {
		run.Stopped = strings.TrimPrefix(res.Outcome, "failed: ")
		fmt.Fprintf(env.Stderr, "rapt reply: %v\n", err)
	}
	harnessID, version, _ := strings.Cut(res.Harness, " ")
	run.Agent = message.Agent{Harness: harnessID, Version: version, Model: res.Model}
	for _, a := range res.Answers {
		run.Answers = append(run.Answers, flow.AgentAnswer(a))
	}
	if f, err = openFlow(ctx, env); err != nil { // sync again: the run took a while
		return err
	}
	m, err := f.AgentReply(q, run, now())
	if err != nil {
		return err
	}
	drafted(env, m)
	if run.Stopped != "" {
		return fmt.Errorf("the agent's run stopped (%s), so the draft has no answer: answer each question with 'rapt approve --edit %s', or run 'rapt reply --agent %s' again", run.Stopped, thread, thread)
	}
	if err := flow.Pending(m); err != nil {
		fmt.Fprintf(env.Stdout, "%v.\n", err)
	}
	return nil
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
