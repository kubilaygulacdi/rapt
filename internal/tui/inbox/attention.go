package inbox

import (
	"maps"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// What needs me (docs/design.md §2.4): a row is bold while its latest
// state is new to me, until I open it; NEEDS YOU's heading counts the
// rows that need me, and the workspace says how many (Needs) and rings once for each
// new one (Alert).

// need is a row that needs me, at its seq.
type need struct {
	thread string
	kind   byte
	seq    int
}

// unseen reports whether r's latest state is new to me: I have not opened
// its thread since, or it holds a document only my agent read (ahead).
func (m *Model) unseen(r row) bool {
	_, ahead := m.ahead(r)
	return r.item() && (r.ver > m.seen[r.thread] || ahead)
}

// saw records that I saw rs as they are now, here and through Deps.Saw.
func (m *Model) saw(rs ...row) {
	got := map[string]int{}
	for _, r := range rs {
		if r.item() && r.ver > m.seen[r.thread] {
			m.seen[r.thread], got[r.thread] = r.ver, r.ver
		}
	}
	if len(got) > 0 && m.deps.Saw != nil {
		m.deps.Saw(got)
	}
}

// ShownHeld comes before a document's hub path in what Deps.Opened keeps, as
// a key of its own: the reading screen showed it to me while it was held for
// me. Its path alone does not say so: v0.7.0's first start took held
// documents it never showed as opened (learnOpened). An older rapt drops
// the key, which is no message's path.
const ShownHeld = "held:"

// keepOpened records each document someone else wrote that the reading
// screen shows me in full in thread, and those held for me as such, here
// and through Deps.KeepOpened. One it shows as a title is not opened.
func (m *Model) keepOpened(thread string) {
	got := map[string]string{}
	note := func(k string, x flow.Msg) {
		if (m.fold.pinned[x.Path] || m.fold.open[x.Path]) && m.opened[k] != x.Sum {
			m.opened[k], got[k] = x.Sum, x.Sum
		}
	}
	for _, x := range m.snap.views[thread] {
		if x.Err == nil && x.Msg.Kind == message.KindDocument && x.Msg.From != m.snap.me {
			note(x.Path, x)
		}
	}
	for _, x := range m.snap.held[thread] {
		note(ShownHeld+x.Path, x)
	}
	if len(got) > 0 && m.deps.KeepOpened != nil {
		m.deps.KeepOpened(got)
	}
}

// adoptOpened takes the documents someone else wrote in s's thread, up to
// seq, as opened, and returns those that were not.
func (m *Model) adoptOpened(s snapshot, thread string, seq int) map[string]string {
	got := map[string]string{}
	for _, x := range s.views[thread] {
		if x.Err == nil && x.Msg.Kind == message.KindDocument && x.Msg.From != s.me && x.Msg.Seq <= seq && m.opened[x.Path] != x.Sum {
			m.opened[x.Path], got[x.Path] = x.Sum, x.Sum
		}
	}
	return got
}

// learnOpened takes, at the first sync with nothing kept, as after an
// update from a rapt that kept only seen.json, what my agent read under a
// record as opened, and what came before it in its thread: a thread with
// my agent then does not come back to me when my agent reads it again.
// Nothing else: seen.json does not say what I opened. It keeps that it
// learned, even nothing.
func (m *Model) learnOpened(s snapshot) {
	all := map[string]string{}
	for thread, seq := range s.acked {
		maps.Copy(all, m.adoptOpened(s, thread, seq))
	}
	if m.deps.KeepOpened != nil {
		m.deps.KeepOpened(all)
	}
}

// learnSeen takes what the first sync with nothing kept lists as seen,
// here and through Deps.Saw, but a reply to my document in an open thread
// of documents: it stays new to me until I open it, given to my agent or
// not (replyTo).
func (m *Model) learnSeen(s snapshot) {
	got := map[string]int{}
	for _, r := range slices.Concat(s.secs[0], s.secs[1]) {
		v := r.ver
		if seq := replyTo(s.states[r.thread], s.me); seq > 0 {
			v = min(v, seq-1)
		}
		if r.item() && v > m.seen[r.thread] {
			m.seen[r.thread], got[r.thread] = v, v
		}
	}
	if len(got) > 0 && m.deps.Saw != nil {
		m.deps.Saw(got)
	}
}

// replyTo is the seq of the latest document in t, an open thread, from
// the other side, after my latest (me): a reply to my document I have not
// answered; 0 for none.
func replyTo(t message.Thread, me string) (seq int) {
	if t.State == message.StateClosed || len(t.Messages) == 0 {
		return 0
	}
	mine := false
	for _, x := range t.Messages {
		switch {
		case x.Kind != message.KindDocument:
		case x.From == me: // a reply I answered since is not new
			mine, seq = true, 0
		case mine && otherSide(t, me, x.From):
			seq = x.Seq
		}
	}
	return seq
}

// needs is how many of rs need me.
func (m *Model) needs(rs []row) int {
	n := 0
	for _, r := range rs {
		if r.item() && m.state(r).glyph == needs {
			n++
		}
	}
	return n
}

// Needs is how many rows need me, NEEDS YOU's: the workspace's status
// bar and window title say so.
func (m *Model) Needs() int { return m.needs(m.snap.secs[0]) + m.needs(m.snap.secs[1]) }

// alert notes the rows that need me now, and returns an Alert for those
// that did not at the last look, and tells my session of those I must act
// on in rapt (attend). The first sync only learns them.
func (m *Model) alert() tea.Cmd {
	if !m.synced {
		return nil
	}
	now, old := map[need]bool{}, m.needing
	var text []string
	var cmds []tea.Cmd
	for i, sec := range m.snap.secs[:2] {
		for _, r := range sec {
			if r = m.state(r); r.item() && r.glyph == needs {
				k := need{r.thread, r.kind, r.seq}
				if now[k] = true; old != nil && !old[k] {
					text = append(text, r.project+": "+r.full)
					cmds = append(cmds, m.attend(r, i == 1))
				}
			}
		}
	}
	if m.needing = now; len(text) == 0 {
		return nil
	}
	a := Alert(strings.Join(text, " · "))
	return tea.Batch(append(cmds, func() tea.Msg { return a })...)
}

// attend tells my session, through Deps.Attend, that r, which newly needs
// me, waits for me in rapt, once per thread and seq: my draft (in the
// Inbox, in), an answer to deliver.
func (m *Model) attend(r row, in bool) tea.Cmd {
	n := map[byte]string{'D': map[bool]string{false: "send", true: "reply"}[in], 'A': "deliver"}[r.kind]
	k := need{thread: r.thread, seq: r.seq}
	if n == "" || m.told[k] || m.deps.Attend == nil {
		return nil
	}
	m.told[k] = true
	attend, ctx := m.deps.Attend, m.ctx
	at := Attention{Thread: r.thread, Need: n, Seq: r.seq, Other: r.other, Project: r.project, Mine: r.mine}
	if r.kind == 'A' {
		at.Ref = m.snap.numbers.Ref(m.snap.numbers.Of(m.snap.pathOf(r.thread, r.seq)))
	}
	return func() tea.Msg { attend(ctx, at); return nil }
}
