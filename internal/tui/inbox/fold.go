package inbox

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// The reading screen's history: a thread of documents opens with its latest
// document, and what came after it, in full; each earlier message is one
// line, its title, which opens and folds in place (toggle). Only a document
// shown in full counts as opened (keepOpened). A thread an older rapt's
// request opened folds nothing: its answers need their questions beside
// them.

// folds is what the reading screen of an open thread shows in full, by hub
// path. It is set as the thread opens and changed by the person alone: what
// a sync brings meanwhile comes as a title, so nothing they read moves.
type folds struct {
	thread string
	latest string          // what it opened at: the latest document, or an old thread's latest message
	pinned map[string]bool // latest and what came after it: always in full
	open   map[string]bool // the others in full
	all    bool            // the older titles show too, not only their count
	cur    string          // the heading Tab selected, "" for none
	gen    int             // counts the changes, for the pane laid out before one
}

// moreKey and draftKey are the headings that are no message: the line that
// counts the older ones, and my draft's.
const moreKey, draftKey = "more", "draft"

// foldsOf is how thread opens.
func (s snapshot) foldsOf(thread string) *folds {
	f := &folds{thread: thread, pinned: map[string]bool{}, open: map[string]bool{}}
	xs, old := s.views[thread], true
	if t := s.states[thread]; len(t.Messages) > 0 {
		old = t.Messages[0].Kind != message.KindDocument
	}
	at := 0
	for i, x := range xs {
		if x.Err == nil && x.Msg.Kind != message.KindNote && x.Msg.Kind != message.KindClose {
			at = i
		}
	}
	for i, x := range xs {
		if i == at {
			f.latest = x.Path
		}
		if old || i >= at {
			f.pinned[x.Path] = true
		}
	}
	return f
}

// foldOf is the open thread's folds if it is r's; nil for a preview, which
// shows r's thread as it would open.
func (m *Model) foldOf(r row) *folds {
	if m.thread && m.fold != nil && m.fold.thread == r.thread {
		return m.fold
	}
	return nil
}

// folds reports whether the open thread has a message that folds.
func (m *Model) folds() bool {
	f := m.foldOf(m.selected())
	return f != nil && slices.ContainsFunc(m.snap.views[f.thread], func(x flow.Msg) bool { return !f.pinned[x.Path] })
}

// item is a message of the thread as the pane shows it.
type item struct {
	flow.Msg
	fold  bool   // it opens and folds
	open  bool   // it shows in full
	later bool   // the latest document, or after it
	mark  string // what it asks of me: "unread"; "" for nothing
}

// itemsOf is r's thread as f shows it.
func (m *Model) itemsOf(r row, f *folds) (its []item) {
	later := false
	for _, x := range m.snap.views[r.thread] {
		later = later || x.Path == f.latest
		pin := f.pinned[x.Path]
		its = append(its, item{x, !pin, pin || f.open[x.Path], later, m.mark(r.thread, x)})
	}
	return its
}

// heldMark is the mark of a document held for me, open or not, until I give
// it: its title is never behind the older ones' count.
const heldMark = "held for you"

// mark is what x, a message of thread, asks of me: a document someone else
// wrote that is held for me, or that the reading screen has not shown me as
// it is, read by my agent before me or just unread.
func (m *Model) mark(thread string, x flow.Msg) string {
	is := func(y flow.Msg) bool { return y.Path == x.Path }
	switch {
	case x.Err != nil || x.Msg.Kind != message.KindDocument || x.Msg.From == m.snap.me:
		return ""
	case slices.ContainsFunc(m.snap.held[thread], is):
		return heldMark
	case m.opened[x.Path] == x.Sum:
		return ""
	case slices.ContainsFunc(m.snap.ahead[thread], is):
		return "agent read it"
	}
	return "unread"
}

// recent is how many earlier titles show above the latest document in a box
// h lines high; the older ones are one line that counts them, so the latest
// starts on the first screen however long the thread is. A short box shows
// the count alone.
func recent(h int) int { return min(max((h-12)/6, 0), 4) }

// older splits its as they show: how many titles the count's line stands
// for, and what shows under it. With all, those show too, and n is only
// not 0.
func older(its []item, keep int, all bool) (n int, marked map[string]int, shown []item) {
	earlier := 0
	for _, it := range its {
		if it.fold && !it.later {
			earlier++
		}
	}
	if earlier-keep < 2 { // the count would take the line its one title does
		return 0, nil, its
	}
	marked = map[string]int{}
	i := 0
	for _, it := range its {
		if it.fold && !it.later {
			if i++; i <= earlier-keep && (all || !it.open && it.mark != heldMark) {
				if n++; it.mark != "" {
					marked[it.mark]++
				}
				if !all {
					continue
				}
			}
		}
		shown = append(shown, it)
	}
	return n, marked, shown
}

