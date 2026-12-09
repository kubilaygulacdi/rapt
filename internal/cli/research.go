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
	"strconv"
	"strings"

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

// researchFlow is openFlow, its error framed as data (mcp.FrameHubError):
// syncing the hub can fill it with what a pusher or the hub's git server
// wrote, and the research tools hand it to an agent.
func researchFlow(ctx context.Context, env Env) (*flow.Flow, error) {
	f, err := openFlow(ctx, env)
	return f, raptmcp.FrameHubError(err)
}

// incoming is rapt_request's request: the message of thread an answer of
// mine would reply to (flow.Asked: I own its project), or, for a correction
// the person asked for that still holds (correctionFor), the message the
// answer it corrects replied to, with the correction; only if that project
// is the one mapped to the repo the agent works in, with the tip of its
// mapped branch and the policy there, and whether its folder is on that
// branch, as research reads them.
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
		f, err = researchFlow(ctx, env)
	}
	if err == nil {
		if c, ok := correctionFor(f, thread); ok {
			in.Msg, in.Correct = c.Asked, &c
		} else {
			in.Msg, err = f.Asked(thread)
			err = raptmcp.FrameHubError(err) // it reads the hub
		}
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
		return in, nil, l, raptmcp.FrameHubError(err)
	}
	in.Branch, in.Rules, in.Deny, in.Include = l.Branch, pol.Rules, slices.Concat(responder.DefaultDeny, pol.Deny), pol.Include
	in.Folder, in.Where = responder.OnBranch(ctx, l.Path, l.Branch, environ)
	return in, f, l, nil
}

// draftAnswer is rapt_draft_answer's save: answers to thread's request
// (incoming) checked as the responder checks its own agent's, against a
// snapshot of the branch tip, with the folder over it while it is on the
// branch, without the denied paths (responder.Validate),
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
	qs := in.Msg.Questions
	if in.Correct != nil {
		qs = in.Correct.Qs
	}
	checked, err := responder.Validate(ctx, responder.Opts{Paths: p, Repo: l.Path, Commit: in.Commit, Branch: in.Branch, Deny: in.Deny, Include: in.Include, Env: environ}, b, qs)
	if err != nil {
		return message.Message{}, fmt.Errorf("the answers failed rapt's checks: %w", err)
	}
	run := flow.AgentRun{Commit: in.Commit}
	for _, a := range checked {
		run.Answers = append(run.Answers, flow.AgentAnswer(a))
	}
	if in.Correct != nil {
		return f.AgentCorrect(*in.Correct, run, now())
	}
	return f.AgentReply(in.Msg, run, now())
}

// correctionFile keeps, on this machine only, the correction the person
// last asked for in thread (rapt_correct), until a correction of that
// answer is on the hub.
func correctionFile(f *flow.Flow, thread string) string {
	return filepath.Join(f.Data, "corrections", thread+".json")
}

// kept is a correction as correctionFile keeps it.
type kept struct {
	Of  string `json:"of"` // the message id of the answer it corrects
	Seq int    `json:"seq"`
	Qs  []int  `json:"qs"`
	Why string `json:"why"`
}

// correctionFor is the correction kept for thread, if it still holds on
// the hub (flow.Flow.Correcting): the answer it corrects is still the one
// to correct, and nothing waits for an answer.
func correctionFor(f *flow.Flow, thread string) (flow.Correction, bool) {
	var k kept
	b, err := os.ReadFile(correctionFile(f, thread))
	if err != nil || json.Unmarshal(b, &k) != nil {
		return flow.Correction{}, false
	}
	c, err := f.Correcting(thread, k.Seq, k.Qs, k.Why)
	return c, err == nil && c.Of.ID == k.Of
}

