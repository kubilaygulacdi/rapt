package inbox

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// TestUnseen: a row's title is bold while its latest state is new to me,
// until I open it; once opened its second line is faint, and so is a
// closed thread's title. What I opened is kept (Deps.Saw) and read again
// by a new session (Deps.Seen).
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
		{"a thread answered since", row{kind: 't', thread: "T-1", ver: 4, glyph: done, status: "in your Claude"}, 3, true},
		{"a reply given to my agent by itself", row{kind: 't', thread: "T-1", ver: 4, glyph: done, status: "with your agent"}, 3, true},
		{"my own request, waiting", row{kind: 't', thread: "T-1", ver: 0, glyph: busy, status: "waiting for Bora"}, 0, false},
		{"closed", row{kind: 't', thread: "T-1", ver: 2, glyph: done, status: "closed"}, 2, false},
	} {
		var saved map[string]int
		m := New(context.Background(), Deps{
			Seen: func() (map[string]int, bool) { return map[string]int{"T-1": c.seen}, true },
			Saw:  func(got map[string]int) { saved = got },
			Tick: func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil },
		})
		m.synced, m.closed = true, true
		c.r.title, c.r.project = "Refund webhook", "core-api"
		m.snap.secs[1] = []row{c.r}
		if got := m.unseen(c.r); got != c.bold {
			t.Errorf("%s: unseen %v, want %v", c.name, got, c.bold)
		}
		if l := m.line(c.r, 40, false); strings.Contains(l[0], bold.String()+" Refund webhook") != c.bold || strings.HasPrefix(l[1], faint.String()) == c.bold {
			t.Errorf("%s: bold %v, want %v: %q", c.name, !c.bold, c.bold, l)
		}
		m.cur = slices.IndexFunc(m.rows(), row.item)
		m.key("enter")
		if c.bold && saved["T-1"] != c.r.ver || !c.bold && saved != nil {
			t.Errorf("%s: opening it kept %v", c.name, saved)
		}
		if m.unseen(c.r) {
			t.Errorf("%s: still unseen once opened", c.name)
		}
		if l := m.line(c.r, 40, false); (c.r.status == "closed") != strings.Contains(l[0], faint.String()+" Refund webhook") || !strings.HasPrefix(l[1], faint.String()) {
			t.Errorf("%s: opened, its second line faint, its title faint only if closed: %q", c.name, l)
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

// TestNeeds: Needs counts the rows that need me, NEEDS YOU's heading
// too; a row whose answer goes to my session spins, is not counted, and
// waits: only a read puts it with my agent.
func TestNeeds(t *testing.T) {
	m := sidebar()
	if n := m.Needs(); n != 5 {
		t.Errorf("Needs = %d, want 5", n)
	}
	m.handing["T-4"] = 1
	if n := m.Needs(); n != 4 {
		t.Errorf("with T-4's answer going to my session, Needs = %d, want 4", n)
	}
	if r := m.state(m.snap.secs[0][3]); r.glyph != busy || r.full != "Going to your Claude" || m.group(m.snap.secs[0][3]) != gWaiting {
		t.Errorf("T-4 handed: %d %q", r.glyph, r.status)
	}
	if h := m.rows()[0].label; h != "NEEDS YOU (4)" {
		t.Errorf("heading %q, want NEEDS YOU (4)", h)
	}
	m.snap.secs[0], m.snap.secs[1] = nil, m.snap.secs[1][3:] // Taxes, done
	if h := m.rows()[0].label; h != "NEEDS YOU (0)" || m.Needs() != 0 {
		t.Errorf("heading %q, Needs %d, want NEEDS YOU (0), 0", h, m.Needs())
	}
	// The count is yellow while above 0.
	if l := m.line(m.rows()[0], 30, false); l[0] != bold.Styled("NEEDS YOU (0)") {
		t.Errorf("NEEDS YOU (0) drawn %q", l)
	}
	m.snap.secs[1] = []row{{kind: 'R', thread: "T-9", seq: 1, ver: 1, glyph: needs}}
	if l := m.line(m.rows()[0], 30, false); l[0] != bold.Styled("NEEDS YOU ")+yellow.Bold().Styled("(1)") {
		t.Errorf("NEEDS YOU (1) drawn %q", l)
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
// to send and in the Inbox as a reply, an answer to deliver. A request an
// older rapt asked is not, and the first sync tells nothing.
func TestAttend(t *testing.T) {
	var told []Attention
	m := New(context.Background(), Deps{
		Tick:   func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil },
		Attend: func(_ context.Context, a Attention) { told = append(told, a) },
	})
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
	out := []row{r('D', "T-0", 1), r('D', "T-1", 1), r('A', "T-2", 2)}
	in := []row{r('D', "T-3", 2), r('R', "T-4", 1)}
	if n := sync(out, in); n != 1 {
		t.Errorf("%d alerts, want 1", n)
	}
	want := []Attention{
		{Thread: "T-1", Need: "send", Seq: 1, Other: "ada", Project: "core-api", Mine: "core-api"},
		{Thread: "T-2", Need: "deliver", Seq: 2, Other: "ada", Project: "core-api", Mine: "core-api"},
		{Thread: "T-3", Need: "reply", Seq: 2, Other: "ada", Project: "core-api", Mine: "core-api"},
	}
	slices.SortFunc(told, func(a, b Attention) int { return strings.Compare(a.Thread, b.Thread) })
	if !slices.Equal(told, want) {
		t.Errorf("told %+v\nwant %+v", told, want)
	}
	// Gone and back: it rings again, but my session was told already.
	told = nil
	sync(out[:1], nil)
	if n := sync(out, in); n != 1 || len(told) != 0 {
		t.Errorf("again: %d alerts, told %+v", n, told)
	}
}

// TestLearnKeepsReplies: with nothing kept yet, the first sync takes what
// it lists as seen, but a reply to my document in an open thread: it
// stays bold, given to my agent by itself or not, before and after a
// restart, and its thread opens with the newest reply. A reply I answered
// since, a closed thread and a request an older rapt asked are seen. No
// alert rings for any.
func TestLearnKeepsReplies(t *testing.T) {
	at := time.Date(2026, 12, 3, 10, 4, 0, 0, time.UTC)
	doc := func(thread string, seq int, from string) message.Message {
		return message.Message{Thread: thread, Kind: message.KindDocument, Seq: seq, From: from, Created: at.Add(time.Duration(seq) * time.Minute),
			To: message.To{Project: "payments-api", Owners: []string{"emma"}}, Body: fmt.Sprintf("# Doc %d\n\n%s\n", seq, strings.Repeat("A line of it.\n", 40))}
	}
	threads := map[string]message.Thread{
		"T-a": {ID: "T-a", Messages: []message.Message{doc("T-a", 1, "alex"), doc("T-a", 2, "emma"), doc("T-a", 3, "emma")}},
		"T-g": {ID: "T-g", Messages: []message.Message{doc("T-g", 1, "alex"), doc("T-g", 2, "emma")}},
		"T-n": {ID: "T-n", Messages: []message.Message{doc("T-n", 1, "alex"), doc("T-n", 2, "emma"), doc("T-n", 3, "alex")}},
		"T-c": {ID: "T-c", State: message.StateClosed, Messages: []message.Message{doc("T-c", 1, "alex"), doc("T-c", 2, "emma"), {Thread: "T-c", Kind: message.KindClose, Seq: 3, From: "emma"}}},
		"T-r": {ID: "T-r", Messages: []message.Message{{Thread: "T-r", Kind: message.KindRequest, Seq: 1, From: "emma"}}},
	}
	snap := func() snapshot {
		s := snapshot{me: "alex", states: threads, views: map[string][]flow.Msg{}, panes: map[string]*pane{}}
		for id, th := range threads {
			for _, x := range th.Messages {
				s.views[id] = append(s.views[id], flow.Msg{Path: fmt.Sprint(id, "/", x.Seq), Sum: "s", Msg: x})
			}
		}
		s.secs[0] = []row{
			{kind: 't', thread: "T-a", ver: 3, glyph: needs, status: "replied", title: "Refund events", who: "Emma"},
			{kind: 't', thread: "T-g", ver: 2, glyph: done, status: "with your agent", title: "Webhooks", who: "Emma"},
			{kind: 't', thread: "T-n", ver: 2, glyph: busy, status: "waiting for Emma", title: "Answered", who: "Emma"},
			{kind: 't', thread: "T-c", ver: 3, glyph: done, status: "closed", title: "Closed", who: "Emma"},
		}
		s.secs[1] = []row{{kind: 'R', thread: "T-r", seq: 1, ver: 1, glyph: needs, status: "asked", title: "Old", who: "Emma"}}
		return s
	}
	var kept map[string]int // seen.json: nil, nothing kept
	start := func() (*Model, tea.Cmd) {
		m := New(context.Background(), Deps{
			Seen: func() (map[string]int, bool) { return maps.Clone(kept), kept != nil },
			Saw: func(got map[string]int) {
				if kept == nil {
					kept = map[string]int{}
				}
				maps.Copy(kept, got)
			},
			Now:  func() time.Time { return at.Add(time.Hour) },
			Tick: func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil },
		})
		m.SetSize(30, 40)
		_, cmd := m.Update(snapMsg{snapshot: snap()})
		return m, cmd
	}
	m, cmd := start()
	if want := map[string]int{"T-a": 2, "T-g": 1, "T-n": 2, "T-c": 3, "T-r": 1}; !maps.Equal(kept, want) {
		t.Fatalf("kept %v, want %v", kept, want)
	}
	if run(cmd); m.needing == nil {
		t.Fatal("the first sync learned nothing of what needs me")
	}
	for _, c := range []struct {
		thread string
		bold   bool
	}{{"T-a", true}, {"T-g", true}, {"T-n", false}, {"T-c", false}, {"T-r", false}} {
		i := slices.IndexFunc(m.rows(), func(r row) bool { return r.thread == c.thread })
		if i < 0 && c.thread == "T-c" {
			continue // folded under CLOSED
		}
		if got := m.unseen(m.rows()[i]); got != c.bold {
			t.Errorf("%s: unseen %v, want %v", c.thread, got, c.bold)
		}
	}
	// A restart without opening: still bold.
	m, _ = start()
	i := slices.IndexFunc(m.rows(), func(r row) bool { return r.thread == "T-a" })
	if !m.unseen(m.rows()[i]) {
		t.Fatal("after a restart, Emma's reply reads as seen")
	}
	// Opening it shows Emma's newest reply, then it is seen.
	m.cur = i
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if l := strings.Split(ansi.Strip(m.View().Content), "\n"); !strings.HasPrefix(l[3], "▸ You · Doc 1") || !strings.HasPrefix(l[4], "▸ emma · Doc 2 · unread") || !strings.HasPrefix(l[6], "── emma · document") || l[7] != "Doc 3" {
		t.Errorf("opened at:\n%s", strings.Join(l[:9], "\n"))
	}
	if kept["T-a"] != 3 {
		t.Errorf("opened: kept %d, want 3", kept["T-a"])
	}
}