// head is a heading of the pane, at line: a message's title or its rule in
// full, my draft's, or the count of the older ones.
type head struct {
	line int
	key  string
	text string // what the line at the screen's foot calls it (below)
	fold bool   // it opens and folds
	next bool   // below names it: it shows in full, or came after the latest
}

// headline is what the title of x, a message of the thread msgs, says it
// is: a document's title, else its kind and first line.
func headline(x message.Message, msgs []flow.Msg) string {
	if x.Kind == message.KindDocument {
		return title(x)
	}
	for l := range strings.Lines(x.Body) {
		if l = strings.TrimSpace(l); l != "" {
			return what(x, msgs) + ": " + one(l)
		}
	}
	return what(x, msgs)
}

// folded is it's title line, w columns wide: "▸ #3 · Ada · Refund states ·
// unread · 3 Dec 10:04". The time goes before the title is cut, then the
// name, if little of the title is left; the number and the mark stay.
func (p *pane) folded(it item) string {
	hash := p.hash(it.Msg)
	if it.Err != nil {
		return fit("▸ "+hash+"INVALID, never acted on", p.w)
	}
	who, text, at := p.who(it.Msg.Msg)+" · ", headline(it.Msg.Msg, p.all), " · "+when(it.Msg.Msg)
	mark := ""
	if it.mark != "" {
		mark = " · " + it.mark
	}
	room := func() int { return p.w - 2 - ansi.StringWidth(hash+who+mark+at) }
	if room() < ansi.StringWidth(text) {
		at = ""
	}
	if room() < min(12, ansi.StringWidth(text)) { // fewer columns of a title say little
		who = ""
	}
	return fit(faint.Styled("▸ "+hash+who+fit(text, max(room(), 1)))+asks(mark)+faint.Styled(at), p.w)
}

// more is the line that counts the n older titles, documents or messages
// (noun), with what they ask.
func more(n int, noun string, marked map[string]int, all bool, w int) string {
	if all { // each title says the rest
		return faint.Styled(fit("▾ Earlier "+noun+"s", w))
	}
	s := faint.Styled(fmt.Sprintf("▸ %d earlier %s%s", n, noun, map[bool]string{true: "s"}[n != 1]))
	for _, k := range [][2]string{{"agent read it", "agent read"}, {"unread", "unread"}} {
		if t := fmt.Sprintf(" · %d %s", marked[k[0]], k[1]); marked[k[0]] > 0 && ansi.StringWidth(s+t) <= w {
			s += asks(t)
		}
	}
	return fit(s, w)
}

// asks is t, a mark, as it shows.
func asks(t string) string { return slices.Clone(bold).ForegroundColor(ansi.Yellow).Styled(t) }

// hash is x's number, "#7 · ", "" for none.
func (p *pane) hash(x flow.Msg) string {
	if n := p.refs.Of(x.Path); n.N > 0 {
		return fmt.Sprintf("#%d · ", n.N)
	}
	return ""
}

// who is who wrote x, for me: mine say You.
func (p *pane) who(x message.Message) string {
	if x.From == p.me {
		return "You"
	}
	return p.name(x.From)
}

// headAt is the heading at line, among those laid out.
func (p *pane) headAt(line int) (h head, ok bool) {
	i := slices.IndexFunc(p.heads, func(h head) bool { return h.line == line })
	if i < 0 {
		return h, false
	}
	return p.heads[i], true
}

// headOf is it's heading, its line not known yet.
func (p *pane) headOf(it item) head {
	h := head{key: it.Path, text: p.hash(it.Msg) + "INVALID, never acted on", fold: it.fold, next: it.later || it.fold && it.open}
	if it.Err == nil {
		h.text = p.hash(it.Msg) + p.who(it.Msg.Msg) + " · " + headline(it.Msg.Msg, p.all)
	}
	return h
}

// draftHead is my draft's heading.
var draftHead = head{key: draftKey, text: "Your draft, not sent yet", next: true}

// below is the first heading from line on that shows in full or came after
// the latest document: what a long text above it would hide. One not laid
// out yet stays so, a message may be long: its line is not known.
func (p *pane) below(line int) (head, bool) {
	p.fill(line)
	for _, h := range p.heads {
		if h.next && h.line >= line {
			return h, true
		}
	}
	for _, it := range p.msgs {
		if h := p.headOf(it); h.next {
			return h, true
		}
	}
	return draftHead, p.draft != nil
}

