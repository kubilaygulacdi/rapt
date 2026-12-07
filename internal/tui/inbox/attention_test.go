package inbox

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// TestUnseen: a row is bold while its latest state is new to me, until I
// open it; a done one I opened is faint. What I opened is kept (Deps.Saw)
// and read again by a new session (Deps.Seen).
func TestUnseen(t *testing.T) {
	for _, c := range []struct {
		name string
		r    row
		seen int // what was kept for its thread
		bold bool
	}{
		{"my draft", row{kind: 'D', thread: "T-1", seq: 2, ver: 2, glyph: needs}, 1, true},
		{"my draft, opened", row{kind: 'D', thread: "T-1", seq: 2, ver: 2, glyph: needs}, 2, false},
		{"an answer to deliver", row{kind: 'A', thread: "T-1", seq: 3, ver: 3, glyph: needs}, 2, true},
		{"a request", row{kind: 'R', thread: "T-1", seq: 1, ver: 1, glyph: needs}, 0, true},
		{"a thread answered since", row{kind: 't', thread: "T-1", ver: 4, glyph: done}, 3, true},
		{"my own request, waiting", row{kind: 't', thread: "T-1", ver: 0, glyph: busy}, 0, false},
	} {
		var saved map[string]int
		m := New(context.Background(), Deps{
			Seen: func() (map[string]int, bool) { return map[string]int{"T-1": c.seen}, true },
			Saw:  func(got map[string]int) { saved = got },
			Tick: func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil },
		})
		m.synced = true
		c.r.title, c.r.project = "Refund webhook", "core-api"
		m.snap.secs[1] = []row{c.r}
		if got := m.unseen(c.r); got != c.bold {
			t.Errorf("%s: unseen %v, want %v", c.name, got, c.bold)
		}
		if got := strings.Contains(m.line(c.r, 40, 0, false), bold.String()+" core-api · Refund webhook"); got != c.bold {
			t.Errorf("%s: bold %v, want %v: %q", c.name, got, c.bold, m.line(c.r, 40, 0, false))
		}
		m.cur = 1
		m.key("enter")
		if c.bold && saved["T-1"] != c.r.ver || !c.bold && saved != nil {
			t.Errorf("%s: opening it kept %v", c.name, saved)
		}
		if m.unseen(c.r) {
			t.Errorf("%s: still unseen once opened", c.name)
		}
		if l := m.line(c.r, 40, 0, false); (c.r.glyph == done) != strings.Contains(l, faint.String()+" core-api · Refund webhook") {
			t.Errorf("%s: opened, faint only if done: %q", c.name, l)
		}
	}
}

// TestUnseenFirst: with nothing kept yet, the first sync takes all it
// lists as seen, and keeps that.
func TestUnseenFirst(t *testing.T) {
	var saved map[string]int
	m := New(context.Background(), Deps{
		Seen: func() (map[string]int, bool) { return nil, false },
		Saw:  func(got map[string]int) { saved = got },
		Tick: func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil },
	})
	var s snapshot
	s.secs[0] = []row{{kind: 't', thread: "T-1", ver: 2, glyph: done}}
	s.secs[1] = []row{{kind: 'R', thread: "T-2", seq: 1, ver: 1, glyph: needs}}
	m.Update(snapMsg{snapshot: s})
	if want := map[string]int{"T-1": 2, "T-2": 1}; !maps.Equal(saved, want) {
		t.Errorf("kept %v, want %v", saved, want)
	}
	for _, r := range m.rows() {
		if m.unseen(r) {
			t.Errorf("%s unseen after the first sync", r.thread)
		}
	}
}

// TestNeeds: Needs counts the rows that need me, the headings each
// section's; a row whose answer goes to my session spins and is not
// counted.
func TestNeeds(t *testing.T) {
	m := sidebar()
	if n := m.Needs(); n != 4 {
		t.Errorf("Needs = %d, want 4", n)
	}
	m.handing["T-4"] = 1
	if n := m.Needs(); n != 3 {
		t.Errorf("with T-4's answer going to my session, Needs = %d, want 3", n)
	}
	if r := m.state(m.snap.secs[0][3]); r.glyph != busy || r.full != "Going to your Claude" {
		t.Errorf("T-4 handed: %d %q", r.glyph, r.status)
	}
	if h := m.rows()[5].label; h != "OUTBOX (1)" {
		t.Errorf("heading %q, want OUTBOX (1)", h)
	}
	m.snap.secs[0], m.snap.secs[1] = nil, m.snap.secs[1][3:] // Taxes, done
	if h := m.rows()[0].label; h != "INBOX (0)" || m.Needs() != 0 {
		t.Errorf("heading %q, Needs %d, want INBOX (0), 0", h, m.Needs())
	}
	// The count is yellow while above 0.
	if l := m.line(m.rows()[0], 30, 0, false); l != bold.Styled("INBOX (0)") {
		t.Errorf("INBOX (0) drawn %q", l)
	}
	m.snap.secs[1] = []row{{kind: 'R', thread: "T-9", seq: 1, ver: 1, glyph: needs}}
	if l := m.line(m.rows()[0], 30, 0, false); l != bold.Styled("INBOX ")+yellow.Bold().Styled("(1)") {
		t.Errorf("INBOX (1) drawn %q", l)
	}
}

