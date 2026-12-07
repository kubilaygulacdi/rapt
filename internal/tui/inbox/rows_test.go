package inbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/harness"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// TestSettled: a thread with nothing for me to do says what happens next
// for me: busy while the other side answers, else done; one I asked says
// its answers are in my Claude. Only the one who asked waits for an
// answer.
func TestSettled(t *testing.T) {
	for _, c := range []struct {
		st           message.State
		asked        bool
		glyph        int
		status, full string
	}{
		{message.StateOpen, true, busy, "waiting for Bora", "At Bora's side: waiting for the answer"},
		{message.StateOpen, false, busy, "not answered", "Not answered yet"},
		{message.StatePartly, true, done, "answered in part", "Answered in part, in your Claude"},
		{message.StatePartly, false, done, "answered in part", "You answered part of it"},
		{message.StateAnswered, true, done, "in your Claude", "In your Claude"},
		{message.StateAnswered, false, done, "answered", "You answered it"},
		{message.StateClosed, true, done, "closed", "Closed"},
		{message.StateClosed, false, done, "closed", "Closed"},
	} {
		if g, s, f := settled(c.st, c.asked, "Bora"); g != c.glyph || s != c.status || f != c.full {
			t.Errorf("%s, asked %v: %d %q %q, want %d %q %q", c.st, c.asked, g, s, f, c.glyph, c.status, c.full)
		}
	}
}

// TestUnfinished: my draft answer not finished says which questions are
// left to me, and its main button opens it in my editor; with none left,
// the TODO(rapt) mark or the agent's note it still holds.
func TestUnfinished(t *testing.T) {
	ans := func(body string) message.Message {
		return message.Message{Kind: message.KindAnswer, Thread: "T-1", Body: body}
	}
	for _, c := range []struct {
		body                 string
		status, full, button string
	}{
		{"**A1.** [answered] x\n\n**A6.** [needs_human]\nTODO(rapt) A6: the agent's note: n\n", "answer Q6", "Q6 needs your answer", "Answer Q6"},
		{"**A2.** [by_human]\n\n**A6.** [needs_human]\n", "answer Q2, Q6", "Q2 and Q6 need your answer", "Answer Q2, Q6"},
		{"TODO(rapt): the run stopped.\n**A1.** [by_human] mine\n", "finish answer", "Your answer is not finished", "Finish answer"},
		{"**A1.** [by_human] the agent's note, copied\n", "rewrite answer", "Your answer repeats the agent's note, which never goes out", "Rewrite answer"},
	} {
		if s, f, b := unfinished(ans(c.body)); s != c.status || f != c.full || b != c.button {
			t.Errorf("%q: %q %q %q, want %q %q %q", c.body, s, f, b, c.status, c.full, c.button)
		}
	}
	pending := fmt.Errorf("prepare: %w: run 'rapt approve --edit T-1'", flow.ErrPending)
	for body, want := range map[string]string{
		"**A6.** [needs_human]\n":     "Q6 needs your answer: choose Answer Q6 to answer here.",
		"**A6.** [by_human] copied\n": "Your answer repeats the agent's note, which never goes out: choose Rewrite answer to write it in your editor.",
	} {
		if err := sentence(ans(body), pending); err == nil || err.Error() != want {
			t.Errorf("sentence of %q: %v, want %q", body, err, want)
		}
	}
	if other := errors.New("hub down"); sentence(ans(""), other) != other {
		t.Error("sentence changed an error that is not ErrPending")
	}
}

// TestTitle: a row calls a thread by its request's "# " line, else its
// first question, else the project asked; printable, on one line.
func TestTitle(t *testing.T) {
	to := message.To{Project: "core-api"}
	for _, c := range []struct{ body, want string }{
		{"# Refund webhook\n\n## Questions\n\n**Q1.** Where?\n", "Refund webhook"},
		{"## Context\n\nx\n\n# Late title\n", "Late title"},
		{"#  \n## Questions\n\n**Q1.** Where does a refund change state?\n", "Where does a refund change state?"},
		{"## Context\n\nNothing asked.\n", "core-api"},
		{"# Refund\x1b[2J webhook\n", "Refund<U+001B>[2J webhook"},
	} {
		if got := title(message.Message{Kind: message.KindRequest, To: to, Body: c.body}); got != c.want {
			t.Errorf("title of %q = %q, want %q", c.body, got, c.want)
		}
	}
}

