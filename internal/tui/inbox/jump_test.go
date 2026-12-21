package inbox

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// TestOpenAtLastUnread: opening a thread starts at the last message new to
// me from the other side, not the first unread one, nor my draft after
// it, at the width it is read at: the workspace widening its slot as the
// thread opens lays it out again, and it still starts there. My draft
// below is not read until its end shows. Once I scroll, nothing moves it:
// not a sync, not a resize. Opened again with something new, it starts at
// that.
func TestOpenAtLastUnread(t *testing.T) {
	at := time.Date(2026, 12, 3, 10, 4, 0, 0, time.UTC)
	to := message.To{Project: "core-api", Owners: []string{"bora"}}
	doc := func(seq int, from, title string, n int) message.Message {
		return message.Message{Thread: "T-7f3k9q", Kind: message.KindDocument, Seq: seq, From: from, To: to, Created: at.Add(time.Duration(seq) * time.Hour),
			Body: "# " + title + "\n\n" + strings.Repeat(title+": a long line of the document that wraps at thirty columns.\n", n)}
	}
	msgs := []message.Message{doc(1, "ada", "Opening", 30), doc(2, "bora", "First reply", 30), doc(3, "bora", "Second reply", 30)}
	draft := doc(4, "ada", "My answer", 30)
	draft.ID, draft.Version, draft.InReplyTo = message.NewID(at), 1, message.NewID(at.Add(time.Hour))
	snap := func(msgs []message.Message) snapshot {
		d := draft // after the thread's last message
		d.Seq = len(msgs) + 1
		s := snapshot{panes: map[string]*pane{}, me: "ada", names: map[string]string{"ada": "Ada", "bora": "Bora"}, drafts: map[string]message.Message{"T-7f3k9q": d}}
		var views []flow.Msg
		for _, x := range msgs {
			views = append(views, flow.Msg{Msg: x})
		}
		s.states = map[string]message.Thread{"T-7f3k9q": {ID: "T-7f3k9q", Messages: msgs}}
		s.views = map[string][]flow.Msg{"T-7f3k9q": views}
		s.secs[0] = []row{{kind: 'D', thread: "T-7f3k9q", seq: d.Seq, ver: d.Seq, title: "Opening", project: "core-api", who: "Bora", glyph: needs, status: "not sent yet", full: "Your document, not sent yet", at: draft.Created}}
		return s
	}
	m := New(context.Background(), Deps{Now: func() time.Time { return at.Add(5 * time.Hour) }, Tick: func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil }})
	m.synced, m.focused, m.snap = true, true, snap(msgs)
	m.seen["T-7f3k9q"] = 1
	reading := func() []string { // the reading screen's lines
		var out []string
		for _, l := range strings.Split(ansi.Strip(m.View().Content), "\n") {
			if _, r, ok := strings.Cut(l, "│"); ok || m.side() == m.w {
				out = append(out, strings.TrimRight(either(r, ok, l), " "))
			}
		}
		return out
	}
	startsAt := func(when string, title string) {
		t.Helper()
		l := reading()
		if !strings.HasPrefix(l[0], "── Bora · document · ") || l[1] != title {
			t.Fatalf("%s: the reading screen starts\n%s\nwant at %q", when, strings.Join(l[:4], "\n"), title)
		}
	}

	m.SetSize(128, 28)
	m.cur = 1
	reading() // its preview, laid out at the wide width
	m.SetSize(30, 28)
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	startsAt("at 30 columns", "Second reply")
	m.SetSize(128, 28) // the workspace widens the slot
	startsAt("widened", "Second reply")
	if _, ok := m.reads["T-7f3k9q"]; ok {
		t.Fatal("my draft counts as read, its end never shown")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	m.View()
	if _, ok := m.reads["T-7f3k9q"]; !ok {
		t.Fatal("my draft read to its end does not count")
	}

	// I scroll: a sync with something new, and a resize, leave it.
	m.Update(tea.KeyPressMsg{Code: tea.KeyHome})
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.View()
	msgs = append(slices.Clone(msgs), doc(5, "bora", "Third reply", 3))
	m.Update(snapMsg{snapshot: snap(msgs)})
	m.SetSize(126, 28)
	if m.View(); m.scroll != 1 {
		t.Fatalf("a sync and a resize moved the reading screen to %d", m.scroll)
	}

	// Opened again: at what is new since, the scroll of before or not.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if l := reading(); !slices.ContainsFunc(l, func(s string) bool { return strings.HasPrefix(s, "── Bora · document · ") }) || !strings.Contains(strings.Join(l, "\n"), "Third reply") || strings.Contains(strings.Join(l, "\n"), "Second reply") {
		t.Fatalf("opened again:\n%s", strings.Join(l, "\n"))
	}
	// Nothing new: it stays where it was.
	m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	m.View()
	was := m.scroll
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.View(); m.scroll != was {
		t.Errorf("opened with nothing new: scroll %d, want %d", m.scroll, was)
	}
}

// either is r if ok, else l: the reading screen beside the rows, or alone.
func either(r string, ok bool, l string) string {
	if ok {
		return r
	}
	return l
}