// TestAlert: a row that newly needs me gives one Alert, in rapt's words
// and the project's slug; the first sync only learns what needs me, and a
// row that still does gives none again. An answer my session did not take
// needs me then.
func TestAlert(t *testing.T) {
	m := New(context.Background(), Deps{Tick: func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil }})
	alerts := func(cmd tea.Cmd) (out []string) {
		var walk func(tea.Cmd)
		walk = func(c tea.Cmd) {
			if c == nil {
				return
			}
			switch msg := c().(type) {
			case tea.BatchMsg:
				for _, c := range msg {
					walk(c)
				}
			case Alert:
				out = append(out, msg.Alert())
			}
		}
		walk(cmd)
		return out
	}
	draft := row{kind: 'D', thread: "T-1", seq: 1, ver: 1, glyph: needs, status: "check and send", full: "Ready: check and send", project: "core-api"}
	answer := row{kind: 'A', thread: "T-2", seq: 2, ver: 2, glyph: needs, status: "deliver", full: "Answer arrived: deliver it to your Claude", project: "core-api"}
	req := row{kind: 'R', thread: "T-3", seq: 1, ver: 1, glyph: needs, status: "new", full: "New request: draft an answer", project: "checkout-web"}
	sync := func(out, in []row) []string {
		var s snapshot
		s.secs[0], s.secs[1] = out, in
		_, cmd := m.Update(snapMsg{snapshot: s})
		return alerts(cmd)
	}
	if got := sync([]row{draft}, nil); len(got) != 0 {
		t.Errorf("first sync alerted %q", got)
	}
	if got := sync([]row{draft}, []row{req}); strings.Join(got, "|") != "checkout-web: New request: draft an answer" {
		t.Errorf("a new request: %q", got)
	}
	if got := sync([]row{draft}, []row{req}); len(got) != 0 {
		t.Errorf("nothing new: %q", got)
	}
	m.handing["T-2"] = 2 // as route does while Answer runs
	if got := sync([]row{draft, answer}, []row{req}); len(got) != 0 {
		t.Errorf("an answer going to my session: %q", got)
	}
	_, cmd := m.Update(handed{"T-2", false})
	if got := alerts(cmd); strings.Join(got, "|") != "core-api: Answer arrived: deliver it to your Claude" {
		t.Errorf("an answer no session took: %q", got)
	}
}

// TestAttend: a row that newly needs me to act in rapt is told to my
// session (Deps.Attend) once per thread and seq: my draft, in the Outbox
// to send and in the Inbox as a reply, an answer to deliver, a request
// whose agent failed. A new request, one whose agent's draft is ready or
// that I stopped, is not; those two ring no bell either, and the first
// sync tells nothing.
func TestAttend(t *testing.T) {
	var told []Attention
	m := New(context.Background(), Deps{
		Tick:   func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil },
		Attend: func(_ context.Context, a Attention) { told = append(told, a) },
	})
	ended := func(thread, status string, stopped bool) *agent {
		a := &agent{thread: thread, seq: 1, end: clock, status: status, stopped: stopped, done: make(chan struct{})}
		close(a.done)
		return a
	}
	r := func(kind byte, thread string, seq int) row {
		return row{kind: kind, thread: thread, seq: seq, ver: seq, glyph: needs, status: "new", project: "core-api", other: "ada", mine: "core-api"}
	}
	sync := func(out, in []row) (alerts int) {
		var s snapshot
		s.secs[0], s.secs[1] = out, in
		_, cmd := m.Update(snapMsg{snapshot: s})
		var walk func(tea.Cmd)
		walk = func(c tea.Cmd) {
			if c == nil {
				return
			}
			switch msg := c().(type) {
			case tea.BatchMsg:
				for _, c := range msg {
					walk(c)
				}
			case Alert:
				alerts++
			}
		}
		walk(cmd)
		return alerts
	}
	sync([]row{r('D', "T-0", 1)}, nil)
	if len(told) != 0 {
		t.Fatalf("the first sync told %v", told)
	}
	m.agents = []*agent{ended("T-5", "failed: no draft", false), ended("T-6", "draft ready", false), ended("T-7", "stopped: by you", true)}
	out := []row{r('D', "T-0", 1), r('D', "T-1", 1), r('A', "T-2", 2)}
	in := []row{r('D', "T-3", 2), r('R', "T-4", 1), r('R', "T-5", 1), r('R', "T-6", 1), r('R', "T-7", 1)}
	if n := sync(out, in); n != 1 {
		t.Errorf("%d alerts, want 1", n)
	}
	want := []Attention{
		{Thread: "T-1", Need: "send", Seq: 1, Other: "ada", Project: "core-api", Mine: "core-api"},
		{Thread: "T-2", Need: "deliver", Seq: 2, Other: "ada", Project: "core-api", Mine: "core-api"},
		{Thread: "T-3", Need: "reply", Seq: 2, Other: "ada", Project: "core-api", Mine: "core-api"},
		{Thread: "T-5", Need: "stopped", Seq: 1, Other: "ada", Project: "core-api", Mine: "core-api"},
	}
	slices.SortFunc(told, func(a, b Attention) int { return strings.Compare(a.Thread, b.Thread) })
	if !slices.Equal(told, want) {
		t.Errorf("told %+v\nwant %+v", told, want)
	}
	// Gone and back, as a request whose agent runs again and fails again:
	// it rings again, but my session was told already.
	told = nil
	sync(out[:1], nil)
	if n := sync(out, in); n != 1 || len(told) != 0 {
		t.Errorf("again: %d alerts, told %+v", n, told)
	}
}
