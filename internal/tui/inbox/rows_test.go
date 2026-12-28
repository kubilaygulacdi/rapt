package inbox

import (
	"cmp"
	"context"
	"errors"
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
// left to me; with none named, that it is not finished. Edit finishes it
// in my editor.
func TestUnfinished(t *testing.T) {
	ans := func(body string) message.Message {
		return message.Message{Kind: message.KindAnswer, Thread: "T-1", Body: body}
	}
	for _, c := range []struct {
		body         string
		status, full string
	}{
		{"**A1.** [answered] x\n\n**A6.** [needs_human]\nTODO(rapt) A6: the agent's note: n\n", "answer Q6", "Q6 needs your answer"},
		{"**A2.** [by_human]\n\n**A6.** [needs_human]\n", "answer Q2, Q6", "Q2 and Q6 need your answer"},
		{"TODO(rapt): the run stopped.\n**A1.** [by_human] mine\n", "finish answer", "Your answer is not finished"},
	} {
		if s, f := unfinished(ans(c.body)); s != c.status || f != c.full {
			t.Errorf("%q: %q %q, want %q %q", c.body, s, f, c.status, c.full)
		}
	}
	pending := fmt.Errorf("prepare: %w: run 'rapt approve --edit T-1'", flow.ErrPending)
	for body, want := range map[string]string{
		"**A6.** [needs_human]\n":        "Q6 needs your answer: choose Edit in its actions to finish it in your editor.",
		"TODO(rapt): the run stopped.\n": "Your answer is not finished: choose Edit in its actions to finish it in your editor.",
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
// answered; in For me three requests older rapts asked, read only, and
// one answered. Their latest activity (row.at) orders
// them, newest first: T-5, T-8, T-6, T-7 in the Inbox, T-2, T-3, T-1, T-4
// in the Outbox.
func sidebar() *Model {
	m := New(context.Background(), Deps{Now: func() time.Time { return clock.Add(10 * time.Minute) }})
	m.synced, m.focused = true, true
	age := map[string]int{"T-5": 8, "T-8": 7, "T-6": 6, "T-7": 5, "T-2": 4, "T-3": 3, "T-1": 2, "T-4": 1}
	r := func(kind byte, thread, title, who string, glyph int, status, full string) row {
		return row{kind: kind, at: clock.Add(time.Duration(age[thread]) * time.Minute), thread: thread, seq: 1, title: title, who: who, project: "core-api", glyph: glyph, status: status, full: full}
	}
	m.snap.secs[0] = []row{
		r('t', "T-1", "Order export", "Bora", done, "in your Claude", "In your Claude"),
		r('t', "T-2", "Refund webhook", "Bora", busy, "waiting for Bora", "At Bora's side: waiting for the answer"),
		r('D', "T-3", "Payment retries", "Bora", needs, "check and send", "Ready: check and send"),
		r('A', "T-4", "Refund states for the refund page", "Bora", needs, "deliver", "Answer arrived: deliver it to your Claude"),
	}
	m.snap.secs[1] = []row{
		r('R', "T-5", "Refund page", "Ada", needs, "asked", "Ada used the old format. Both need v0.2+ for new documents."),
		r('R', "T-6", "Order ids", "Ada", needs, "asked", "Ada used the old format. Both need v0.2+ for new documents."),
		r('R', "T-7", "Coupons", "Ada", needs, "asked", "Ada used the old format. Both need v0.2+ for new documents."),
		r('t', "T-8", "Taxes", "Ada", done, "answered", "You answered it"),
	}
	return m
}

// TestRows: the rows go by where each thread stands for me, NEEDS YOU,
// WAITING, WITH AGENT, each heading with its count, newest first within
// it, whoever opened the thread. A thread is two lines: its glyph (●
// yellow needs me, ○ waiting, ◉ green with my agent) and title, then
// what happens next, the other person and its age. The selected row is
// reversed, both lines, its actions button ⋯ last on its first.
func TestRows(t *testing.T) {
	m := sidebar()
	m.SetSize(120, 24)
	m.cur = 4 // Payment retries
	lines := strings.Split(m.View().Content, "\n")
	want := []string{
		"NEEDS YOU (5)",
		" ● Refund page",
		"   Old format · Ada · 2m",
		" ● Order ids",
		"   Old format · Ada · 4m",
		" ● Coupons",
		"   Old format · Ada · 5m",
		" ● Payment retries                            ⋯",
		"   Approve draft · Bora · 7m",
		" ● Refund states for the refund page",
		"   Deliver answer · Bora · 9m",
		"WAITING (2)",
		" ○ Taxes",
		"   You answered · Ada · 3m",
		" ○ Refund webhook",
		"   Waiting for Bora · 6m",
		"WITH AGENT (1)",
		" ◉ Order export",
		"   With agent · Bora · 8m",
	}
	for i, w := range want {
		row, _, _ := strings.Cut(lines[i], "│")
		if got := strings.TrimRight(ansi.Strip(row), " "); got != w {
			t.Errorf("line %d = %q, want %q", i, got, w)
		}
	}
	for i, glyph := range map[int]string{7: yellow.Reverse(true).Styled("●"), 9: yellow.Styled("●"), 17: green.Styled("◉")} {
		if !strings.Contains(lines[i], glyph) {
			t.Errorf("line %d lacks the glyph %q: %q", i, glyph, lines[i])
		}
	}
	for i, l := range lines[:19] {
		if rev := strings.HasPrefix(l, "\x1b[7m") || strings.HasPrefix(l, "\x1b[2;7m"); rev != (i == 7 || i == 8) {
			t.Errorf("line %d reversed %v: %q", i, rev, l)
		}
	}
	if th, _ := m.Selected(); th != "T-3" {
		t.Errorf("selected %s, want T-3", th)
	}
	// The details beside them: what happens next, then its projects.
	if right := ansi.Strip(lines[1]); !strings.Contains(right, "│core-api") {
		t.Errorf("no projects in the details: %q", right)
	}

	// Only a handoff spins, and a tick turns it; a thread waiting for the
	// other side does not.
	for _, sec := range m.snap.secs[:2] {
		for i := range sec {
			if sec[i].thread == "T-1" {
				sec[i].give = 2
			}
		}
	}
	m.giving["T-1"] = &giving{h: Handover{Thread: "T-1", Seq: 2}}
	m.ticked()
	turned := ansi.Strip(m.View().Content)
	if !strings.Contains(turned, " ⠙ Order export") || !strings.Contains(turned, "Connecting to agent… · Bora") || !strings.Contains(turned, " ○ Refund webhook") {
		t.Errorf("after a turn:\n%s", turned)
	}
}

// TestRowsNarrow: in the workspace's 30-column sidebar both lines fit,
// the title cut first, never the age; below the rows, the selected row's
// details: what happens next in full and its projects.
func TestRowsNarrow(t *testing.T) {
	m := sidebar()
	m.SetSize(30, 30)
	m.cur = 2 // Order ids, asked by an older rapt
	v := ansi.Strip(m.View().Content)
	for _, w := range []string{
		"NEEDS YOU (5)                 \n",
		" ● Order ids                ⋯ \n   Old format · Ada · 4m      \n",
		" ● Refund states for the r…   \n   Deliver answer · Bora · 9m \n",
		"WAITING (2)                   \n",
		"Ada used the old format. Both\nneed v0.2+ for new documents.\n",
		"synced 00:00:00 · ↑↓ select ·\nenter open · m actions · ?\nkeys",
	} {
		if !strings.Contains(v, w) {
			t.Errorf("the sidebar lacks %q:\n%s", w, v)
		}
	}
	for _, l := range strings.Split(v, "\n") {
		if ansi.StringWidth(l) > 30 {
			t.Errorf("a line wider than 30: %q", l)
		}
	}
}

// TestRowsKeep: the selection stays on its thread when the rows' order
// changes: a sync that brings newer messages moves those threads up, and
// a handoff that starts or ends moves its row to another group, the
// selection with it, whether the handoff worked or not.
func TestRowsKeep(t *testing.T) {
	m := sidebar()
	m.deps.Tick = func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil }
	m.SetSize(30, 30)
	m.cur = 3 // Coupons, the oldest request
	if th, _ := m.Selected(); th != "T-7" {
		t.Fatalf("selected %s, want T-7", th)
	}
	s := m.snap
	s.secs = [3][]row{slices.Clone(m.snap.secs[0]), slices.Clone(m.snap.secs[1])}
	for i, r := range s.secs[1] {
		switch r.thread {
		case "T-6":
			s.secs[1][i].at = clock.Add(time.Hour)
		case "T-7":
			s.secs[1][i].at = clock.Add(30 * time.Minute)
		}
	}
	m.Update(snapMsg{snapshot: s})
	if th, _ := m.Selected(); th != "T-7" || m.cur != 2 {
		t.Fatalf("after a sync, selected %s at %d, want T-7 at 2, below T-6:\n%s", th, m.cur, ansi.Strip(m.View().Content))
	}

	// An answer my session takes, or does not: its row waits while it
	// goes, then back, the selection on it.
	sel := func() string { th, _ := m.Selected(); return th }
	m.cur = slices.IndexFunc(m.rows(), func(r row) bool { return r.thread == "T-4" })
	m.handing["T-4"] = 1
	m.keep(m.snap.secs[0][3])
	if sel() != "T-4" || m.group(m.selected()) != gWaiting {
		t.Fatalf("handing: selected %s", sel())
	}
	m.Update(handed{"T-4", false})
	if sel() != "T-4" || m.group(m.selected()) != gNeeds {
		t.Errorf("not taken: selected %s, group %d", sel(), m.group(m.selected()))
	}
	m.handing["T-4"] = 1
	m.keep(m.snap.secs[0][3])
	m.Update(handed{"T-4", true})
	if sel() != "T-4" {
		t.Errorf("taken: selected %s", sel())
	}
}

// TestGroups: a row's group is where its thread stands for me now, by its
// state: a handoff under way, or one waiting for my agent's read, waits,
// only a read document is with my agent, a closed thread CLOSED, a
// legacy thread I answered waits for the other side, one whose answers
// are in my Claude is with my agent.
func TestGroups(t *testing.T) {
	m := sidebar()
	for _, c := range []struct {
		r    row
		out  bool
		want int
	}{
		{row{kind: 'D', glyph: needs, status: "not sent yet"}, true, gNeeds},
		{row{kind: 't', glyph: needs, status: "replied"}, true, gNeeds},
		{row{kind: 't', glyph: busy, status: "waiting for Bora"}, true, gWaiting},
		{row{kind: 't', glyph: done, status: "with your agent"}, false, gAgent},
		{row{kind: 't', glyph: done, status: "in your Claude"}, true, gAgent},
		{row{kind: 't', glyph: done, status: "answered in part"}, true, gAgent},
		{row{kind: 't', glyph: done, status: "answered in part"}, false, gWaiting},
		{row{kind: 't', glyph: done, status: "answered"}, false, gWaiting},
		{row{kind: 't', glyph: busy, status: "not answered"}, false, gWaiting},
		{row{kind: 't', glyph: done, status: "closed"}, true, gClosed},
		{row{kind: 't', thread: "T-9", give: 2, glyph: needs, status: "replied"}, true, gNeeds},
	} {
		c.r.out = c.out
		if g := m.group(c.r); g != c.want {
			t.Errorf("%q, out %v: group %d, want %d", c.r.status, c.out, g, c.want)
		}
	}
	m.replying["T-9"] = 2
	if g := m.group(row{kind: 't', thread: "T-9", give: 2, glyph: needs, status: "replied"}); g != gWaiting {
		t.Errorf("a reply going to my Claude: group %d, want WAITING", g)
	}
	delete(m.replying, "T-9")
	// A document given, or delivered by itself, waits until its read; a
	// failed one needs me; only a receipt puts it with my agent.
	now := m.now()
	for _, c := range []struct {
		r    row
		want int
		next string
	}{
		{row{kind: 't', thread: "T-9", give: 2, given: true, pending: true, grant: now}, gWaiting, "Waiting for agent…"},
		{row{kind: 't', thread: "T-9", give: 2, given: true, pending: true, grant: now.Add(-readFor)}, gNeeds, "Delivery failed · Retry"},
		{row{kind: 't', thread: "T-9", give: 2, given: true, read: true, glyph: done, status: "with your agent"}, gAgent, "With agent"},
	} {
		if g, n := m.group(c.r), m.state(c.r); g != c.want || !strings.HasPrefix(m.second(n, 40), c.next) {
			t.Errorf("%+v: group %d, %q; want %d, %q", c.r, g, m.second(n, 40), c.want, c.next)
		}
	}
	m.giving["T-9"] = &giving{h: Handover{Thread: "T-9", Seq: 2}}
	if r := (row{kind: 't', thread: "T-9", give: 2, glyph: needs, status: "new"}); m.group(r) != gWaiting || m.state(r).status != "connecting" {
		t.Errorf("connecting: group %d, status %q", m.group(r), m.state(r).status)
	}
}

// TestNewestFirst: a thread's latest activity is its newest message on
// the hub or draft of mine, and the rows of a group go by it, newest on
// top, whatever their thread id.
func TestNewestFirst(t *testing.T) {
	at := func(min int) time.Time { return clock.Add(time.Duration(min) * time.Minute) }
	msg := func(thread string, seq, min int) message.Message {
		return message.Message{Thread: thread, Seq: seq, Created: at(min)}
	}
	threads := []message.Thread{
		{ID: "T-a", Messages: []message.Message{msg("T-a", 1, 1)}},
		{ID: "T-b", Messages: []message.Message{msg("T-b", 1, 2), msg("T-b", 2, 9)}}, // an answer arrived last
		{ID: "T-c", Messages: []message.Message{msg("T-c", 1, 5)}},
	}
	ds := []message.Message{msg("T-a", 2, 7), msg("T-new", 1, 8)} // my draft answer in T-a, and a new request's draft
	if got, want := activity(threads, ds), map[string]time.Time{"T-a": at(7), "T-b": at(9), "T-c": at(5), "T-new": at(8)}; !maps.Equal(got, want) {
		t.Errorf("activity = %v, want %v", got, want)
	}
	m := New(context.Background(), Deps{Now: func() time.Time { return clock }})
	m.synced = true
	m.snap.secs[0] = []row{
		{kind: 't', thread: "T-w", title: "Old wait", glyph: busy, status: "waiting for Bora", at: at(1)},
		{kind: 'D', thread: "T-a", title: "Older", glyph: needs, at: at(7)},
	}
	m.snap.secs[1] = []row{
		{kind: 'R', thread: "T-z", title: "New", glyph: needs, at: at(3)},
		{kind: 'R', thread: "T-m", title: "Mid", glyph: needs, at: at(2)},
		{kind: 't', thread: "T-b", title: "Newest", glyph: busy, status: "waiting for Ada", at: at(9)},
	}
	var got []string
	for _, r := range m.rows() {
		got = append(got, cmp.Or(r.thread, r.label))
	}
	if want := []string{"NEEDS YOU (3)", "T-a", "T-z", "T-m", "WAITING (2)", "T-b", "T-w"}; !slices.Equal(got, want) {
		t.Errorf("the rows go %v, want %v", got, want)
	}
}

// TestClosed: CLOSED is folded, its heading counting its threads; Enter
// or a click on it opens it, and again folds it. A selected thread that
// closes on a sync opens it: the selection stays on its thread.
func TestClosed(t *testing.T) {
	m := sidebar()
	m.deps.Tick = func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil }
	m.SetSize(40, 40)
	m.snap.secs[0] = append(m.snap.secs[0], row{kind: 't', thread: "T-c", seq: 1, title: "Old one", who: "Bora", glyph: done, status: "closed", full: "Closed", at: clock})
	labels := func() (out []string) {
		for _, r := range m.rows() {
			out = append(out, cmp.Or(r.thread, r.label))
		}
		return out
	}
	if got := labels(); !slices.Equal(got[len(got)-1:], []string{"▸ CLOSED (1)"}) {
		t.Fatalf("rows %v", got)
	}
	m.cur = len(m.rows()) - 1
	m.key("enter")
	if got := labels(); !slices.Equal(got[len(got)-2:], []string{"▾ CLOSED (1)", "T-c"}) || !strings.Contains(ansi.Strip(m.View().Content), " ✓ Old one") {
		t.Fatalf("opened: %v", got)
	}
	// A click on the heading folds it again.
	body := m.h - len(m.foot())
	off := offsets(m.rows())
	m.Update(tea.MouseClickMsg{X: 3, Y: off[m.cur] - m.top(body), Button: tea.MouseLeft})
	if m.closed {
		t.Fatal("a click on ▾ CLOSED did not fold it")
	}
	// The selected thread closes: CLOSED opens on it.
	m.cur = slices.IndexFunc(m.rows(), func(r row) bool { return r.thread == "T-2" })
	s := m.snap
	s.secs = [3][]row{slices.Clone(m.snap.secs[0]), slices.Clone(m.snap.secs[1])}
	s.secs[0][1].glyph, s.secs[0][1].status, s.secs[0][1].full = done, "closed", "Closed"
	m.Update(snapMsg{snapshot: s})
	if th, _ := m.Selected(); th != "T-2" || !m.closed {
		t.Errorf("closed on a sync: selected %s, CLOSED open %v", th, m.closed)
	}
}

// TestRowsMouse: a click on either line of a row selects and opens it;
// on the selected row's ⋯ (its first line) it opens the menu below the
// row; a right click on its second line opens its menu, and m opens it
// below the row. The selected row clicked again keeps where its reading
// screen was.
func TestRowsMouse(t *testing.T) {
	m := sidebar()
	m.deps.Tick = func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil }
	m.SetSize(30, 30)
	m.cur = 1
	click := func(x, y int, b tea.MouseButton) { m.Update(tea.MouseClickMsg{X: x, Y: y, Button: b}) }
	click(5, 4, tea.MouseLeft) // Order ids' second line
	if th, _ := m.Selected(); th != "T-6" || !m.thread {
		t.Fatalf("a click on a second line: selected %s, open %v", th, m.thread)
	}
	m.thread = false
	click(27, 3, tea.MouseLeft) // its ⋯
	if m.menu == nil || m.menu.thread != "T-6" || m.menu.y != 5 {
		t.Fatalf("⋯: menu %+v", m.menu)
	}
	m.menu = nil
	click(27, 4, tea.MouseLeft) // the second line under ⋯: the row, not its menu
	if m.menu != nil || !m.thread {
		t.Errorf("under ⋯: menu %v, open %v", m.menu, m.thread)
	}
	m.thread = false
	click(5, 8, tea.MouseRight) // Payment retries' second line
	if th, _ := m.Selected(); th != "T-3" || m.menu == nil || m.menu.thread != "T-3" {
		t.Fatalf("a right click: selected %s, menu %+v", th, m.menu)
	}
	m.menu = nil
	m.key("m")
	if m.menu == nil || m.menu.y != 9 {
		t.Errorf("m: menu %+v, want below the row", m.menu)
	}
	m.menu = nil
	m.scroll = 5
	click(5, 7, tea.MouseLeft)
	if m.scroll != 0 || !m.thread { // opened again: where every open starts
		t.Errorf("the selected row clicked again: scroll %d, want 0", m.scroll)
	}
}