var clock = time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)

// sidebar is an inbox with a row of each kind and state: in Asked my
// draft, an answer to deliver, a thread waiting for an answer and one
// answered; in For me a request an agent works on, one whose agent failed,
// one with none, and one answered.
func sidebar() *Model {
	m := New(context.Background(), Deps{Now: func() time.Time { return clock.Add(8 * time.Second) }})
	m.synced, m.focused = true, true
	r := func(kind byte, thread, title, who string, glyph int, status, full string) row {
		return row{kind: kind, thread: thread, seq: 1, title: title, who: who, project: "core-api", glyph: glyph, status: status, full: full}
	}
	m.snap.secs[0] = []row{
		r('t', "T-1", "Order export", "Bora", done, "in your Claude", "In your Claude"),
		r('t', "T-2", "Refund webhook", "Bora", busy, "waiting for Bora", "At Bora's side: waiting for the answer"),
		r('D', "T-3", "Payment retries", "Bora", needs, "check and send", "Ready: check and send"),
		r('A', "T-4", "Refund states for the refund page", "Bora", needs, "deliver", "Answer arrived: deliver it to your Claude"),
	}
	m.snap.secs[1] = []row{
		r('R', "T-5", "Refund page", "Ada", needs, "new", "New request: draft an answer"),
		r('R', "T-6", "Order ids", "Ada", needs, "new", "New request: draft an answer"),
		r('R', "T-7", "Coupons", "Ada", needs, "new", "New follow-up: draft an answer"),
		r('t', "T-8", "Taxes", "Ada", done, "answered", "You answered it"),
	}
	failed := &agent{thread: "T-6", seq: 1, start: clock, end: clock.Add(5 * time.Second), status: "failed: no draft", done: make(chan struct{})}
	close(failed.done)
	m.agents = []*agent{{thread: "T-5", seq: 1, start: clock, done: make(chan struct{})}, failed}
	return m
}

// TestRows: one line per thread, the glyph first: ! (yellow) what needs
// me, a spinner while an agent works or the other side answers, ✓ (green)
// what is done; in each section those that need me first, then the busy,
// then the done. Each row has its title, the other person after → (I
// asked) or ← (I am asked), and its status where there is room; the
// selected one is reversed.
func TestRows(t *testing.T) {
	m := sidebar()
	m.SetSize(120, 14)
	m.cur = 6 // Payment retries
	lines := strings.Split(m.View().Content, "\n")
	want := []string{
		"INBOX (2)",
		" ! core-api · Order ids · Ada",
		" ! core-api · Coupons · Ada",
		" ⠋ core-api · Refund page · Ada",
		" ✓ core-api · Taxes · Ada",
		"OUTBOX (2)",
		" ! core-api · Payment retries · Bora",
		" ! core-api · Refund states for the ref… · Bora",
		" ⠋ core-api · Refund webhook · Bora",
		" ✓ core-api · Order export · Bora",
	}
	for i, w := range want {
		row, _, _ := strings.Cut(lines[i], "│")
		if got := strings.TrimRight(ansi.Strip(row), " "); got != w {
			t.Errorf("line %d = %q, want %q", i, got, w)
		}
	}
	for i, glyph := range map[int]string{6: yellow.Reverse(true).Styled("!"), 7: yellow.Styled("!"), 9: green.Styled("✓"), 8: " ⠋ "} {
		if !strings.Contains(lines[i], glyph) {
			t.Errorf("line %d lacks the glyph %q: %q", i, glyph, lines[i])
		}
	}
	if !strings.HasPrefix(lines[6], "\x1b[7m") || strings.HasPrefix(lines[7], "\x1b[7m") {
		t.Errorf("want only line 6 reversed:\n%q\n%q", lines[6], lines[7])
	}
	if th, _ := m.Selected(); th != "T-3" {
		t.Errorf("selected %s, want T-3", th)
	}

	// A tick turns the spinners; nothing else changes.
	m.ticked()
	turned := ansi.Strip(m.View().Content)
	if !strings.Contains(turned, " ⠙ core-api · Refund webhook") || !strings.Contains(turned, " ⠙ core-api · Refund page") || strings.Count(turned, "⠋") > 0 {
		t.Errorf("after a turn:\n%s", turned)
	}
}