// planCorrection is rapt_correct's check: a correction of the answer at
// seq of thread (0: its latest), of qs (none: every question it
// answered), with why, the person's reason (flow.Flow.Correcting), in the
// project of the repo the agent works in, with no draft answer of mine
// waiting there; it keeps it (correctionFile) for incoming. It sends
// nothing.
func planCorrection(ctx context.Context, env Env, thread string, seq int, qs []int, why string) (flow.Correction, error) {
	ref, err := repoRef(ctx, env, "")
	if err == nil && ref.Project == "" {
		err = errors.New("the repository you work in is not a project registered on this machine, so it has no answers to correct")
	}
	var f *flow.Flow
	if err == nil {
		f, err = researchFlow(ctx, env)
	}
	var c flow.Correction
	if err == nil {
		c, err = f.Correcting(thread, seq, qs, why)
		err = raptmcp.FrameHubError(err) // it reads the hub
	}
	if err == nil && c.Asked.To.Project != ref.Project {
		err = fmt.Errorf("no correction can be made: thread %s asks %s, not %s, the project of the repository you work in", thread, c.Asked.To.Project, ref.Project)
	}
	if err != nil {
		return c, err
	}
	if waits, err := draftWaiting(ctx, env, thread); err != nil || waits {
		return c, cmp.Or(err, fmt.Errorf("no correction can be made: a draft answer to %s already waits in rapt for your human: they send or discard it first", thread))
	}
	b, _ := json.Marshal(kept{Of: c.Of.ID, Seq: c.Of.Seq, Qs: c.Qs, Why: c.Why})
	name := correctionFile(f, thread)
	err = os.MkdirAll(filepath.Dir(name), 0o700)
	if err == nil {
		err = os.WriteFile(name+".new", b, 0o600)
	}
	if err == nil {
		err = os.Rename(name+".new", name)
	}
	if err != nil {
		return c, fmt.Errorf("keep the correction: %w", err)
	}
	return c, nil
}

// myDraft is my draft answer in thread, in f's drafts.
func myDraft(f *flow.Flow, thread string) (message.Message, error) {
	ds, err := f.Drafts.List()
	if err != nil {
		return message.Message{}, err
	}
	for _, d := range ds {
		if d.Thread == thread && d.Kind == message.KindAnswer {
			return d, nil
		}
	}
	return message.Message{}, fmt.Errorf("no draft answer to %s waits in rapt", thread)
}

// draftLeft is each answer of my draft answer in thread a person could
// still write, with the asker's question.
func draftLeft(ctx context.Context, env Env, thread string) ([]raptmcp.Left, error) {
	f, err := researchFlow(ctx, env)
	if err != nil {
		return nil, err
	}
	m, err := myDraft(f, thread)
	if err != nil {
		return nil, err
	}
	_, asked := f.About(m)
	qs, _ := flow.Asks(asked, m)
	must := flow.Needs(m)
	ps := loadProposals(f, m)
	var left []raptmcp.Left
	for _, n := range unsettled(f, m) {
		l := raptmcp.Left{N: n, Question: qs[n], NotFound: !slices.Contains(must, n)}
		if p, ok := ps.Qs[n]; ok {
			if p.Status == "answered" {
				l.Proposal = flow.Printable(flow.Block(p.answer(n), p.Commit))
			} else {
				l.NoProposal = true
			}
		} else if slices.Contains(ps.Asked, n) {
			l.ProposalAsked = true
		}
		left = append(left, l)
	}
	return left, nil
}

// settledFile keeps, on this machine only, the questions of my draft
// answer in thread the agent found nothing for and the person said they
// don't know either: answered, as far as they go. It holds for that draft
// alone: a draft discarded, sent or made again (each a new message id)
// leaves it void.
func settledFile(f *flow.Flow, thread string) string {
	return filepath.Join(f.Data, "settled", thread+".json")
}

type settled struct {
	Draft string `json:"draft"` // the draft's message id
	Qs    []int  `json:"qs"`
}

// unsettled is flow.Unanswered of m, my draft answer, less what the person
// settled (settledFile) in it.
func unsettled(f *flow.Flow, m message.Message) []int {
	var s settled
	if b, err := os.ReadFile(settledFile(f, m.Thread)); err == nil && json.Unmarshal(b, &s) == nil && s.Draft == m.ID {
		return slices.DeleteFunc(flow.Unanswered(m), func(n int) bool { return slices.Contains(s.Qs, n) })
	}
	return flow.Unanswered(m)
}

// settle records n of m, my draft answer, as settled.
func settle(f *flow.Flow, m message.Message, n int) error {
	var s settled
	name := settledFile(f, m.Thread)
	if b, err := os.ReadFile(name); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	if s.Draft != m.ID {
		s = settled{Draft: m.ID}
	}
	s.Qs = append(s.Qs, n)
	b, _ := json.Marshal(s)
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return fmt.Errorf("record Q%d as settled: %w", n, err)
	}
	if err := os.WriteFile(name+".new", b, 0o600); err != nil {
		return fmt.Errorf("record Q%d as settled: %w", n, err)
	}
	return os.Rename(name+".new", name)
}

