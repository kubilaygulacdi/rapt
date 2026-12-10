package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/harness"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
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

// TestTUIAgents: Draft answer, in the actions of a request in Bora's
// Inbox, runs the agent in the background, as 'rapt reply --agent' does,
// writing nothing on the terminal. While it works, the request's row says
// so, with the time, and its reading screen is the live transcript. A
// draft it made lands on the request's row, which stays selected, with
// Approve in its actions; with none, Draft answer tries again.
func TestTUIAgents(t *testing.T) {
	for _, c := range []struct {
		name   string
		agent  *fakeAgent
		status string // the transcript header's once the run ended, after the thread and project
		about  string // what the transcript says
		draft  bool   // a draft lands
		next   string // what happens next, once the run ended: the row's status in full, and short
		row    string
		item   string // the row's main action, second in its menu
	}{
		{"answers", &fakeAgent{status: "success", output: fmt.Sprintf(answered, "answered", "id and state.")}, "draft ready 0:08 $0.01", "", true,
			"Ready: check and send", "  check and send", "│ Approve │"},
		{"stops", &fakeAgent{status: "error_max_budget_usd"}, "stopped: the agent's run ended with error_max_budget_usd 0:08 $0.01", "", true,
			"Q1 and Q2 need your answer", "  answer Q1, Q2", "│ Answer Q1, Q2 │"},
		{"fails", &fakeAgent{status: "success", output: `{"answers": "none"}`}, "failed: no draft: responder run", "the answer did not validate: the answer does not match the schema", false,
			"Agent failed:", "  agent failed", "│ Draft answer │"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tm, _, _, ask := agentTeam(t)
			a, b := ask(reqBody), ask(reqBody)
			other, thread := min(a, b), max(a, b) // other's draft is listed first
			ans := filepath.Join(t.TempDir(), "ans.md")
			if err := os.WriteFile(ans, []byte(ansBody), 0o600); err != nil {
				t.Fatal(err)
			}
			tm.run("bora", "", exitOK, "Drafted the answer", "", "reply", "--file", ans, other)
			u := newTUIWith(t, tm, "bora", c.agent)
			u.m.SetSize(30, 40) // the sidebar's rows
			u.want("INBOX", " ! core-api · Refund w… · Ada")
			u.pick(thread, "· Ada")
			u.want("\nNew request: draft an answer\n") // the selected row's status in full, as the row has no room for it
			u.keys("enter")                            // the reading screen
			u.menu(1)                                  // Draft answer
			u.now = clock.Add(8 * time.Second)
			u.want("\ncore-api's agent is drafting ·\n0:08")
			u.until("\n" + c.next) // the run ended
			if th, _ := u.m.Selected(); th != thread {
				t.Fatalf("the selection left the agent's thread for %s", th)
			}
			u.m.SetSize(300, 400) // the transcript beside the rows: its header has it all
			u.want(thread+" core-api "+c.status, c.about)
			u.want(c.row)
			u.not("  new ")
			u.keys("m")
			u.want(c.item)
			u.keys("esc")
			if d := draftOf(t, tm, "bora", thread); c.draft != (d != "") {
				t.Fatalf("draft %q, want one: %v", d, c.draft)
			}
			if u.out.Len() > 0 {
				t.Errorf("the run wrote on the terminal:\n%s", u.out)
			}
		})
	}
}

// TestTUIAgentStop: two agents run at once, each started by Draft answer
// in its request's actions, by Enter or a click; a request whose agent
// works offers Stop agent instead. Stop agent asks first: n keeps it; y
// stops it with no draft, and its snapshot is removed. Quitting the inbox while one runs
// asks, and stops it.
func TestTUIAgentStop(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	one, two := ask(reqBody), ask(reqBody)
	h := newHeld()
	u := newTUIWith(t, tm, "bora", h)
	u.pick(one, "new")
	u.keys("enter")
	u.menu(1)
	u.keys("esc")
	u.pick(two, "new")
	u.keys("enter", "m")
	u.click("Draft answer", false)
	u.keys("m")
	u.want("│ Stop agent │")
	u.not("Draft answer")
	u.keys("esc", "esc")
	if n := strings.Count(u.view(), "drafting 0:00"); n != 2 {
		t.Fatalf("%d rows say an agent drafts, want 2:\n%s", n, u.view())
	}
	snaps := []string{<-h.started, <-h.started}

	h.next <- struct{}{} // one of them answers
	u.until("check and send")
	running := one
	if draftOf(t, tm, "bora", one) != "" {
		running = two
	}
	stop := "Stop the agent for Refund webhook: checkout-web and core-api? y / n  [ Yes ] [ No ]"
	u.pick(running, "drafting")
	u.keys("enter") // its screen
	u.menu(1)       // Stop agent
	u.want(stop)
	u.keys("n")
	u.not(stop)
	u.want("drafting 0:00")
	u.keys("m")
	u.click("Stop agent", false)
	u.click("[ Yes ]", true)
	u.until("stopped: by you")
	if d := draftOf(t, tm, "bora", running); d != "" {
		t.Fatalf("a stopped agent left a draft:\n%s", d)
	}
	for _, s := range snaps {
		gone(t, s)
	}
	u.want("agent stopped", "check and send") // the stopped request, and the other's draft
	u.keys("m")
	u.want("│ Draft answer │")
	u.keys("esc")

	// Quitting while an agent runs asks first, then stops it.
	thread := ask(reqBody)
	u.poll()
	u.pick(thread, "new")
	u.keys("enter")
	u.menu(1)
	snap := <-h.started
	s := fullScreen{u.m}
	for _, k := range []rune{'q', 'n', 'q'} {
		if _, cmd := s.Update(tea.KeyPressMsg{Code: k, Text: string(k)}); cmd != nil {
			t.Fatalf("%c quit with an agent running", k)
		}
	}
	u.want("Quit and stop 1 running agent(s)? y / n  [ Yes ] [ No ]")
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
	ask(reqBody)
	h := newHeld()
	u := newUIWith(t, tm, "bora", h, "cat")
	u.until("· Ada")
	u.keys("ctrl+p", "i", "enter", "m", "down", "enter") // the request's screen, then Draft answer
	u.until("agent is drafting · 0:00")
	u.keys("esc")
	snap := <-h.started
	u.keys("ctrl+p", "q")
	u.until("quit and stop 1 running command(s) and 1 agent(s)? y/n")
	if _, cmd := u.a.Update(tea.KeyPressMsg{Code: 'y', Text: "y"}); cmd == nil || cmd() != (tea.QuitMsg{}) {
		t.Fatal("y did not quit")
	}
	u.box.Close()
	gone(t, snap)
}