// TestRowsScroll: the selected row and the one after it show whole, the
// rows scrolling with the selection; a line maps back to its row (rowAt).
func TestRowsScroll(t *testing.T) {
	m := sidebar()
	m.SetSize(30, 10) // 8 lines of rows
	m.cur = 10        // Order export, the last
	v := ansi.Strip(m.View().Content)
	if !strings.Contains(v, " ◉ Order export") || !strings.Contains(v, "With agent · Bora") || strings.Contains(v, "Refund page") {
		t.Errorf("scrolled to the last row:\n%s", v)
	}
	m.cur = 1
	if v := ansi.Strip(m.View().Content); !strings.HasPrefix(v, "NEEDS YOU (5)") {
		t.Errorf("back at the top:\n%s", v)
	}
	if n, sub := rowAt(m.rows(), 0, 4); n != 2 || sub != 1 {
		t.Errorf("line 4 is row %d, line %d, want 2, 1", n, sub)
	}
}

// TestSpinTick: the spinners turn every SpinEvery while a handoff runs,
// one tick at a time, and not at all while threads only wait.
func TestSpinTick(t *testing.T) {
	m := sidebar()
	var got []time.Duration
	m.deps.Tick = func(d time.Duration, _ func(time.Time) tea.Msg) tea.Cmd { got = append(got, d); return nil }
	m.spinTick() // T-2 waits for Bora: no spinner
	m.handing["T-4"] = 1
	m.spinTick()
	m.spinTick() // one at a time
	if want := []time.Duration{SpinEvery}; !slices.Equal(got, want) {
		t.Errorf("ticks %v, want %v", got, want)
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

// TestSecond: a row's second line is what happens next, the other person
// unless named already, and its age, never cut; a long name is cut before
// the words around it.
func TestSecond(t *testing.T) {
	m := sidebar()
	now := m.now()
	failed := row{status: "delivery failed", who: "Emma", with: "Emma", num: flow.Number{With: "alex/emma", N: 12}, at: now.Add(-7 * time.Minute)}
	for _, c := range []struct {
		r    row
		w    int
		want string
	}{
		{row{status: "not sent yet", who: "Alex", at: now.Add(-5 * time.Minute)}, 27, "Approve draft · Alex · 5m"},
		{row{status: "replied", who: "Emma", at: now.Add(-2 * time.Minute)}, 27, "Emma replied · 2m"},
		{row{status: "replied", who: "Bartholomew Longname-Smith", at: now.Add(-2 * time.Minute)}, 27, "Bartholomew L… replied · 2m"},
		{row{status: "note", who: "Bora", lead: "Bartholomew Longname-Smith", at: now.Add(-3 * time.Hour)}, 27, "Bartholo… wrote a note · 3h"},
		{row{status: "waiting for Bartholomew Longname-Smith", who: "Bartholomew Longname-Smith", at: now.Add(-50 * time.Second)}, 27, "Waiting for Bartholo… · now"},
		{row{status: "with your agent", who: "Bartholomew Longname", at: now.Add(-49 * time.Hour)}, 27, "With agent · Bartholo… · 2d"},
		{row{status: "closed", who: "Ada", at: now.Add(-400 * 24 * time.Hour)}, 40, "Closed · Ada · 1y"},
		{row{status: "deliver", at: now}, 40, "Deliver answer · now"},
		// A document on its way to my agent: its words whole first, then
		// its age, then the other person; short words when narrower.
		{row{status: "delivery failed", who: "Emma", at: now.Add(-7 * time.Minute)}, 27, "Delivery failed · Retry"},
		{row{status: "delivery failed", who: "Emma", at: now.Add(-7 * time.Minute)}, 28, "Delivery failed · Retry · 7m"},
		{row{status: "delivery failed", who: "Emma", at: now.Add(-7 * time.Minute)}, 40, "Delivery failed · Retry · Emma · 7m"},
		{row{status: "delivery failed", who: "Emma", at: now.Add(-7 * time.Minute)}, 22, "Failed · Retry · 7m"},
		{row{status: "delivery failed", who: "Emma", at: now.Add(-7 * time.Minute)}, 15, "Failed · Retry"},
		{row{status: "agent to read", who: "Bartholomew Longname-Smith", at: now.Add(-7 * time.Minute)}, 27, "Waiting for agent… · 7m"},
		{row{status: "agent to read", who: "Emma", at: now.Add(-7 * time.Minute)}, 30, "Waiting for agent… · Emma · 7m"},
		{row{status: "agent to read", who: "Emma", at: now.Add(-7 * time.Minute)}, 16, "Waiting… · 7m"},
		{row{status: "connecting", who: "Emma", at: now.Add(-7 * time.Minute)}, 27, "Connecting to agent… · 7m"},
		{row{status: "connecting", who: "Emma", at: now.Add(-7 * time.Minute)}, 19, "Connecting… · 7m"},
		// Its number stays as long as it fits beside those words: with the
		// name cut, then alone; the words are never cut for it.
		{failed, 30, "Emma #12 · failed · Retry · 7m"},
		{failed, 25, "Emma #12 · failed · Retry"},
		{failed, 23, "E… #12 · failed · Retry"},
		{failed, 22, "#12 · Failed · Retry"},
		{failed, 20, "#12 · Failed · Retry"},
		{failed, 19, "Failed · Retry"},
		{failed, 14, "Failed · Retry"},
		// An answer to deliver, mine sent after it.
		{row{kind: 'A', status: "deliver", with: "Bora", num: flow.Number{With: "ada/bora", N: 3}, about: flow.Number{With: "ada/bora", N: 2}, at: now}, 40, "Bora #2 · deliver answer · now"},
		{row{kind: 'A', status: "deliver correction", with: "Bora", num: flow.Number{With: "ada/bora", N: 4}, about: flow.Number{With: "ada/bora", N: 3}, at: now}, 40, "Bora #3 · deliver correction · now"},
	} {
		if got := m.second(c.r, c.w); got != c.want || ansi.StringWidth(got) > c.w {
			t.Errorf("%q at %d: %q, want %q", c.r.status, c.w, got, c.want)
		}
	}
	if age(time.Time{}, now) != "" || age(now.Add(time.Hour), now) != "now" {
		t.Error("no time, or one ahead of the clock")
	}
}

// TestDocuments: a thread of documents with no draft of mine says what
// happens next for me, by its latest message of any kind: closed; mine,
// waiting for their reply; their note, their first document, or their
// reply to mine, which needs me.
func TestDocuments(t *testing.T) {
	to := message.To{Project: "core-api", Owners: []string{"bora"}}
	doc := func(seq int, from string) message.Message {
		return message.Message{Kind: message.KindDocument, Seq: seq, From: from, To: to}
	}
	name := func(h string) string { return map[string]string{"ada": "Ada", "bora": "Bora"}[h] }
	for _, c := range []struct {
		me           string
		msgs         []message.Message
		state        message.State
		glyph        int
		status, full string
	}{
		{"ada", []message.Message{doc(1, "ada")}, message.StateOpen, busy, "waiting for Bora", "Sent · waiting for Bora's reply"},
		{"bora", []message.Message{doc(1, "ada")}, message.StateOpen, needs, "new", "New document from Ada"},
		{"ada", []message.Message{doc(1, "ada"), doc(2, "bora")}, message.StateOpen, needs, "replied", "Bora replied"},
		{"bora", []message.Message{doc(1, "ada"), doc(2, "bora")}, message.StateOpen, busy, "waiting for Ada", "Sent · waiting for Ada's reply"},
		{"bora", []message.Message{doc(1, "ada"), doc(2, "bora"), doc(3, "ada")}, message.StateOpen, needs, "replied", "Ada replied"},
		{"ada", []message.Message{doc(1, "ada"), {Kind: message.KindClose, Seq: 2, From: "bora"}}, message.StateClosed, done, "closed", "Closed"},
		{"ada", []message.Message{doc(1, "ada"), {Kind: message.KindNote, Seq: 2, From: "bora"}}, message.StateOpen, needs, "note", "Bora wrote a note"},
		{"ada", []message.Message{doc(1, "ada"), doc(2, "bora"), {Kind: message.KindNote, Seq: 3, From: "ada"}}, message.StateOpen, busy, "waiting for Bora", "Sent · waiting for Bora's reply"},
		{"bora", []message.Message{doc(1, "ada"), {Kind: message.KindNote, Seq: 2, From: "ada"}}, message.StateOpen, needs, "note", "Ada wrote a note"},
	} {
		th := message.Thread{Messages: c.msgs, State: c.state}
		if g, s, f := documents(th, c.me, name, false); g != c.glyph || s != c.status || f != c.full {
			t.Errorf("%s, %d messages: %d %q %q, want %d %q %q", c.me, len(c.msgs), g, s, f, c.glyph, c.status, c.full)
		}
		// Given to my agent: their latest document no longer needs me.
		want := [3]any{c.glyph, c.status, c.full}
		if last := c.msgs[len(c.msgs)-1]; c.glyph == needs && last.Kind == message.KindDocument {
			want = [3]any{done, "with your agent", "With your agent"}
		}
		if g, s, f := documents(th, c.me, name, true); [3]any{g, s, f} != want {
			t.Errorf("given, %s, %d messages: %d %q %q, want %v", c.me, len(c.msgs), g, s, f, want)
		}
	}
	var s snapshot
	th := message.Thread{Messages: []message.Message{doc(1, "ada"), doc(2, "bora")}}
	th.Messages[0].Body, th.Messages[1].Body = "# Refund webhook\n", "# Re\n"
	for _, c := range []struct {
		me  string
		x   message.Message
		out string
	}{
		{"bora", th.Messages[0], "New document from ada: Refund webhook"},
		{"ada", th.Messages[1], "bora replied: Refund webhook"},
		{"ada", th.Messages[0], "Your document to bora was sent"},
	} {
		if got := s.notice(th, c.x, c.me); got != c.out {
			t.Errorf("notice = %q, want %q", got, c.out)
		}
	}
}

// TestReadAhead: a document my agent read before me needs me until I open
// it on the reading screen, my reply after it or a newer one on its way to
// my agent or not, its words whole beside a name in a sidebar 30 columns
// wide; then it is with my agent. What seen.json says of the thread does
// not count, nor other bytes at its path. A row that needs me for a newer
// reply, a note or a failed delivery keeps its words, and says so in full.
func TestReadAhead(t *testing.T) {
	const ahead, agent = "agent read it", "with your agent"
	const full, too = "Your agent read ada's document before you: open it to read it too", " · your agent read an earlier document before you"
	const unread = " · the Claude that drafted in this thread has not read the latest reply"
	for _, c := range []struct {
		name         string
		r            row
		ahead        []int // the seqs my agent read at its call, not given
		opened       int   // I opened the documents up to it
		seen         int   // what seen.json says
		status       string
		group        int
		second, full string
	}{
		{"not opened", row{glyph: needs, status: "new", give: 1, traced: true}, []int{1}, 0, 0, ahead, gNeeds, "Agent read it · Ada · 5m", full},
		{"not opened, seen", row{glyph: needs, status: "new", give: 1, traced: true}, []int{1}, 0, 9, ahead, gNeeds, "Agent read it · Ada · 5m", full},
		{"opened", row{glyph: needs, status: "new", give: 1, traced: true}, []int{1}, 1, 1, agent, gAgent, "With agent · Ada · 5m", "With your agent"},
		{"replied since", row{glyph: busy, status: "waiting for Ada", give: 1, traced: true}, []int{1}, 0, 2, ahead, gNeeds, "Agent read it · Ada · 5m", full},
		{"replied since, opened", row{glyph: busy, status: "waiting for Ada", give: 1, traced: true}, []int{1}, 1, 2, "waiting for Ada", gWaiting, "", ""},
		{"a newer one it did not read", row{glyph: needs, status: "replied", full: "Ada replied", give: 3}, []int{1}, 0, 0, "replied", gNeeds, "", "Ada replied" + too},
		{"a newer one on its way", row{glyph: busy, status: "agent to read", give: 3, given: true, arrived: true, pending: true, grant: clockNow}, []int{2}, 1, 3, ahead, gNeeds, "Agent read it · Ada · 5m", full},
		{"a newer one it read", row{glyph: done, status: agent, give: 3, given: true, arrived: true, read: true}, []int{2}, 1, 3, ahead, gNeeds, "Agent read it · Ada · 5m", full},
		{"a newer one that failed", row{give: 3, given: true, arrived: true, pending: true}, []int{2}, 1, 3, "delivery failed", gNeeds, "", "Your agent did not read it: choose Retry" + too},
		{"a note after it", row{glyph: needs, status: "note", full: "Ada wrote a note", give: 1, traced: true}, []int{1}, 0, 0, "note", gNeeds, "", "Ada wrote a note" + too},
		{"given since", row{status: "agent to read", give: 1, traced: true, given: true, pending: true, grant: clockNow}, nil, 0, 0, "agent to read", gWaiting, "", ""},
		{"given since, not read", row{give: 1, traced: true, given: true, pending: true}, nil, 0, 1, "delivery failed", gNeeds, "", "Your agent read it before, but not since you gave it: choose Retry"},
		{"came back by itself, not read there", row{give: 1, traced: true, given: true, arrived: true, pending: true}, []int{1}, 1, 1, agent, gAgent, "With agent · Ada · 5m", "With your agent" + unread},
		{"and not opened", row{give: 1, traced: true, given: true, arrived: true, pending: true}, []int{1}, 0, 1, ahead, gNeeds, "Agent read it · Ada · 5m", full + unread},
		{"closed", row{glyph: done, status: "closed"}, []int{1}, 0, 0, "closed", gClosed, "", ""},
	} {
		m := sidebar()
		m.deps.Now = func() time.Time { return clockNow }
		m.deps.Hand = func(context.Context, Handover) (string, string) { return "", "" }
		c.r.kind, c.r.thread, c.r.ver, c.r.who, c.r.from, c.r.at = 't', "T-9", c.r.give, "Ada", "ada", clockNow.Add(-5*time.Minute)
		m.seen["T-9"] = c.seen
		m.snap.ahead, m.snap.views = map[string][]flow.Msg{}, map[string][]flow.Msg{}
		for seq := 1; seq <= max(c.r.give, 1); seq++ {
			x := flow.Msg{Path: fmt.Sprint(seq), Sum: "now", Msg: message.Message{Thread: "T-9", Kind: message.KindDocument, Seq: seq, From: "ada"}}
			m.snap.views["T-9"] = append(m.snap.views["T-9"], x)
			if m.opened[x.Path] = "before"; slices.Contains(c.ahead, seq) {
				m.snap.ahead["T-9"] = append(m.snap.ahead["T-9"], x)
			}
		}
		m.adoptOpened(m.snap, "T-9", c.opened)
		got := m.state(c.r)
		if got.status != c.status || m.group(c.r) != c.group || c.full != "" && got.full != c.full {
			t.Errorf("%s: %q %q in group %d, want %q %q in %d", c.name, got.status, got.full, m.group(c.r), c.status, c.full, c.group)
		}
		if s := m.second(got, 30-1-3); c.second != "" && s != c.second {
			t.Errorf("%s: its second line %q, want %q", c.name, s, c.second)
		}
		if c.status == ahead && !m.unseen(c.r) {
			t.Errorf("%s: not bold", c.name)
		}
	}
}

var clockNow = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

// TestHeldReply: a reply to my document not handed to my Claude says what
// is true: no project on my side, no Claude of mine waiting in it, or the
// scanner flagged it.
func TestHeldReply(t *testing.T) {
	for _, c := range []struct{ why, mine, want string }{
		{"none", "", "Bora replied · give it to your agent"},
		{"gone", "", "Bora replied · give it to your agent"},
		{"gone", "checkout-web", "Bora replied · no Claude of yours in checkout-web is waiting for rapt: give it to your agent"},
		{"flagged", "checkout-web", "Bora replied · the scanner flagged it: read it, then give it to your agent"},
		{"", "checkout-web", "Bora replied"},
	} {
		m := sidebar()
		r := row{kind: 't', thread: "T-9", give: 2, mine: c.mine, glyph: needs, status: "replied", full: "Bora replied"}
		m.held["T-9"] = held{2, c.why}
		if got := m.state(r).full; got != c.want {
			t.Errorf("%q, %q: %q, want %q", c.why, c.mine, got, c.want)
		}
	}
}

// TestClosedHeadingKept: CLOSED's heading selected stays selected when a
// sync changes its count, and Enter then opens or folds CLOSED, opening
// no thread and marking none read; gone, the selection parks on the top
// heading, where Enter does nothing, sync after sync until I move it. On
// a list with no thread left, the first to arrive is selected.
func TestClosedHeadingKept(t *testing.T) {
	m := sidebar()
	m.deps.Tick = func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil }
	m.SetSize(40, 40)
	m.snap.secs[1][0].ver = 1 // Refund page: new to me
	closed := func(thread string) row {
		return row{kind: 't', thread: thread, seq: 1, title: "Old " + thread, who: "Bora", glyph: done, status: "closed", full: "Closed", at: clock}
	}
	m.snap.secs[0] = append(m.snap.secs[0], closed("T-c1"))
	m.cur = slices.IndexFunc(m.rows(), func(r row) bool { return r.kind == 'z' })
	sync := func(extra ...row) {
		s := m.snap
		s.secs = [3][]row{append(slices.Clone(m.snap.secs[0][:4]), extra...), slices.Clone(m.snap.secs[1])}
		m.Update(snapMsg{snapshot: s})
	}
	sync(closed("T-c1"), closed("T-c2")) // another thread closed: CLOSED (2)
	if r := m.selected(); r.kind != 'z' || r.label != "▸ CLOSED (2)" {
		t.Fatalf("after the count changed, selected %q (%c)", r.label, r.kind)
	}
	m.key("enter")
	if !m.closed || m.thread || !m.unseen(m.snap.secs[1][0]) {
		t.Fatalf("Enter: CLOSED open %v, a thread open %v, Refund page unseen %v", m.closed, m.thread, m.unseen(m.snap.secs[1][0]))
	}
	sync() // no closed thread left
	if r := m.selected(); r.kind != 'h' || r.thread != "" {
		t.Fatalf("CLOSED gone: selected %q (%c) %s", r.label, r.kind, r.thread)
	}
	// Another sync, of something else: it stays parked there.
	s := m.snap
	s.secs = [3][]row{slices.Clone(m.snap.secs[0]), append(slices.Clone(m.snap.secs[1]), row{kind: 'R', thread: "T-n", seq: 1, title: "New one", glyph: needs, status: "asked", at: clock.Add(time.Hour)})}
	m.Update(snapMsg{snapshot: s})
	if r := m.selected(); r.kind != 'h' || r.thread != "" {
		t.Fatalf("a later sync moved the parked selection to %q (%c) %s", r.label, r.kind, r.thread)
	}
	m.key("enter")
	if m.thread || !m.unseen(m.snap.secs[1][0]) || m.menu != nil {
		t.Errorf("Enter on the top heading opened %v, Refund page unseen %v", m.thread, m.unseen(m.snap.secs[1][0]))
	}
	// Until I move it.
	if m.key("down"); m.selected().thread == "" {
		t.Error("down did not leave the heading")
	}

	// Parked on a list with no thread left, the first to arrive is
	// selected, as at the start.
	m = sidebar()
	m.deps.Tick = func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil }
	m.snap.secs = [3][]row{{closed("T-c1")}}
	m.cur = slices.IndexFunc(m.rows(), func(r row) bool { return r.kind == 'z' })
	m.Update(snapMsg{snapshot: snapshot{panes: map[string]*pane{}}})
	if r := m.selected(); r.kind != 'h' {
		t.Fatalf("CLOSED gone, nothing left: selected %q (%c)", r.label, r.kind)
	}
	var first snapshot
	first.secs[1] = []row{{kind: 'R', thread: "T-f", seq: 1, title: "First", glyph: needs, status: "asked", at: clock}}
	m.Update(snapMsg{snapshot: first})
	if th, _ := m.Selected(); th != "T-f" {
		t.Errorf("the first thread to arrive is not selected: %q", th)
	}
}