// answerLeft writes text, the person's answer as they typed it, or that
// they don't know, as answer n of my draft answer in thread, as 'rapt
// approve --edit' would (flow.Fill), under the thread's approve lock,
// refusing the agent's note as an answer; it returns the draft and what
// is still left in it. A question the agent found nothing for stays as it
// is when they don't know. With draft, the message id of the draft rapt's
// dialog showed, and answers, the message it answered, it writes only in
// that draft, still answering that message.
func answerLeft(ctx context.Context, env Env, thread string, n int, text string, dontKnow bool, draft, answers string) (message.Message, []int, error) {
	f, err := researchFlow(ctx, env)
	if err != nil {
		return message.Message{}, nil, err
	}
	unlock, err := f.Lock(thread)
	if err != nil {
		return message.Message{}, nil, err
	}
	defer unlock()
	m, err := myDraft(f, thread)
	if err != nil {
		return m, nil, err
	}
	if draft != "" && (m.ID != draft || m.InReplyTo != answers) {
		return m, nil, fmt.Errorf("the draft answer to %s changed after rapt's dialog opened", thread)
	}
	if !slices.Contains(unsettled(f, m), n) {
		return m, nil, fmt.Errorf("Q%d is not left to your human in the draft answer to %s", n, thread)
	}
	h := flow.Human{Text: flow.Typed(text), DontKnow: dontKnow}
	if dontKnow {
		h.Text = ""
	}
	if !dontKnow || slices.Contains(flow.Needs(m), n) {
		e := m
		e.Body = flow.Fill(m.Body, map[int]flow.Human{n: h})
		if err := f.NoteIn(e); err != nil {
			return m, nil, err
		}
		// Answered otherwise, its proposal goes: before the draft changes,
		// so a failure here leaves the draft as it was, and nothing written
		// is the truth.
		if qs := proposalsOf(f, m); len(qs) > 0 {
			delete(qs, n)
			if err := keepProposals(f, m, qs); err != nil {
				return m, nil, err
			}
		}
		b, err := message.Render(e)
		if err == nil {
			m, err = f.Edit(m, b)
		}
		if err != nil {
			return m, nil, err
		}
	}
	if dontKnow { // not found by the agent, nor by them: asked no more
		if err := settle(f, m, n); err != nil {
			return m, nil, err
		}
	}
	return m, unsettled(f, m), nil
}

// checkOne checks a, the research subagent's answer to one question of
// thread's request (incoming), as draftAnswer checks a whole run, holding
// research.lock until done is called, which it does itself on an error.
func checkOne(ctx context.Context, env Env, thread string, a flow.AgentAnswer) (in raptmcp.Incoming, f *flow.Flow, n int, checked flow.AgentAnswer, done func(), err error) {
	in, f, l, err := incoming(ctx, env, thread)
	if err != nil {
		return in, nil, 0, checked, nil, err
	}
	if n, err = strconv.Atoi(strings.TrimPrefix(a.ID, "Q")); err != nil {
		return in, nil, 0, checked, nil, fmt.Errorf("%.10q is not a question like Q3", a.ID)
	}
	p, _ := config.Resolve(env.Getenv) // incoming resolved them
	done, err = lockFile(filepath.Join(p.Data, "research.lock"))
	if err != nil {
		return in, nil, 0, checked, nil, err
	}
	out := []responder.Answer{{ID: a.ID, Status: a.Status, Answer: a.Answer, Sources: []string{}, Detail: a.Detail}}
	for _, s := range a.Sources {
		out[0].Sources = append(out[0].Sources, harness.TrimDir(runtime.GOOS, l.Path, s))
	}
	b, _ := json.Marshal(map[string][]responder.Answer{"answers": out})
	var environ []string
	if env.Environ != nil {
		environ = env.Environ()
	}
	all, err := responder.Validate(ctx, responder.Opts{Paths: p, Repo: l.Path, Commit: in.Commit, Branch: in.Branch, Deny: in.Deny, Include: in.Include, Env: environ}, b, []int{n})
	if err != nil {
		done()
		return in, nil, 0, checked, nil, fmt.Errorf("the answer failed rapt's checks: %w", err)
	}
	return in, f, n, flow.AgentAnswer(all[0]), done, nil
}