// TestRowsNarrow: in the workspace's 30-column sidebar a row has no room
// for its status; the selected row's goes, in full with its project, on
// the lines above the inbox's status line.
func TestRowsNarrow(t *testing.T) {
	m := sidebar()
	m.SetSize(30, 16)
	m.cur = 1 // Order ids, whose agent failed
	v := ansi.Strip(m.View().Content)
	for _, w := range []string{
		"INBOX (2)                     \n",
		" ! core-api · Order ids · Ada \n",
		" ⠋ core-api · Refund p… · Ada \n",
		"OUTBOX (2)                    \n",
		" ! core-api · Payment… · Bora \n",
		" ⠋ core-api · Refund … · Bora \n",
		"Agent failed: no draft\n",
		"synced 00:00:00 · ↑↓ select ·\nenter open · ? keys",
	} {
		if !strings.Contains(v, w) {
			t.Errorf("the sidebar lacks %q:\n%s", w, v)
		}
	}
	for _, n := range []string{"check and send", "waiting for Bora", "agent failed"} {
		if strings.Contains(v, n) {
			t.Errorf("a 30-column row shows its status %q:\n%s", n, v)
		}
	}
}

// TestRowsKeep: the selection stays on its thread when the rows' order
// changes: an agent that starts on a request moves its row among the busy
// ones, and one that ends moves it back.
func TestRowsKeep(t *testing.T) {
	m := sidebar()
	m.deps.Research = func(ctx context.Context, _ string, _ func(string), _ func(harness.Event)) (message.Message, string, error) {
		<-ctx.Done()
		return message.Message{}, "", ctx.Err()
	}
	m.deps.Tick = func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil }
	m.SetSize(30, 20)
	m.cur = 2 // Coupons, after Order ids
	if th, _ := m.Selected(); th != "T-7" {
		t.Fatalf("selected %s, want T-7", th)
	}
	m.research(m.selected())
	if th, _ := m.Selected(); th != "T-7" || m.cur != 3 {
		t.Fatalf("after the agent started, selected %s at %d, want T-7 at 3", th, m.cur)
	}
	m.agents[len(m.agents)-1].stop()
	<-m.agents[len(m.agents)-1].done
	m.ticked()
	if th, _ := m.Selected(); th != "T-7" || m.cur != 2 {
		t.Fatalf("after the agent stopped, selected %s at %d, want T-7 at 2", th, m.cur)
	}
}

