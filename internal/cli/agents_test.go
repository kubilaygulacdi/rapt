package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/harness"
)

// heldAgent is a responder harness that starts, writes two lines of text
// (one with an escape sequence), sends its snapshot on started, and holds
// until next lets it answer as fakeAgent does, or its run is cancelled.
type heldAgent struct {
	fakeAgent
	started chan string
	next    chan struct{}
}

func newHeld() *heldAgent {
	return &heldAgent{fakeAgent: fakeAgent{status: "success", output: fmt.Sprintf(answered, "answered", "id and state.")},
		started: make(chan string, 8), next: make(chan struct{})}
}

func (a *heldAgent) RunResponder(ctx context.Context, job harness.ResponderJob, emit func(harness.Event) error) error {
	for _, ev := range []harness.Event{
		{Kind: harness.Init, Model: "test-model", Tools: []string{"Read", "Grep", "Glob"}},
		{Kind: harness.Text, Text: "Looking at refunds.\nThen \x1b[2Jthe model.\n"},
	} {
		if err := emit(ev); err != nil {
			return err
		}
	}
	a.started <- job.Dir
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-a.next:
		return a.fakeAgent.RunResponder(ctx, job, emit)
	}
}

// until fires the agents' ticks until the screen holds want.
func (u *tui) until(want string) {
	u.t.Helper()
	for end := time.Now().Add(20 * time.Second); !strings.Contains(u.view(), want); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			u.t.Fatalf("the screen never showed %q:\n%s", want, u.view())
		}
		if n := len(u.ticks); n > 0 {
			f := u.ticks[n-1]
			u.ticks = u.ticks[:n-1]
			u.send(f(u.now))
		}
	}
}

// gone fails unless the snapshot at dir was removed.
func gone(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the snapshot %s is still there (%v)", dir, err)
	}
}

// TestTUIAgents: r on a request in Bora's inbox runs the agent in the
// background, as 'rapt reply --agent' does, writing nothing on the
// terminal. Its AGENTS row shows its status, time and cost, marked new
// when the status changes; a draft it made lands in Needs me.
func TestTUIAgents(t *testing.T) {
	for _, c := range []struct {
		name  string
		agent *fakeAgent
		row   string // the AGENTS row once the run ended, after the thread and project
		about string // what the thread pane says beside it
		draft bool   // a draft lands in Needs me
	}{
		{"answers", &fakeAgent{status: "success", output: fmt.Sprintf(answered, "answered", "id and state.")}, "draft ready 0:00 $0.01", "", true},
		{"stops", &fakeAgent{status: "error_max_budget_usd"}, "stopped: the agent's run ended with error_max_budget_usd 0:00 $0.01", "", true},
		{"fails", &fakeAgent{status: "success", output: `{"answers": "none"}`}, "failed: no draft: responder run", "the answer did not validate: the answer does not match the schema", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			tm, _, _, ask := agentTeam(t)
			thread := ask(reqBody)
			u := newTUIWith(t, tm, "bora", c.agent)
			u.want("NEEDS ME (1)", "answer "+thread+" request 1 from ada", "AGENTS (0)", "INBOX (1)")
			u.pick("answer " + thread)
			u.want("r research")
			u.keys("r")
			u.want("AGENTS (1)", thread+" running 0:00", "an agent answers "+thread+" in the background: see AGENTS, where x stops it")
			u.not("AGENTS (1) · 1 new")
			u.until("AGENTS (1) · 1 new")
			u.m.SetSize(30, 40) // a row in the 30-column sidebar has no room for the project
			u.want("● " + thread + " " + c.row[:12])
			u.m.SetSize(300, 400) // the transcript's header beside the rows has it all
			u.pick(thread + " " + strings.Fields(c.row)[0])
			u.want(thread+" core-api "+c.row, c.about)
			u.keys("enter") // its transcript: [ Send ] only on draft ready
			if u.want("[ Back ]"); c.name == "answers" {
				u.want("[ Send ] [ Back ]")
			} else {
				u.not("[ Send ]")
				u.keys("a")
				u.not("rapt will sign")
			}
			u.keys("esc")
			if d := draftOf(t, tm, "bora", thread); c.draft != (d != "") {
				t.Fatalf("draft %q, want one: %v", d, c.draft)
			}
			if c.draft {
				u.want("NEEDS ME (2)", "approve "+thread+" answer 2 → core-api")
			} else {
				u.want("NEEDS ME (1)")
			}
			if u.out.Len() > 0 {
				t.Errorf("the run wrote on the terminal:\n%s", u.out)
			}
		})
	}
}

var runningRe = regexp.MustCompile(`(T-[0-9a-z]{6}) running`)