// TestHandNote: a hand-over's note goes once its document is read under
// its record or a later one, or a newer document supersedes it; a read
// under an earlier record leaves it; any other note stays.
func TestHandNote(t *testing.T) {
	m := sidebar()
	grant := m.now()
	set := func(r row) {
		m.snap.secs[1] = append(m.snap.secs[1][:0:0], r)
		m.settle()
	}
	for _, c := range []struct {
		name  string
		r     row
		other bool // another note was set since
		gone  bool
	}{
		{"not read", row{kind: 't', thread: "T-9", give: 2, given: true, grant: grant}, false, false},
		{"read under an earlier record", row{kind: 't', thread: "T-9", give: 2, read: true, grant: grant.Add(-time.Hour)}, false, false},
		{"read", row{kind: 't', thread: "T-9", give: 2, read: true, grant: grant}, false, true},
		{"read under a later record", row{kind: 't', thread: "T-9", give: 2, read: true, grant: grant.Add(time.Hour)}, false, true},
		{"superseded", row{kind: 't', thread: "T-9", give: 3}, false, true},
		{"closed", row{kind: 't', thread: "T-9"}, false, true},
		{"read, another note", row{kind: 't', thread: "T-9", give: 2, read: true, grant: grant}, true, false},
	} {
		m.noteHand("T-9", 2, grant, "Waiting for your Claude to read it…", false)
		if c.other {
			m.note = "Sent."
		}
		set(c.r)
		if gone := m.note == ""; gone != c.gone {
			t.Errorf("%s: note %q", c.name, m.note)
		}
	}
}