// recheckAnswer puts a, the research subagent's new run on one question
// left to the person, in my draft answer in thread, checked as
// draftAnswer checks a whole run, under the thread's approve lock.
func recheckAnswer(ctx context.Context, env Env, thread string, a flow.AgentAnswer) (message.Message, error) {
	in, f, n, checked, done, err := checkOne(ctx, env, thread, a)
	if err != nil {
		return message.Message{}, err
	}
	defer done()
	unlock, err := f.Lock(thread)
	if err != nil {
		return message.Message{}, err
	}
	defer unlock()
	m, err := myDraft(f, thread)
	if err == nil && m.InReplyTo != in.Msg.ID {
		err = fmt.Errorf("thread %s changed: the draft answers a message that is no longer the one to answer", thread)
	}
	if err == nil && !slices.Contains(unsettled(f, m), n) { // the person said they don't know: theirs to send so
		err = fmt.Errorf("Q%d is not left to your human in the draft answer to %s", n, thread)
	}
	if err != nil {
		return m, err
	}
	return f.Recheck(m, in.Msg, in.Commit, checked)
}

// Most a proposal may be, as flow.Block renders it: the person reads all
// of it before choosing to send it.
const (
	proposalLines = 40
	proposalBytes = 4096
)

// proposalsFile keeps, on this machine only, what the research subagent
// proposed for questions left to the person ([needs_human], or
// [not_found]: how this side could provide it) in my draft answer in
// thread: nothing goes into the draft until the person
// chooses to send a proposal as their answer (useProposal). It holds for
// that draft alone, as settledFile does.
func proposalsFile(f *flow.Flow, thread string) string {
	return filepath.Join(f.Data, "proposals", thread+".json")
}

// proposal is the agent's proposal for one question, checked as its
// answers are, at Commit: Status answered, or not_found when it found
// nothing to propose.
type proposal struct {
	Commit  string   `json:"commit"`
	Status  string   `json:"status"`
	Answer  string   `json:"answer"`
	Sources []string `json:"sources"`
	Detail  string   `json:"detail,omitempty"`
}

func (p proposal) answer(n int) flow.AgentAnswer {
	return flow.AgentAnswer{ID: fmt.Sprint("Q", n), Status: p.Status, Answer: p.Answer, Sources: p.Sources, Detail: p.Detail}
}

type proposals struct {
	Draft string           `json:"draft"` // the draft's message id
	Qs    map[int]proposal `json:"qs"`
	// Asked are the questions the person let their agent propose for
	// (askProposal): each is asked once, whether a proposal came or not.
	Asked []int `json:"asked,omitempty"`
}

// loadProposals is what is kept for m, my draft answer: nothing, for
// Draft m.ID, if the file holds another draft's or can't be read.
func loadProposals(f *flow.Flow, m message.Message) proposals {
	var ps proposals
	if b, err := os.ReadFile(proposalsFile(f, m.Thread)); err != nil || json.Unmarshal(b, &ps) != nil || ps.Draft != m.ID {
		ps = proposals{}
	}
	ps.Draft = m.ID
	if ps.Qs == nil {
		ps.Qs = map[int]proposal{}
	}
	return ps
}

// proposalsOf are the proposals kept for m, my draft answer, by question.
func proposalsOf(f *flow.Flow, m message.Message) map[int]proposal {
	return loadProposals(f, m).Qs
}

// keepProposals makes qs the proposals kept for m, my draft answer,
// keeping what was asked.
func keepProposals(f *flow.Flow, m message.Message, qs map[int]proposal) error {
	ps := loadProposals(f, m)
	ps.Qs = qs
	return writeProposals(f, m, ps)
}

func writeProposals(f *flow.Flow, m message.Message, ps proposals) error {
	name := proposalsFile(f, m.Thread)
	b, _ := json.Marshal(ps)
	err := os.MkdirAll(filepath.Dir(name), 0o700)
	if err == nil {
		err = os.WriteFile(name+".new", b, 0o600)
	}
	if err == nil {
		err = os.Rename(name+".new", name)
	}
	if err != nil {
		return fmt.Errorf("keep your agent's proposal: %w", err)
	}
	return nil
}

// askProposal records, under the thread's approve lock, that the person
// let their agent propose for question n left to them in my draft answer
// in thread, refusing a second time: asked once, a question whose
// proposal never came is the person's to type, never a loop back to the
// agent. It writes nothing in the draft.
func askProposal(ctx context.Context, env Env, thread string, n int) error {
	f, err := researchFlow(ctx, env)
	if err != nil {
		return err
	}
	unlock, err := f.Lock(thread)
	if err != nil {
		return err
	}
	defer unlock()
	m, err := myDraft(f, thread)
	if err != nil {
		return err
	}
	if !leftTo(f, m, n) {
		return fmt.Errorf("Q%d is not left to your human in the draft answer to %s", n, thread)
	}
	ps := loadProposals(f, m)
	if _, ok := ps.Qs[n]; ok || slices.Contains(ps.Asked, n) {
		return fmt.Errorf("your agent was already asked to propose for Q%d: it is asked once", n)
	}
	ps.Asked = append(ps.Asked, n)
	if err := writeProposals(f, m, ps); err != nil {
		return fmt.Errorf("record that your agent was asked to propose for Q%d: %w", n, err)
	}
	return nil
}