// TestAgentCap: at most MaxAgents agents run at once; one more waits on its
// row, "agent queued", starts when a run ends, and [ Stop ] takes one off
// the queue without a run. One whose request got a draft meanwhile never
// starts.
func TestAgentCap(t *testing.T) {
	m := sidebar()
	m.agents = nil
	var mu sync.Mutex
	started := map[string]bool{}
	m.deps.Research = func(ctx context.Context, thread string, _ func(string), _ func(harness.Event)) (message.Message, string, error) {
		mu.Lock()
		started[thread] = true
		mu.Unlock()
		<-ctx.Done()
		return message.Message{}, "", ctx.Err()
	}
	m.deps.Tick = func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil }
	m.SetSize(80, 20)
	reqs := m.snap.secs[1][:3] // T-5, T-6, T-7
	for _, r := range reqs {
		m.research(r)
	}
	if n := m.Running(); n != MaxAgents {
		t.Fatalf("Running() = %d after 3 requests, want %d", n, MaxAgents)
	}
	agentOf := func(thread string) *agent {
		i := slices.IndexFunc(m.agents, func(a *agent) bool { return a.thread == thread })
		return m.agents[i]
	}
	if got := m.state(reqs[2]); got.status != "agent queued" || got.full != "Agent queued: at most 2 run at once; it starts when one ends" || got.glyph != busy {
		t.Errorf("the third request's row: %d %q %q, want it queued", got.glyph, got.status, got.full)
	}

	first := agentOf("T-5")
	m.stopAgent(first)
	<-first.done
	m.ticked()
	if n, q := m.Running(), agentOf("T-7"); n != MaxAgents || q.queued {
		t.Fatalf("after a run ended: Running() = %d, T-7 queued %v; want %d and started", n, q.queued, MaxAgents)
	}

	t9 := row{kind: 'R', thread: "T-9", seq: 1, project: "core-api"}
	m.snap.secs[1] = append(m.snap.secs[1], t9)
	m.research(t9)
	q := agentOf("T-9")
	if !q.queued {
		t.Fatal("a request over the cap started")
	}
	m.stopAgent(q)
	if q.queued || q.end.IsZero() || q.state() != "stopped: by you" {
		t.Errorf("a queued agent stopped: queued %v, end %v, state %q", q.queued, q.end, q.state())
	}

	// T-10 waits; its request gets a draft of mine, in my own Claude, then a run ends.
	t10 := row{kind: 'R', thread: "T-10", seq: 1, project: "core-api"}
	m.snap.secs[1] = append(m.snap.secs[1], t10)
	m.research(t10)
	if !agentOf("T-10").queued {
		t.Fatal("a request over the cap started")
	}
	m.snap.secs[1][len(m.snap.secs[1])-1].kind = 'D'
	second := agentOf("T-6")
	m.stopAgent(second)
	<-second.done
	m.ticked()
	if slices.ContainsFunc(m.agents, func(a *agent) bool { return a.thread == "T-10" }) {
		t.Error("an agent queued for a request that has a draft now is still there")
	}

	m.stopAgents()
	mu.Lock()
	defer mu.Unlock()
	if started["T-9"] || started["T-10"] {
		t.Errorf("queued agents ran: %v", started)
	}
}

// TestSpinTick: the spinners turn every AgentEvery while an agent of this
// session runs, every SpinEvery while only a thread waits, and not at all
// when no row spins.
func TestSpinTick(t *testing.T) {
	m := sidebar()
	var got []time.Duration
	m.deps.Tick = func(d time.Duration, _ func(time.Time) tea.Msg) tea.Cmd { got = append(got, d); return nil }
	m.agentTick()
	m.agentTick() // one at a time
	m.ticking, m.agents = false, nil
	m.agentTick()
	m.ticking = false
	m.snap.secs[0], m.snap.secs[1] = m.snap.secs[0][:1], nil // only Order export: done
	m.agentTick()
	if want := []time.Duration{AgentEvery, SpinEvery}; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("ticks %v, want %v", got, want)
	}
}

// TestRoutedState: a request Route gave to my own session spins, "in your
// session", "researching in your session" in full, until an agent works
// on it or its draft lands; a follow-up after it in the thread is new
// again.
func TestRoutedState(t *testing.T) {
	m := sidebar()
	m.routed["T-7"], m.routed["T-5"] = 1, 1
	left := &agent{thread: "T-9", seq: 1, start: clock, end: clock.Add(5 * time.Second), status: "draft ready", done: make(chan struct{}),
		draft: message.Message{Kind: message.KindAnswer, Thread: "T-9", Seq: 2, Body: "**A1.** [needs_human]\n"}}
	m.agents = append(m.agents, left)
	for _, c := range []struct {
		r            row
		glyph        int
		status, full string
	}{
		{m.snap.secs[1][2], busy, "in your Claude", "Your Claude is drafting the answer"}, // T-7
		{m.snap.secs[1][0], busy, "drafting 0:08", "core-api's agent is drafting · 0:08"}, // T-5: its agent first
		{row{kind: 'R', thread: "T-7", seq: 2, status: "new", full: "New follow-up: draft an answer"}, needs, "new", "New follow-up: draft an answer"},
		{row{kind: 'R', thread: "T-9", seq: 1, glyph: needs}, needs, "answer Q1", "Q1 needs your answer"}, // its agent's draft left Q1 to me
		{row{kind: 'D', thread: "T-7", seq: 2, glyph: needs, status: "check and send"}, needs, "check and send", ""},
	} {
		if got := m.state(c.r); got.glyph != c.glyph || got.status != c.status || got.full != c.full {
			t.Errorf("%s seq %d: %d %q %q, want %d %q %q", c.r.thread, c.r.seq, got.glyph, got.status, got.full, c.glyph, c.status, c.full)
		}
	}
}