// TestTUIAgentTranscript: while an agent works on a request, its screen
// is the agent's live transcript: rapt's lines, the agent's tool calls and
// its text after the gutter, through Printable, as they come, with
// no buttons. It keeps to its end until scrolled away. Once the draft is
// listed, the screen is the draft's, and Approve in its actions, by the
// keys or a click, opens its approval screen; a typed a does nothing.
func TestTUIAgentTranscript(t *testing.T) {
	tm, core, tip, ask := agentTeam(t)
	thread := ask(reqBody)
	h := newHeld()
	u := newTUIWith(t, tm, "bora", h)
	u.m.SetSize(300, 400)
	u.pick(thread, "new")
	u.keys("enter")
	u.menu(1)
	<-h.started
	u.want(thread+" core-api running 0:00\n", "The agent answers Q1, Q2 of "+thread+" from core-api at "+tip[:12]+", the tip of main, only its committed files: "+core+" is on elsewhere, for at most $0.50. Nothing is sent.",
		"agent: started, model test-model", flow.Gutter+"Looking at refunds.", flow.Gutter+"Then <U+001B>[2Jthe model.")
	u.not("[ Send ]")

	// It shows its end, and keeps to it as lines come, until scrolled away.
	u.m.SetSize(300, 4) // two lines of transcript
	u.want("Looking at refunds.", "Then <U+001B>[2Jthe model.")
	h.next <- struct{}{}
	u.until("check and send")
	u.want("Its transcript stays on this machine: ")
	u.keys("pgup")
	u.want("agent: Read src/refunds/job.go")
	u.not("Its transcript stays")
	u.m.SetSize(300, 400)
	u.want("agent: Read src/refunds/job.go\n", "agent: Grep refund<U+001B>[2J src\n", "agent: finished: success after 3 turns, $0.0123\n",
		thread+" core-api draft ready 0:00 $0.01\n")
	u.keys("a")
	u.not("[ Full text ] shows all ", "sha256 ")
	u.menu(1) // Approve
	u.shortView()
	u.want("Send your answer to Ada — ", " — In advance(), which every state change goes through.")
	u.keys("q")
	u.keys("m")
	u.click("Approve", false)
	u.shortView()
	u.want("Send your answer to Ada — ")
	if u.out.Len() > 0 {
		t.Errorf("the run wrote on the terminal:\n%s", u.out)
	}
}

// TestTUIRoute: in rapt ui (Route set), a request that arrives goes to the
// owner's own Claude session if one takes it: its row says so and no agent
// starts. One that none takes gets an agent at once, as [ Draft answer ]
// starts it. A request there at the first read stays as it is, and so does
// each in 'rapt inbox --tui', which has no Route.
func TestTUIRoute(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	before := ask(reqBody)
	var routed []message.Message
	take := true
	h := newHeld()
	u := newTUIWith(t, tm, "bora", h, func(d *inbox.Deps) {
		d.Route = func(m message.Message) bool { routed = append(routed, m); return take }
	})
	plain := newTUIWith(t, tm, "bora", h)
	one := ask(reqBody)
	u.poll()
	plain.poll()
	if len(routed) != 1 || routed[0].Thread != one || routed[0].Kind != message.KindRequest || routed[0].From != "ada" || routed[0].To.Project != "core-api" {
		t.Fatalf("Route got %+v, want the one request that arrived", routed)
	}
	u.pick(one, "in your Claude")
	u.pick(before, "new")
	plain.pick(one, "new")
	if n := u.m.Running() + plain.m.Running(); n != 0 {
		t.Fatalf("%d agents started for requests a session took or no Route saw", n)
	}
	u.poll()
	if len(routed) != 1 {
		t.Fatalf("a read with nothing new routed again: %+v", routed[1:])
	}

	take = false // no session waits in core-api
	two := ask(reqBody)
	u.poll()
	if len(routed) != 2 || routed[1].Thread != two || u.m.Running() != 1 {
		t.Fatalf("routed %d, %d agents running, want the second request's agent", len(routed), u.m.Running())
	}
	u.pick(two, "drafting 0:00")
	<-h.started
	u.m.Close()
}
