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

// TestTUIAgents: [ Draft answer ] on a request in Bora's Incoming runs the
// agent in the background, as 'rapt reply --agent' does, writing nothing on
// the terminal. While it works, the request's row says so, with the time,
// and its screen is the live transcript with [ Stop ]; its end marks the
// row new. A draft it made lands as a row of its own, which the selection
// moves to, with [ Send ], though another draft comes first; with none,
// [ Draft answer ] tries again.
func TestTUIAgents(t *testing.T) {
	for _, c := range []struct {
		name   string
		agent  *fakeAgent
		status string // the transcript header's once the run ended, after the thread and project
		about  string // what the transcript says
		draft  bool   // a draft lands
	}{
		{"answers", &fakeAgent{status: "success", output: fmt.Sprintf(answered, "answered", "id and state.")}, "draft ready 0:08 $0.01", "", true},
		{"stops", &fakeAgent{status: "error_max_budget_usd"}, "stopped: the agent's run ended with error_max_budget_usd 0:08 $0.01", "", true},
		{"fails", &fakeAgent{status: "success", output: `{"answers": "none"}`}, "failed: no draft: responder run", "the answer did not validate: the answer does not match the schema", false},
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
			u.want("INCOMING (2)", "  Ada · core-api", "  draft ready — your OK", "  new ")
			u.pick(thread, "new")
			u.keys("enter")
			u.want("[ Draft answer ] [ Full text") // cut at the sidebar's 30 columns
			u.keys("enter")                        // presses the first button
			u.now = clock.Add(8 * time.Second)
			u.want("  agent drafting… 0:08", "[ Stop ] [ Back ]")
			u.not("●")
			u.until("● Ada · core-api")
			if th, _ := u.m.Selected(); th != thread {
				t.Fatalf("the selection left the agent's thread for %s", th)
			}
			u.m.SetSize(300, 400) // the transcript beside the rows: its header has it all
			u.want(thread+" core-api "+c.status, c.about)
			if c.draft {
				u.want("draft ready — your OK", "[ Send ] [ Back ]")
				u.not("  new ")
			} else {
				u.want("  failed: no draft", "[ Draft answer ] [ Back ]")
			}
			if d := draftOf(t, tm, "bora", thread); c.draft != (d != "") {
				t.Fatalf("draft %q, want one: %v", d, c.draft)
			}
			if u.out.Len() > 0 {
				t.Errorf("the run wrote on the terminal:\n%s", u.out)
			}
		})
	}
}

// TestTUIAgentStop: two agents run at once, each started by its request's
// [ Draft answer ], by Enter or a click; a request whose agent works offers
// [ Stop ] instead. [ Stop ] asks first: n keeps it; y stops it with no
// draft, and its snapshot is removed. Quitting the inbox while one runs
// asks, and stops it.
func TestTUIAgentStop(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	one, two := ask(reqBody), ask(reqBody)
	h := newHeld()
	u := newTUIWith(t, tm, "bora", h)
	u.pick(one, "new")
	u.keys("enter", "enter", "esc")
	u.pick(two, "new")
	u.keys("enter")
	u.click("[ Draft answer ]", true)
	u.want("[ Stop ] [ Back ]")
	u.not("[ Draft answer ]")
	u.keys("esc")
	if n := strings.Count(u.view(), "agent drafting… 0:00"); n != 2 {
		t.Fatalf("%d rows say an agent drafts, want 2:\n%s", n, u.view())
	}
	snaps := []string{<-h.started, <-h.started}

	h.next <- struct{}{} // one of them answers
	u.until("draft ready — your OK")
	running := one
	if draftOf(t, tm, "bora", one) != "" {
		running = two
	}
	stop := "Stop the agent for Ada · core-api? [ y ] [ n ]"
	u.pick(running, "agent drafting")
	u.keys("enter", "enter") // its screen, then [ Stop ]
	u.want(stop)
	u.keys("n")
	u.not(stop)
	u.want("agent drafting")
	u.click("[ Stop ]", true)
	u.click("[ y ]", true)
	u.until("stopped: by you")
	if d := draftOf(t, tm, "bora", running); d != "" {
		t.Fatalf("a stopped agent left a draft:\n%s", d)
	}
	for _, s := range snaps {
		gone(t, s)
	}
	u.want("INCOMING (2)", "[ Draft answer ] [ Back ]") // the stopped request, and the other's draft

	// Quitting while an agent runs asks first, then stops it.
	thread := ask(reqBody)
	u.poll()
	u.pick(thread, "new")
	u.keys("enter", "enter")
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
	ask(reqBody)
	h := newHeld()
	u := newUIWith(t, tm, "bora", h, "cat")
	u.until("Ada · core-api")
	u.keys("ctrl+p", "i", "enter", "enter") // the request's screen, then [ Draft answer ]
	u.until("agent drafting")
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
// [ Stop ] and [ Back ]. It keeps to its end until scrolled away. Once the
// draft is listed, the screen is the draft's, and [ Send ], by Enter or a
// click, opens its approval screen; a typed a does nothing.
func TestTUIAgentTranscript(t *testing.T) {
	tm, _, tip, ask := agentTeam(t)
	thread := ask(reqBody)
	h := newHeld()
	u := newTUIWith(t, tm, "bora", h)
	u.m.SetSize(300, 400)
	u.pick(thread, "new")
	u.keys("enter", "enter")
	<-h.started
	u.want(thread+" core-api running 0:00\n", "The agent answers Q1, Q2 of "+thread+" from core-api at "+tip[:12]+", the tip of main, for at most $0.50. Nothing is sent.",
		"agent: started, model test-model", flow.Gutter+"Looking at refunds.", flow.Gutter+"Then <U+001B>[2Jthe model.", "[ Stop ] [ Back ]")
	u.not("[ Send ]")

	// It shows its end, and keeps to it as lines come, until scrolled away.
	u.m.SetSize(300, 4) // two lines of transcript
	u.want("Looking at refunds.", "Then <U+001B>[2Jthe model.")
	h.next <- struct{}{}
	u.until("draft ready — your OK")
	u.want("Its transcript stays on this machine: ")
	u.keys("pgup")
	u.want("agent: Read src/refunds/job.go")
	u.not("Its transcript stays")
	u.m.SetSize(300, 400)
	u.want("agent: Read src/refunds/job.go\n", "agent: Grep refund<U+001B>[2J src\n", "agent: finished: success after 3 turns, $0.0123\n",
		thread+" core-api draft ready 0:00 $0.01\n", "[ Send ] [ Back ]")
	u.keys("a")
	u.not("rapt will sign")
	u.keys("enter") // [ Send ]
	u.want("rapt will sign and push exactly these bytes as threads/", "**A1.** [answered] In advance(), which every state change goes through.")
	u.keys("q")
	u.click("[ Send ]", true)
	u.want("rapt will sign and push exactly these bytes as threads/")
	if u.out.Len() > 0 {
		t.Errorf("the run wrote on the terminal:\n%s", u.out)
	}
}