// leastBody is the fewest lines of a reading screen that names, on its last
// one, what is below (foot).
const leastBody = 6

// foot is the heading the last of the n lines from top names instead of
// showing the text's own line; ok false when nothing is below them, and that
// line shows. A heading on the line it covers is the first below.
func (p *pane) foot(top, n int) (h head, ok bool) {
	if n < leastBody {
		return h, false
	} else if _, ok = p.below(top + n); !ok {
		return h, false
	}
	return p.below(top + n - 1)
}

// belowLine is the line at the screen's foot that names h, below it.
func belowLine(h head, w int) string {
	t := fit("↓ "+h.text, w)
	return bold.Styled(t) + faint.Styled(" "+strings.Repeat("─", max(w-1-ansi.StringWidth(t), 0)))
}

// body is how many lines the rows and the reading screen have.
func (m *Model) body() int { return m.h - len(m.foot()) }

// onScreen reports whether h, a heading of p, shows on the reading screen
// now: not under the line that names what is below.
func (m *Model) onScreen(p *pane, h head) bool {
	n := m.body()
	if _, ok := p.foot(m.scroll, n); ok {
		n--
	}
	return h.line >= m.scroll && h.line < m.scroll+n
}

// chosen is the heading Tab selected in r's thread, while it shows.
func (m *Model) chosen(r row) (h head, ok bool) {
	f := m.foldOf(r)
	if f == nil || f.cur == "" {
		return h, false
	}
	p := m.pane(r, m.paneW())
	i := slices.IndexFunc(p.heads, func(h head) bool { return h.key == f.cur })
	if i < 0 || !m.onScreen(p, p.heads[i]) {
		return h, false
	}
	return p.heads[i], true
}

// step selects the next heading, d 1, or the one before, d -1: from the one
// selected, else from the top of the screen; past the last, the first.
func (m *Model) step(d int) {
	r := m.selected()
	if r.thread == "" {
		return
	} else if m.foldOf(r) == nil {
		m.openThread(r)
		m.keep(r) // as in toggle
	}
	p := m.pane(r, m.paneW())
	for !p.done() {
		p.fill(len(p.lines) + 1024)
	}
	if len(p.heads) == 0 {
		return
	}
	i := slices.IndexFunc(p.heads, func(h head) bool { return h.line >= m.scroll }) // the first from the top of the screen
	if h, ok := m.chosen(r); ok {
		i = slices.IndexFunc(p.heads, func(x head) bool { return x.key == h.key }) + d
	} else if i < 0 && d > 0 {
		i = 0
	} else if d < 0 {
		i = cmp.Or(max(i, 0), len(p.heads)) - 1
	}
	h := p.heads[(i+len(p.heads))%len(p.heads)]
	if m.fold.cur = h.key; !m.onScreen(p, h) {
		m.anchor = anchor{thread: r.thread, key: h.key, at: -1}
	}
}

// toggle opens or folds the heading h of r's thread in place: it stays on
// the line of the screen it is on. One it opens counts as opened by me.
func (m *Model) toggle(r row, h head) {
	defer m.keep(r) // one my agent read before me may move to WITH AGENT
	at := h.line - m.scroll
	if m.foldOf(r) == nil {
		m.openThread(r)
	}
	f := m.fold
	if h.key == moreKey {
		f.all = !f.all
	} else if f.open[h.key] = !f.open[h.key]; f.open[h.key] {
		m.keepOpened(r.thread)
	}
	f.gen++
	m.anchor = anchor{thread: r.thread, key: h.key, row: at, at: -1}
}

// clickReading acts on a left click at line y of the reading screen: a
// title opens or folds, the line at its foot goes to what it names.
func (m *Model) clickReading(y int) {
	r, n := m.selected(), m.body()
	if r.thread == "" || y >= n {
		return
	}
	p := m.pane(r, m.paneW())
	if h, ok := p.foot(m.scroll, n); ok && y == n-1 {
		if m.foldOf(r) == nil {
			defer m.keep(r) // as in toggle
			m.openThread(r)
		}
		m.anchor = anchor{thread: r.thread, key: h.key, at: -1}
	} else if h, ok := p.headAt(m.scroll + y); ok && h.fold {
		if m.toggle(r, h); m.fold != nil {
			m.fold.cur = ""
		}
	}
}

// closeThread leaves the reading screen: the thread opens again at its
// latest document.
func (m *Model) closeThread() {
	m.setZoom(false)
	m.thread, m.fold, m.scroll, m.anchor = false, nil, 0, anchor{}
}