// TestTUIAgentStop: two agents run at once, started by r and by the
// thread screen's button; r again on a thread with a running agent selects
// its row instead of starting another. x asks before it stops a running
// agent: n keeps it; y stops it with no draft, and its snapshot is
// removed. Quitting the inbox while one runs asks, and stops it.
func TestTUIAgentStop(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	one, two := ask(reqBody), ask(reqBody)
	h := newHeld()
	u := newTUIWith(t, tm, "bora", h)
	u.pick("answer " + one)
	u.keys("r")
	u.pick("answer " + two)
	u.keys("enter") // the thread screen's button does what r does
	u.want("[ Research ] [ Back ]")
	u.click("[ Research ]", true)
	u.keys("esc")
	u.want("AGENTS (2)", one+" running", two+" running")
	snaps := []string{<-h.started, <-h.started}
	u.pick("answer " + one)
	u.keys("r")
	if s := u.selected(); !strings.Contains(s, one+" running") {
		t.Fatalf("r on a thread with a running agent selected %q, want its AGENTS row", s)
	}
	u.want("AGENTS (2)", "the agent for "+one+" runs: x stops it")
	if len(h.started) > 0 {
		t.Fatal("a second r started another agent")
	}

	h.next <- struct{}{} // one of them answers
	u.until(" draft ready")
	running := runningRe.FindStringSubmatch(u.view())
	if running == nil {
		t.Fatalf("no agent runs still:\n%s", u.view())
	}
	stop := "Stop the agent for " + running[1] + "? [ y ] [ n ]"
	u.pick(running[0])
	u.keys("x")
	u.want(stop)
	u.keys("n")
	u.not(stop)
	u.want(running[0])
	u.keys("x")
	u.click("[ y ]", true)
	u.until(running[1] + " stopped: by you")
	if d := draftOf(t, tm, "bora", running[1]); d != "" {
		t.Fatalf("a stopped agent left a draft:\n%s", d)
	}
	for _, s := range snaps {
		gone(t, s)
	}
	u.want("NEEDS ME (3)") // the two requests and the one draft

	// Quitting while an agent runs asks first, then stops it.
	thread := ask(reqBody)
	u.keys("g")
	u.pick("answer " + thread)
	u.keys("r")
	snap := <-h.started
	s := fullScreen{u.m}
	for _, k := range []rune{'q', 'n', 'q'} {
		if _, cmd := s.Update(tea.KeyPressMsg{Code: k, Text: string(k)}); cmd != nil {
			t.Fatalf("%c quit with an agent running", k)
		}
	}
	u.want("Quit and stop 1 running agent(s)? [ y ] [ n ]")
	if _, cmd := s.Update(tea.KeyPressMsg{Code: 'y', Text: "y"}); cmd == nil || cmd() != (tea.QuitMsg{}) {
		t.Fatal("y did not quit")
	}
	u.m.Close()
	gone(t, snap)
	if d := draftOf(t, tm, "bora", thread); d != "" {
		t.Fatalf("quitting left a draft:\n%s", d)
	}
}

// TestUIAgentQuit: in 'rapt ui', ctrl+p q with an agent running names it in
// the question; y quits, and closing the inbox stops the agent.
func TestUIAgentQuit(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	thread := ask(reqBody)
	h := newHeld()
	u := newUIWith(t, tm, "bora", h, "cat")
	u.until("answer " + thread)
	u.keys("ctrl+p", "i", "r")
	u.until(thread + " running")
	snap := <-h.started
	u.keys("ctrl+p", "q")
	u.until("quit and stop 1 running command(s) and 1 agent(s)? y/n")
	if _, cmd := u.a.Update(tea.KeyPressMsg{Code: 'y', Text: "y"}); cmd == nil || cmd() != (tea.QuitMsg{}) {
		t.Fatal("y did not quit")
	}
	u.box.Close()
	gone(t, snap)
}

// TestTUIAgentTranscript: Enter on an AGENTS row opens its live
// transcript: rapt's lines, the agent's tool calls and its text after the
// gutter, through Printable, as they come, with [ Back ]. It keeps to its
// end until scrolled away. Once the draft is listed, [ Send ], or a on the
// row, opens the approval screen for it.
func TestTUIAgentTranscript(t *testing.T) {
	tm, _, tip, ask := agentTeam(t)
	thread := ask(reqBody)
	h := newHeld()
	u := newTUIWith(t, tm, "bora", h)
	u.m.SetSize(300, 400)
	u.pick("answer " + thread)
	u.keys("r")
	<-h.started
	u.pick(thread + " running")
	u.keys("enter")
	u.want(thread+" core-api running 0:00\n", "The agent answers Q1, Q2 of "+thread+" from core-api at "+tip[:12]+", the tip of main, for at most $0.50. Nothing is sent.",
		"agent: started, model test-model", flow.Gutter+"Looking at refunds.", flow.Gutter+"Then <U+001B>[2Jthe model.", "[ Back ]")
	u.not("[ Send ]")

	// It shows its end, and keeps to it as lines come, until scrolled away.
	u.m.SetSize(300, 4) // two lines of transcript
	u.want("Looking at refunds.", "Then <U+001B>[2Jthe model.")
	h.next <- struct{}{}
	u.until(thread + " draft ready")
	u.want("Its transcript stays on this machine: ")
	u.keys("pgup")
	u.want("agent: Read src/refunds/job.go")
	u.not("Its transcript stays")
	u.m.SetSize(300, 400)
	u.want("agent: Read src/refunds/job.go\n", "agent: Grep refund<U+001B>[2J src\n", "agent: finished: success after 3 turns, $0.0123\n",
		thread+" core-api draft ready 0:00 $0.01\n", "[ Send ] [ Back ]")
	u.keys("a") // as [ Send ] does
	u.want("rapt will sign and push exactly these bytes as threads/", "**A1.** [answered] In advance(), which every state change goes through.")
	u.keys("q")
	u.pick(thread + " draft ready")
	u.keys("enter")
	u.click("[ Send ]", true)
	u.want("rapt will sign and push exactly these bytes as threads/")
	if u.out.Len() > 0 {
		t.Errorf("the run wrote on the terminal:\n%s", u.out)
	}
}