// TestRouteAnswerNotWhileDelivering: an answer that arrives while its own
// thread's deliver screen is open, or a gate screen is opening, is not
// handed to my session: it waits for the y there. Another thread's is.
func TestRouteAnswerNotWhileDelivering(t *testing.T) {
	for _, c := range []struct {
		name    string
		gate    *gate
		opening bool
		want    []string
	}{
		{"no screen", nil, false, []string{"T-4"}},
		{"its deliver screen", &gate{deliver: true, ans: flow.Msg{Msg: message.Message{Thread: "T-4"}}}, false, nil},
		{"another thread's", &gate{deliver: true, ans: flow.Msg{Msg: message.Message{Thread: "T-9"}}}, false, []string{"T-4"}},
		{"a screen opening", nil, true, nil},
	} {
		m := sidebar()
		var handed []string
		m.deps.Answer = func(_ context.Context, thread string, _ int) bool { handed = append(handed, thread); return false }
		m.gate, m.opening = c.gate, c.opening
		run(m.route(snapshot{}))
		if !slices.Equal(handed, c.want) {
			t.Errorf("%s: handed %q, want %q", c.name, handed, c.want)
		}
	}
}

// run runs cmd and, for a batch, each of its commands.
func run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	if b, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range b {
			run(c)
		}
	}
}

// TestItem: a row is its project, title and person; where it has no
// room, the title is cut first, then the project, never the person, and
// a person over 14 columns is cut to 14. With no person, project and
// title. Wide enough, the status goes in its own column.
func TestItem(t *testing.T) {
	r := row{kind: 'R', thread: "T-9", seq: 1, project: "core-api", title: "Refund webhook", who: "Kubilay", glyph: needs, status: "new"}
	for _, c := range []struct {
		r    row
		w    int
		want string
	}{
		{r, 40, "core-api · Refund webhook · Kubilay"},
		{r, 30, "core-api · Refund w… · Kubilay"},
		{r, 23, "core-api · R… · Kubilay"},
		{r, 22, "core-api · Kubilay"},
		{r, 15, "core… · Kubilay"},
		{r, 11, "Kubilay"},
		{r, 5, "Kubi…"},
		{row{project: "core-api", title: "Refund webhook", who: "Bartholomew Longname"}, 60, "core-api · Refund webhook · Bartholomew L…"},
		{row{project: "core-api", title: "Refund webhook"}, 40, "core-api · Refund webhook"},
	} {
		if got := item(c.r, c.w); got != c.want || ansi.StringWidth(got) > c.w {
			t.Errorf("item at %d = %q, want %q", c.w, got, c.want)
		}
	}
	m := sidebar()
	rows := []row{r}
	if s := m.cols(rows, 60); s != 3 {
		t.Errorf("status column %d at 60, want 3", s)
	}
	if s := m.cols(rows, 40); s != 0 {
		t.Errorf("status column %d at 40, want 0", s)
	}
	if l := ansi.Strip(m.line(r, 60, 3, false)); strings.TrimRight(l, " ") != " ! core-api · Refund webhook · Kubilay                   new" {
		t.Errorf("line %q", l)
	}
}
