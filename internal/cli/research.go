package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/drafts"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/harness"
	raptmcp "github.com/kubilaygulacdi/rapt/internal/mcp"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/responder"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// incoming is rapt_request's request: the message of thread an answer of
// mine would reply to (flow.Asked: I own its project), only if that project
// is the one mapped to the repo the agent works in, with the tip of its
// mapped branch and the policy there, as research reads them.
func incoming(ctx context.Context, env Env, thread string) (raptmcp.Incoming, *flow.Flow, responder.LocalProject, error) {
	var in raptmcp.Incoming
	var l responder.LocalProject
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return in, nil, l, fmt.Errorf("resolve paths: %w", err)
	}
	ref, err := repoRef(ctx, env, "")
	if err == nil && ref.Project == "" {
		err = errors.New("the repository you work in is not a project registered on this machine, so it has no incoming requests")
	}
	var f *flow.Flow
	if err == nil {
		f, err = openFlow(ctx, env)
	}
	if err == nil {
		in.Msg, err = f.Asked(thread)
	}
	if err == nil && in.Msg.To.Project != ref.Project {
		err = fmt.Errorf("thread %s asks %s, not %s, the project of the repository you work in", thread, in.Msg.To.Project, ref.Project)
	}
	var projects map[string]responder.LocalProject
	if err == nil {
		projects, err = responder.LoadProjects(p)
	}
	if l = projects[ref.Project]; err == nil && l.Branch == "" {
		err = fmt.Errorf("%s is mapped to %s with no branch, and rapt answers only from a branch's tip: run 'rapt register project' there on the branch to answer from", ref.Project, l.Path)
	}
	var environ []string
	if env.Environ != nil {
		environ = env.Environ()
	}
	if err == nil {
		in.Commit, err = responder.BranchTip(ctx, l.Path, l.Branch, environ)
	}
	var pol responder.Policy
	if err == nil {
		pol, err = responder.LoadPolicy(ctx, l.Path, in.Commit, environ)
	}
	if err != nil {
		return in, nil, l, err
	}
	if in.Earlier, err = f.Earlier(thread); err != nil {
		return in, nil, l, err
	}
	in.Branch, in.Rules, in.Deny = l.Branch, pol.Rules, slices.Concat(responder.DefaultDeny, pol.Deny)
	return in, f, l, nil
}

// draftAnswer is rapt_draft_answer's save: answers to thread's request
// (incoming) checked as the responder checks its own agent's, against a
// snapshot of the branch tip without the denied paths (responder.Validate),
// then saved as my draft answer the way research saves one
// (flow.AgentReply). Sources may name files by their path in the repo.
// Nothing is sent. The draft names no agent: the hub ties that to a
// transcript of the run, which rapt does not hold for a session's.
func draftAnswer(ctx context.Context, env Env, thread string, answers []flow.AgentAnswer) (message.Message, error) {
	in, f, l, err := incoming(ctx, env, thread)
	if err != nil {
		return message.Message{}, err
	}
	p, _ := config.Resolve(env.Getenv) // incoming resolved them
	// One draft at a time: two calls at once must not both find none.
	unlock, err := lockFile(filepath.Join(p.Data, "research.lock"))
	if err != nil {
		return message.Message{}, err
	}
	defer unlock()
	if waits, err := draftWaiting(ctx, env, thread); err != nil || waits {
		return message.Message{}, cmp.Or(err, fmt.Errorf("a draft answer to %s already waits in rapt for your human: it is not replaced, and no second one is made", thread))
	}
	out := make([]responder.Answer, len(answers))
	for i, a := range answers {
		out[i] = responder.Answer{ID: a.ID, Status: a.Status, Answer: a.Answer, Sources: []string{}, Detail: a.Detail}
		for _, s := range a.Sources {
			out[i].Sources = append(out[i].Sources, harness.TrimDir(runtime.GOOS, l.Path, s))
		}
	}
	b, _ := json.Marshal(map[string][]responder.Answer{"answers": out})
	var environ []string
	if env.Environ != nil {
		environ = env.Environ()
	}
	checked, err := responder.Validate(ctx, responder.Opts{Paths: p, Repo: l.Path, Commit: in.Commit, Deny: in.Deny, Env: environ}, b, in.Msg.Questions)
	if err != nil {
		return message.Message{}, fmt.Errorf("the answers failed rapt's checks: %w", err)
	}
	run := flow.AgentRun{Commit: in.Commit}
	for _, a := range checked {
		run.Answers = append(run.Answers, flow.AgentAnswer(a))
	}
	return f.AgentReply(in.Msg, run, now())
}

// draftWaiting reports whether a draft answer of mine waits in thread, in
// my drafts on this machine.
func draftWaiting(_ context.Context, env Env, thread string) (bool, error) {
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return false, fmt.Errorf("resolve paths: %w", err)
	}
	ds, err := drafts.New(drafts.Dir(p), nil).List()
	return slices.ContainsFunc(ds, func(d message.Message) bool { return d.Thread == thread && d.Kind == message.KindAnswer }), err
}

// draftDeleted is the message id of the last draft of mine deleted in
// thread, by the audit log: sent (Approve deletes it) or discarded.
func draftDeleted(p config.Paths, thread string) (string, error) {
	es, err := audit.New(audit.Path(p)).Read()
	id := ""
	for _, e := range es {
		if e.Event == audit.DraftDeleted && e.Thread == thread {
			id = e.MsgID
		}
	}
	return id, err
}

// lockFile waits for, and takes, a flock on the file at name, made 0600 in
// a 0700 directory if need be; unlock lets go of it.
func lockFile(name string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return nil, fmt.Errorf("lock %s: %w", name, err)
	}
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|safefs.NoFollow, 0o600)
	if err == nil {
		if err = safefs.Lock(f, safefs.LockEx); err != nil {
			f.Close()
		}
	}
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", name, err)
	}
	return func() { f.Close() }, nil
}