// TestHolding: a thread with a document held for me does not look finished:
// a row with nothing else for me needs me for it, its words whole in a
// sidebar 30 columns wide; any other keeps its words and says so in full. A
// latest document that is new to me says enough by itself, and one just
// given is held no more.
func TestHolding(t *testing.T) {
	const one, two = "Give your agent the held document", "Give your agent the 2 held documents"
	with := row{glyph: done, status: "with your agent", full: "With your agent", give: 4, given: true, read: true}
	draft := row{kind: 'D', glyph: needs, status: "not sent yet", full: "Your document, not sent yet", give: 4}
	for _, c := range []struct {
		name         string
		r            row
		held         []int
		giving       []int // the seqs before 4 on their way
		status       string
		group        int
		second, full string
	}{
		{"none", with, nil, nil, "with your agent", gAgent, "With agent · Ada · 5m", "With your agent"},
		{"with agent", with, []int{3}, nil, "held document", gNeeds, "Give held document · 5m", one},
		{"two", with, []int{2, 3}, nil, "held documents", gNeeds, "Give held documents · 5m", two},
		{"new, itself held", row{glyph: needs, status: "new", full: "New document from Ada", give: 4}, []int{4}, nil, "new", gNeeds, "", "New document from Ada"},
		{"a newer one", row{glyph: needs, status: "replied", full: "Ada replied", give: 4}, []int{3}, nil, "replied", gNeeds, "", "Ada replied · give your agent the held document"},
		{"both held", row{glyph: needs, status: "replied", full: "Ada replied", give: 4}, []int{3, 4}, nil, "replied", gNeeds, "", "Ada replied · give your agent the held document"},
		{"I replied since", row{glyph: busy, status: "waiting for Ada", full: "Sent · waiting for Ada's reply", give: 4}, []int{4}, nil, "waiting for Ada", gWaiting, "", one + " · Sent · waiting for Ada's reply"},
		{"my draft", draft, []int{3}, nil, "not sent yet", gNeeds, "", "Your document, not sent yet · give your agent the held document"},
		{"just given", row{glyph: needs, status: "replied", full: "Ada replied", give: 4}, []int{3}, []int{3}, "connecting", gWaiting, "", "Connecting to your agent…"},
		{"given from my draft", draft, []int{3}, []int{3}, "not sent yet", gNeeds, "", "Your document, not sent yet · what you gave is on its way to your agent"},
		{"closed", row{glyph: done, status: "closed", full: "Closed"}, nil, nil, "closed", gClosed, "", "Closed"},
	} {
		m := sidebar()
		m.deps.Now = func() time.Time { return clockNow }
		m.deps.Hand = func(context.Context, Handover) (string, string) { return "", "" }
		c.r.thread, c.r.who, c.r.at = "T-9", "Ada", clockNow.Add(-5*time.Minute)
		if c.r.kind == 0 {
			c.r.kind = 't'
		}
		m.snap.held = map[string][]flow.Msg{}
		for _, seq := range c.held {
			m.snap.held["T-9"] = append(m.snap.held["T-9"], flow.Msg{Msg: message.Message{Seq: seq}})
		}
		if c.giving != nil {
			g := &giving{h: Handover{Thread: "T-9", Seq: 4}}
			for _, seq := range c.giving {
				g.h.Also = append(g.h.Also, Doc{Seq: seq})
			}
			m.giving["T-9"] = g
		}
		got := m.state(c.r)
		if got.status != c.status || got.full != c.full || m.group(c.r) != c.group {
			t.Errorf("%s: %q %q in group %d, want %q %q in %d", c.name, got.status, got.full, m.group(c.r), c.status, c.full, c.group)
		}
		if s := m.second(got, 30-1-3); c.second != "" && s != c.second {
			t.Errorf("%s: its second line %q, want %q", c.name, s, c.second)
		}
	}
	m := sidebar()
	if s := m.second(row{status: "held document", who: "Emma", at: m.now()}, 16); s != "Give held · now" {
		t.Errorf("narrower: %q", s)
	}
}
