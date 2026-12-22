package inbox

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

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
// its thread since.
func (m *Model) unseen(r row) bool { return r.item() && r.ver > m.seen[r.thread] }

// saw records that I saw rs as they are now, here and through Deps.Saw.
func (m *Model) saw(rs ...row) {
	got := map[string]int{}
	for _, r := range rs {
		if m.unseen(r) {
			m.seen[r.thread], got[r.thread] = r.ver, r.ver
		}
	}
	if len(got) > 0 && m.deps.Saw != nil {
		m.deps.Saw(got)
	}
}

// sawDraft is saw for r, whose approve or deliver screen, or editor, shows
// my draft or the answer alone, not its thread: a document my agent read
// before me stays new to me until I open it (readAhead).
func (m *Model) sawDraft(r row) {
	if r.ahead <= m.seen[r.thread] {
		m.saw(r)
	}
}

// learnSeen takes what the first sync with nothing kept lists as seen,
// here and through Deps.Saw, but a reply to my document in an open thread
// of documents: it stays new to me until I open it, given to my agent or
// not, so its thread opens at it (replyTo). So does any document I have not
// given, which I may not have read: my agent can read it before me.
func (m *Model) learnSeen(s snapshot) {
	got := map[string]int{}
	for _, r := range slices.Concat(s.secs[0], s.secs[1]) {
		v := r.ver
		if seq := replyTo(s.states[r.thread], s.me); seq > 0 {
			v = min(v, seq-1)
		}
		if r.give > 0 && !r.given && (r.status == "new" || r.status == "replied") {
			v = min(v, r.give-1)
		}
		if r.ahead > 0 && !r.given {
			v = min(v, r.ahead-1)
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
	return func() tea.Msg { attend(ctx, at); return nil }
}