// leftTo is whether n is left to the person in m, my draft answer: one
// only they could answer, or one the agent found not in the code, not
// settled.
func leftTo(f *flow.Flow, m message.Message, n int) bool {
	return slices.Contains(unsettled(f, m), n)
}

// saveProposal keeps a, the research subagent's proposal for one question
// left to the person in my draft answer in thread, checked as
// draftAnswer checks a whole run and labeled flow.ProposalLabel, or, with
// status not_found, that it found nothing to propose. It writes nothing
// in the draft and refuses a proposal the person couldn't read whole, or
// one that holds the agent's note to them.
func saveProposal(ctx context.Context, env Env, thread string, a flow.AgentAnswer) error {
	if a.Status != "answered" && a.Status != "not_found" {
		return fmt.Errorf("a proposal's status is answered, or not_found if the repository gives you nothing to propose from, not %.20q", a.Status)
	}
	in, f, n, checked, done, err := checkOne(ctx, env, thread, a)
	if err != nil {
		return err
	}
	defer done()
	unlock, err := f.Lock(thread)
	if err != nil {
		return err
	}
	defer unlock()
	m, err := myDraft(f, thread)
	if err == nil && m.InReplyTo != in.Msg.ID {
		err = fmt.Errorf("thread %s changed: the draft answers a message that is no longer the one to answer", thread)
	}
	if err == nil && !leftTo(f, m, n) {
		err = fmt.Errorf("Q%d is not left to your human in the draft answer to %s", n, thread)
	}
	if err != nil {
		return err
	}
	if checked.Status == "answered" {
		checked = flow.Proposal(checked)
		block := flow.Block(checked, in.Commit)
		if lines := strings.Count(block, "\n"); lines > proposalLines || len(block) > proposalBytes {
			return fmt.Errorf("the proposal is %d lines and %d bytes as rapt renders it, more than %d lines or %d bytes: your human reads all of it before it goes; make it shorter", lines, len(block), proposalLines, proposalBytes)
		}
		if err := f.NoteIn(message.Message{Kind: message.KindAnswer, Thread: thread, InReplyTo: m.InReplyTo, Body: block}); err != nil {
			return fmt.Errorf("the proposal holds your note to your human, which never goes out: write the proposal itself")
		}
	}
	qs := proposalsOf(f, m)
	qs[n] = proposal{Commit: in.Commit, Status: checked.Status, Answer: checked.Answer, Sources: checked.Sources, Detail: checked.Detail}
	return keepProposals(f, m, qs)
}

// useProposal writes the agent's proposal kept for question n of my draft
// answer in thread as that answer, as it was kept and shown (flow.Recheck,
// flow.Block), under the thread's approve lock: the person chose to send
// it. It returns the draft and what is still left in it.
func useProposal(ctx context.Context, env Env, thread string, n int) (message.Message, []int, error) {
	f, err := researchFlow(ctx, env)
	if err != nil {
		return message.Message{}, nil, err
	}
	unlock, err := f.Lock(thread)
	if err != nil {
		return message.Message{}, nil, err
	}
	defer unlock()
	m, err := myDraft(f, thread)
	if err != nil {
		return m, nil, err
	}
	qs := proposalsOf(f, m)
	p, ok := qs[n]
	if !ok || p.Status != "answered" || !leftTo(f, m, n) {
		return m, nil, fmt.Errorf("no proposal of your agent's for Q%d waits in the draft answer to %s", n, thread)
	}
	_, asked := f.About(m)
	if asked.ID != m.InReplyTo {
		return m, nil, fmt.Errorf("thread %s changed: the draft answers a message that is no longer the one to answer", thread)
	}
	a := p.answer(n)
	if err := f.NoteIn(message.Message{Kind: message.KindAnswer, Thread: thread, InReplyTo: m.InReplyTo, Body: flow.Block(a, p.Commit)}); err != nil {
		return m, nil, err
	}
	if m, err = f.Recheck(m, asked, p.Commit, a); err != nil {
		return m, nil, err
	}
	delete(qs, n)
	if err := keepProposals(f, m, qs); err != nil {
		return m, nil, err
	}
	return m, unsettled(f, m), nil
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
