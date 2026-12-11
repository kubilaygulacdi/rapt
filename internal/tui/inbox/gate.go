package inbox

import (
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

// gate is the approve or the deliver screen. It shows data, the exact bytes
// of one flow.Prepare (approve) or one delivery.Pick (deliver), held here
// until the screen closes: nothing else changes them. It shows them short
// (flow.Ask, the lines with a scanner flag in full, flow.Summary), or with
// full as they are. Their size and SHA-256 stay on screen. No button on it
// sends: Approve (or Deliver) in its actions menu, or the a (d) key, asks
// to confirm, which shows once the last line of the view shown has been on
// screen and every scanner flag is acknowledged (want keeps the ask while
// I read on: reaching the end shows it). Deliver's confirm is the last
// line: y there, or a click on its [ Yes ], delivers. Approve's is a popup
// centered over the screen (dialog.go), open from the ask on, which says
// what is left to do and has [ Yes ] once nothing is: only a click on it
// sends, no key. Either counts only once the terminal has answered the
// query sent with it (fence). My draft read to its last line on the
// reading screen counts as read here when its bytes are these (prior).
// When the short view leaves out lines of the message (flow.Unshown), they
// confirm only once the exact bytes' last line has been on screen too: a
// changed draft is a new gate, which shows them again. A Cmd never changes
// a gate: what it returns replaces it.
type gate struct {
	deliver bool
	f       *flow.Flow
	out     flow.Outgoing // approve
	ans     flow.Msg      // deliver
	data    []byte
	header  string
	ask     string      // what confirming does, in plain words (flow.Ask)
	sum     []flow.Line // what the bytes say, short (flow.Summary)
	unlock  func()      // the approve lock of the thread
	flags   []scan.Flag
	acked   []bool
	sel     int             // the selected flag
	top     int             // the first line shown
	full    bool            // the exact bytes show, not the short view of them
	seen    [2]bool         // the last line of the short view, of the exact bytes, has been on screen, in a row approve's popup leaves uncovered
	saw     [2]map[int]bool // which of their lines have been on screen so
	prior   bool            // approve: my draft, these bytes, was read to its last line on the reading screen (Model.reads)
	mode    byte            // 0 reading, '?' the key list, 'y' acknowledge all? y/n, 'w' draining, confirming (deliver's confirm line, approve's popup with Yes), 'b' busy
	want    bool            // the confirm was asked for: it shows once the text is read (send); on approve the popup shows meanwhile
	to      string          // who confirming sends to, or delivers from: "Bora (core-api)"
	gen     int             // the drain in progress
	fence   int             // the number of the terminal query sent with the confirm line or popup
	armed   int             // approve: the number of the query sent armAfter after the popup's Yes was first drawn (-1 while that wait runs): Yes counts once it is answered
	note    string
}

// confirming is a gate's mode while it shows deliver's confirm line, or
// approve's popup with Yes. Only gateMsg
// sets it, on the drain's end (a source guard).
const confirming = 'c'

// queryAfter is how long after the confirm (line or popup) is rendered its query goes
// out: six frames at Bubble Tea's 60 per second. The renderer writes a
// frame on its own clock, after what tea.Raw queued, so by then it has
// written the line, unless writing to the terminal is held up that long.
const queryAfter = 100 * time.Millisecond

// armAfter is how long after the terminal answered the popup's query,
// which shows its Yes, Yes's own query goes out: queryAfter for the frame
// that draws Yes to be written, then a double click's interval, so the
// second click of one aimed at the button Yes replaced, or a click begun
// before Yes was there, comes before that query's answer and counts for
// nothing.
const armAfter = queryAfter + 500*time.Millisecond

// lostAfter is how long a query may go unanswered before it counts as lost
// (its answer read by an $EDITOR run meanwhile), once its line is gone.
const lostAfter = 2 * time.Second

type (
	// asked is the time to send the query of g's confirm (line or popup), gen.
	asked struct {
		g   *gate
		gen int
	}
	// lost is lostAfter after query n went out.
	lost int
	// arm is armAfter after g's popup, gen, first showed Yes.
	arm struct {
		g   *gate
		gen int
	}
	// asking is the menu's Approve or Deliver on g, once it opened.
	asking struct{ g *gate }
	opened struct {
		g    *gate
		note string
		err  error
	}
	drained struct {
		g   *gate
		gen int
		err error
	}
	// result ends a gate's Cmd: next replaces g, or g closes, saying note
	// or err.
	result struct {
		g, next *gate
		note    string
		err     error
	}
)

// open opens the deliver screen of thread's answer at seq, or the approve
// screen of my draft at seq, as 'rapt approve' starts: sync, take the lock,
// load the draft, check it has not landed, renumber it, prepare it. With
// how 'a', the screen asks to confirm at once (gate.want), as
// the menu's Approve and Deliver do.
func (m *Model) open(deliver bool, thread string, seq int, how byte) tea.Cmd {
	ctx, d := m.ctx, m.deps
	return func() tea.Msg {
		f, err := d.Open(ctx)
		g := &gate{deliver: deliver, f: f, unlock: func() {}}
		if err == nil && deliver {
			g.ans, g.data, g.header, err = delivery.Pick(f, thread, seq)
			g.short(g.ans.Msg)
			g.want = how == 'a'
		} else if err == nil {
			g.unlock, err = f.Lock(thread)
		}
		if err != nil {
			return opened{err: err}
		} else if deliver {
			return opened{g: g}
		}
		dr, err := f.DraftAt(thread, seq)
		var p string
		landed := false
		if err == nil {
			p, landed, err = f.Landed(ctx, dr)
		}
		if err == nil && landed {
			g.unlock()
			return opened{note: p + " is on the hub already: an earlier approve sent it, and its reply was lost. Deleted the draft."}
		}
		if err == nil {
			err = sentence(dr, g.show(dr))
		}
		if err != nil {
			g.unlock()
			return opened{err: err}
		}
		g.want = how == 'a'
		return opened{g: g}
	}
}

// show renumbers dr, my draft, if its seq is no longer the thread's next,
// prepares it and scans its bytes: what g shows from now on, every flag
// unacknowledged. g must be new, not on screen yet.
func (g *gate) show(dr message.Message) error {
	n, err := g.f.Renumber(dr)
	if err == nil && n.Seq != dr.Seq {
		g.note = fmt.Sprintf("Your draft moved from seq %d to seq %d, the thread's next on the hub. Read it again.", dr.Seq, n.Seq)
	}
	if err == nil {
		g.out, err = g.f.Prepare(n)
	}
	g.data, g.flags = g.out.Bytes, scan.Scan(string(g.out.Bytes))
	g.acked, g.header = make([]bool, len(g.flags)), "rapt will sign and push exactly these bytes as "+g.out.Path
	g.short(g.out.Msg)
	return err
}

// short sets what g's short view says of m, its message, with the names
// and the questions its thread on the hub has.
func (g *gate) short(m message.Message) {
	_, msgs, _ := g.f.Thread(m.Thread)
	req, asked := flow.About(m, msgs)
	g.ask, g.sum = flow.AskIn(m, msgs, g.deliver, g.f.Name), flow.Summary(m, asked, g.f.Name)
	if g.deliver {
		g.to = g.f.Name(m.From)
		return
	}
	g.to = recipients(m, req, g.f.Name)
}

// recipients names who m, my draft in the thread req opened (req zero, or
// m itself, when m opens it), reaches, for the confirm line: the thread's
// opener for an owner's message, with the project the opener wrote from,
// if its message names one; its project's owners, all of them, for the
// opener's, with that project.
func recipients(m, req message.Message, name func(string) string) string {
	opener := cmp.Or(req.From, m.From)
	switch {
	case m.From != opener && req.Ref.Project != "":
		return name(opener) + " (" + req.Ref.Project + ")"
	case m.From != opener:
		return name(opener)
	case len(m.To.Owners) > 0:
		return owners(m.To.Owners, name) + " (" + m.To.Project + ")"
	}
	return m.To.Project
}

// owners names everyone a message to a project's owners reaches, short
// enough for the confirm line: "Bora", "Bora and Cem", "Bora and 2
// others".
func owners(handles []string, name func(string) string) string {
	switch n := len(handles); {
	case n == 1:
		return name(handles[0])
	case n == 2:
		return name(handles[0]) + " and " + name(handles[1])
	default:
		return fmt.Sprintf("%s and %d others", name(handles[0]), n-1)
	}
}

// sentence is err, from preparing d, my draft, as one plain sentence of what
// to do here when d is not finished (flow.ErrPending): its text names what
// to run in a shell. The row's Edit finishes it in my editor.
func sentence(d message.Message, err error) error {
	if !errors.Is(err, flow.ErrPending) {
		return err
	}
	_, full := unfinished(d)
	return errors.New(full + ": choose Edit in its actions to finish it in your editor.")
}

func (m *Model) closeGate(note string, err error) {
	if m.gate != nil {
		m.gate.unlock()
	}
	m.gate, m.note, m.bad = nil, note, err != nil
	if err != nil {
		m.note = err.Error()
	}
}

// gateMsg handles the results of a gate's Cmds; a result for a gate no
// longer open is dropped.
func (m *Model) gateMsg(msg tea.Msg) tea.Cmd {
	g := m.gate
	switch msg := msg.(type) {
	case opened:
		if m.opening = false; g != nil { // one is open already: it stays, and this one never shows
			if msg.g != nil {
				msg.g.unlock()
			}
			return nil
		}
		m.gate, m.menu = msg.g, nil   // a row's menu never stays over a gate
		if msg.g != nil && m.cancel { // never takes over: its lock goes too
			m.closeGate("Not opened: you left the inbox while it opened. Open it again here.", nil)
			return m.sync()
		} else if msg.g == nil {
			m.closeGate(msg.note, msg.err)
			return m.sync()
		} else if sum, ok := m.reads[msg.g.out.Msg.Thread]; ok && !msg.g.deliver && sum == sha256.Sum256(msg.g.out.Bytes) {
			msg.g.prior = true // read on the reading screen: these very bytes
		}
		if msg.g.want { // once the screen has its size: in rapt ui, the slot widens after this
			g := msg.g
			return func() tea.Msg { return asking{g} }
		}
	case asking:
		if g != nil && msg.g == g {
			return m.send(g)
		}
	case drained:
		switch {
		case g == nil || msg.g != g || msg.gen != g.gen || g.mode != 'w':
		case msg.err != nil:
			m.closeGate("", msg.err)
		default:
			// The confirm line, or approve's popup's Yes, shows; its query (DA1) follows queryAfter
			// later, after the renderer wrote the line unless writing was
			// held up that long. The terminal answers after every byte it
			// sent before: a key read before the answer was typed before
			// the query reached it, even one Bubble Tea read before the
			// drain and handed over after it.
			g.mode, g.fence, g.armed = confirming, m.queries+1, 0
			m.menu = nil // nothing over the confirm: a menu's item is never clicked through to it
			gen := g.gen
			return tea.Tick(queryAfter, func(time.Time) tea.Msg { return asked{g, gen} })
		}
	case asked:
		if g != nil && msg.g == g && msg.gen == g.gen && g.mode == confirming {
			m.queries++
			g.fence = m.queries
			n := lost(m.queries)
			return tea.Batch(tea.Raw(ansi.RequestPrimaryDeviceAttributes), m.deps.Tick(lostAfter, func(time.Time) tea.Msg { return n }))
		}
	case uv.PrimaryDeviceAttributesEvent:
		// Answers come in the order of the queries; one with no query
		// outstanding is not ours, and counts for nothing. Queries
		// outstanding stay so across gates: a late answer counts for its
		// own query, never for a later one.
		m.answers = min(m.answers+1, m.queries)
		if g != nil && g.dialog() && g.armed == 0 && m.answers >= g.fence {
			// The popup's Yes shows from the next frame; its own query
			// follows armAfter later, and Yes counts once that is answered.
			g.armed = -1
			gen := g.gen
			return tea.Tick(armAfter, func(time.Time) tea.Msg { return arm{g, gen} })
		}
	case arm:
		if g != nil && msg.g == g && msg.gen == g.gen && g.dialog() && g.armed == -1 {
			m.queries++
			g.armed = m.queries
			n := lost(m.queries)
			return tea.Batch(tea.Raw(ansi.RequestPrimaryDeviceAttributes), m.deps.Tick(lostAfter, func(time.Time) tea.Msg { return n }))
		}
	case lost:
		// Still unanswered: lost, unless its line still waits for it (a
		// slow terminal), which keeps waiting. Then it is asked again later.
		if waiting := g != nil && g.mode == confirming && (g.fence == int(msg) || g.armed == int(msg)); m.answers < int(msg) && !waiting {
			m.answers = int(msg)
		} else if waiting {
			return m.deps.Tick(lostAfter, func(time.Time) tea.Msg { return msg })
		}
	case result:
		switch {
		case g == nil || msg.g != g:
		case msg.err != nil || msg.next == nil:
			m.closeGate(msg.note, msg.err)
			return m.sync()
		default:
			m.gate = msg.next
		}
	}
	return nil
}

// gateKey handles a key on the gate screen. Keys typed while it drains
// or works, and on the confirm (line or popup) before the terminal answered its
// query, are dropped.
func (m *Model) gateKey(k tea.KeyPressMsg) tea.Cmd {
	g, key := m.gate, k.String()
	unacked := slices.Index(g.acked, false)
	if m.w < gateW || m.h < gateH { // nothing counts as read or confirmed here
		if key == "esc" && g.mode != 'w' && g.mode != 'b' {
			m.closeGate("", nil)
			return m.sync()
		}
		return nil
	}
	switch g.mode {
	case 'w', 'b':
		return nil
	case '?': // any key closes the key list
		g.mode = 0
		return nil
	case 'y':
		if g.mode = 0; key == "y" {
			g.acked = slices.Repeat([]bool{true}, len(g.acked))
		}
		return m.wanted(g, key == "y")
	case confirming: // y delivers (confirm); any other key stops, but before the answer only esc
		if g.dialog() { // approve's popup: no key sends; the arrows scroll the text under it; esc closes it, as its No does
			switch lines, _ := g.lines(m.w); key {
			case "esc":
				g.mode = 0
			case "up", "k", "down", "j", "pgup", "pgdown", "home", "end":
				g.scroll(key, len(lines), m.h)
			}
			return nil
		}
		answered := m.answers >= g.fence
		switch key {
		case "y":
			if !answered {
				g.note = "Nothing was sent: that y came before this question showed. Press y again."
				return nil
			}
			g.mode = 'b'
			return m.confirm(g)
		default:
			if answered || key == "esc" {
				g.mode = 0
			}
		}
		return nil
	}
	lines, at, from := g.flagged(m.w)
	g.window(len(lines), m.h)
	switch key {
	case "esc", "q":
		if key == "esc" && g.popOn(m.h) { // approve's popup closes: the screen stays
			g.want, g.note = false, ""
			return nil
		}
		m.closeGate("", nil)
		return m.sync()
	case "?":
		g.mode = '?'
		return nil
	case "m": // the actions menu, as a right click opens it; none while Approve or Deliver waits
		if !g.want {
			m.menu = &menu{gate: true, items: gateItems(g), x: 2, y: m.h - footer - len(gateItems(g)) - 2}
		}
		return nil
	case "f": // [ Full text ]: the exact bytes, or a person's view again
		g.full, g.top = !g.full, 0
		return nil
	case "up", "k", "down", "j", "pgup", "pgdown", "home", "end":
		g.scroll(key, len(lines), m.h)
	case "tab", "space":
		// space acknowledges the selected flag only once it and the line
		// it is on are on screen whole, in rows approve's popup leaves
		// uncovered; the flag gone to shows so, if the window has room.
		if len(g.flags) == 0 {
			break
		} else if key == "tab" || g.whole(from[g.sel], at[g.sel], m.h) {
			g.acked[g.sel] = g.acked[g.sel] || key == "space"
			g.sel = (g.sel + 1) % len(g.flags)
		}
		g.top = g.place(from[g.sel], at[g.sel], m.h)
	case "A":
		if unacked >= 0 {
			g.mode = 'y'
		}
	case "r": // delete: the confirm line asks y or n
		if !g.deliver {
			seen := g.out.Msg
			m.closeGate("", nil)
			m.question = &question{"Delete this draft?", func() tea.Cmd { return m.deleteDraft(seen) }}
			return m.sync()
		}
	case "e":
		if !g.deliver {
			return m.editGate(g)
		}
	case "a", "d":
		if (key == "d") == g.deliver {
			return m.send(g)
		}
		return nil
	}
	g.top = max(min(g.top, g.end(len(lines), m.h)), 0)
	return m.wanted(g, key == "space")
}

// scroll moves g's text by key, n lines shown in a box h high.
func (g *gate) scroll(key string, n, h int) {
	body := g.body(h)
	g.top += map[string]int{"up": -1, "k": -1, "down": 1, "j": 1, "pgup": -body, "pgdown": body, "home": -n, "end": n}[key]
	g.top = max(min(g.top, g.end(n, h)), 0)
}

// body is how many rows of text g shows in a box h high: above the footer.
// Approve's popup covers some of them (popOn).
func (g *gate) body(h int) int { return h - footer }

// end is the top of g's window at the end of its n lines, in a box h
// high: the last line in the window's bottom row, or, while approve's
// popup covers that line in a short text, in the row just above the
// popup, the text scrolled up under it.
func (g *gate) end(n, h int) int {
	body, top := g.body(h), max(n-g.body(h), 0)
	if py := popY(body); g.popOn(h) && n-1-top >= py && n-1-top < py+popH {
		top = n - py
	}
	return top
}

// shown reports whether line i of the view g shows is on screen in a box
// h high, in a row approve's popup leaves uncovered.
func (g *gate) shown(i, h int) bool {
	row, py := i-g.top, popY(g.body(h))
	return row >= 0 && row < g.body(h) && (!g.popOn(h) || row < py || row >= py+popH)
}

// read reports whether the last line of the view g shows has been on
// screen in a row approve's popup did not cover (seen), or, on approve,
// g's bytes were read on the reading screen (prior).
func (g *gate) read() bool { return g.prior && !g.deliver || g.seen[g.which()] }

// send asks g to confirm, as Approve or Deliver does: deliver's confirm
// line, approve's popup, which opens at once (want) and says what is left
// to do. Its Yes, or the confirm line, shows once every flag is
// acknowledged and the last line of the view shown has been on screen
// (read): on approve, in a row the popup leaves uncovered, or on the
// reading screen. When the short view leaves lines out, the exact bytes
// show instead, from their top, and their last line must have been. Till
// then g wants it, and reaching the end shows it (wanted). The keys typed
// ahead are discarded before it shows. A box too short for the popup
// approves nothing: rapt approve in a shell does.
func (m *Model) send(g *gate) tea.Cmd {
	if m.w < gateW || m.h < gateH || g.mode != 0 {
		return nil
	} else if !g.deliver && m.h < approveH {
		g.want, g.note = false, "This window is too short to approve in: make it taller, or run rapt approve "+one(g.out.Msg.Thread)+" in a shell."
		return nil
	}
	g.want = true // first: on approve, the popup shows, and covers rows of the text
	if !g.deliver {
		g.note = "" // the popup says what is left
	}
	lines, _ := g.lines(m.w)
	g.window(len(lines), m.h)
	switch {
	case slices.Contains(g.acked, false):
		if g.deliver {
			g.note = "Acknowledge every flag first: tab to it and press space, or A for all. The confirm line shows then."
		}
		return nil
	case g.untold(m.w) > 0: // the full text instead, from its top
		g.full, g.top = true, 0
		full, _ := g.lines(m.w)
		if g.window(len(full), m.h); !g.read() {
			if g.deliver {
				g.note = "Read the full text to its end: the confirm line shows there."
			}
			return nil
		}
	case !g.read():
		if g.deliver {
			g.note = "Read to the end: the confirm line shows there."
		}
		return nil
	}
	// Discard what was typed ahead before the confirm shows.
	g.want, g.mode, g.gen, g.note = false, 'w', g.gen+1, ""
	gen, drain := g.gen, m.deps.Drain
	return func() tea.Msg { return drained{g, gen, drain()} }
}

// wanted goes on with g's ask to confirm (send) after a key or the wheel:
// to the confirm once the view's last line has been on screen where it
// counts (read) and nothing is left out unread; and, when acked (the key
// acknowledged flags) and every flag is, to the exact bytes if the short
// view leaves lines out. Scrolling the short view never jumps there: it
// scrolls.
func (m *Model) wanted(g *gate, acked bool) tea.Cmd {
	if !g.want || g.mode != 0 || m.w < gateW || m.h < gateH {
		return nil
	}
	lines, _ := g.lines(m.w)
	g.window(len(lines), m.h)
	switch {
	case slices.Contains(g.acked, false):
		return nil
	case g.untold(m.w) > 0 && !acked, g.untold(m.w) == 0 && !g.read():
		return nil
	}
	return m.send(g)
}

// editGate closes g, releasing its lock, and opens its draft in my editor,
// as the menu's Edit does.
func (m *Model) editGate(g *gate) tea.Cmd {
	d := g.out.Msg
	m.closeGate("", nil)
	return tea.Batch(m.startEdit(d.Thread, d.Seq, title(d)), m.sync())
}

// window fits g.top to n lines shown in a box h high (body rows at a
// time), and notes which lines of the view shown have been on screen, in
// rows approve's popup leaves uncovered (saw), and when its last line has
// (seen).
func (g *gate) window(n, h int) {
	g.top = max(min(g.top, g.end(n, h)), 0)
	v := g.which()
	if g.saw[v] == nil {
		g.saw[v] = map[int]bool{}
	}
	for i := g.top; i < min(n, g.top+g.body(h)); i++ {
		if g.shown(i, h) {
			g.saw[v][i] = true
		}
	}
	g.seen[v] = g.seen[v] || g.saw[v][n-1]
}

// unseen is how many of the n lines of the view g shows have not been on
// screen where they count (saw).
func (g *gate) unseen(n int) int {
	left := n
	for i, saw := range g.saw[g.which()] {
		if saw && i < n {
			left--
		}
	}
	return left
}

// untold is how many lines of its message g's short view, w columns wide,
// leaves out (flow.Unshown) while the exact bytes' last line has not been
// on screen, and it shows the short view: its send key then opens the
// exact bytes instead. 0 once they have, and for bytes that are not their
// message's file, which the short view shows as they are.
func (g *gate) untold(w int) int {
	m := g.out.Msg
	if g.deliver {
		m = g.ans.Msg
	}
	if g.full || g.seen[1] || !flow.Matches(m, g.data) {
		return 0
	}
	return flow.Unshown(m, g.sum, g.ask, w)
}

// why is why g's send key opens the full text, n lines left out: one line.
func why(n int) string {
	if n == 1 {
		return "Open the full text first: 1 line isn't in this view"
	}
	return fmt.Sprintf("Open the full text first: %d lines aren't in this view", n)
}

// which is the view g shows: 0 the short view, 1 the exact bytes.
func (g *gate) which() int { return map[bool]int{true: 1}[g.full] }

// confirm delivers g's bytes, the deliver screen's, after the terminal
// check, through the function 'rapt deliver' uses. Here y on the confirm
// line is the human's confirmation, so it gets g's own thread id: the
// typed id is the CLI's, where an agent may share the terminal. It never
// sends: approve's is approveGate, behind its popup's [ Yes ].
func (m *Model) confirm(g *gate) tea.Cmd {
	ctx, d, a := m.ctx, m.deps, g.ans
	if !g.deliver {
		return nil
	}
	return func() tea.Msg {
		err := d.Check()
		if err == nil {
			err = delivery.Deliver(func() (*flow.Flow, error) { return d.Open(ctx) }, a, a.Msg.Thread, d.Now())
		}
		return result{g: g, err: err, note: fmt.Sprintf("Delivered seq %d of %s. Tell your agent: rapt: answer for %s from %s is ready — call rapt_read(%q)", a.Msg.Seq, a.Msg.Thread, a.Msg.Thread, a.Msg.From, a.Msg.Thread)}
	}
}

// approveGate sends g's bytes, the approve screen's, after the terminal
// check, through the function 'rapt approve' uses, with g's own thread id
// as confirm does. Only a click on its popup's [ Yes ] calls it
// (dialogClick). A draft someone else's message pushed past comes back
// renumbered, to be read and confirmed again.
func (m *Model) approveGate(g *gate) tea.Cmd {
	ctx, d := m.ctx, m.deps
	// Approve audits each flag acknowledged once the draft checks out.
	o := g.out
	for _, fl := range g.flags {
		o.Acked = append(o.Acked, fmt.Sprintf("%s line %d", fl.Rule, fl.Line))
	}
	return func() tea.Msg {
		if err := d.Check(); err != nil {
			return result{g: g, err: err}
		}
		sent, commit, err := g.f.Approve(ctx, o, o.Msg.Thread)
		if sent {
			note := fmt.Sprintf("Sent %s (hub commit %s).", o.Path, cmp.Or(commit, "unknown"))
			if err != nil {
				note += " Warning: the message was sent, but " + err.Error()
			}
			return result{g: g, note: note}
		}
		if !errors.Is(err, hub.ErrPathTaken) {
			return result{g: g, err: err}
		}
		next := &gate{f: g.f, unlock: g.unlock}
		if serr := next.show(o.Msg); serr != nil {
			return result{g: g, err: serr}
		}
		next.note += " (" + err.Error() + ")"
		return result{g: g, next: next}
	}
}

// keys is g's key list, its [ ? keys ] button.
func (g *gate) keys() []string {
	send, rest := "  a              approve: a popup asks, with Yes once all is read; only a click on Yes sends", []string{
		"  e              edit the draft in your editor",
		"  r              delete the draft: the confirm line asks y or n"}
	if g.deliver {
		send, rest = "  d              deliver: once all is read, the confirm line asks y or n", nil
	}
	return slices.Concat([]string{bold.Styled("Keys on this screen"),
		"  m              the actions: approve or deliver, edit, delete; a right click opens them too", send,
		"  f              the exact text, or the short view again",
		"  tab            go to the next scanner flag",
		"  space          acknowledge the flag gone to",
		"  A              acknowledge every flag"}, rest, []string{
		"  ↑↓ pgup pgdn   scroll; home, end: the top, the end",
		"  q esc          back to the inbox"})
}

// footer is how many rows the gate keeps below the lines: their size and
// place, their SHA-256, the flags and a note, the prompt or the keys.
const footer = 4

// gateW and gateH are the smallest box a gate screen works in: the full
// SHA-256 line, the footer and 3 lines of text. In a smaller one it shows
// only that it is too small, and takes no key but Esc.
const gateW, gateH = len("sha256 ") + 64, footer + 3

// lines lays out what the gate shows, w columns wide: by default its short
// view (docs/design.md §2.4), rapt's question, the lines with a scanner
// flag, each in full after the gutter, then what the bytes say, short;
// with full, or bytes that are not its message's file, its header and the
// bytes as 'rapt approve --full' shows them. Each scanner flag shows on its
// own line after the line it is on. at is each flag's line.
func (g *gate) lines(w int) (lines []string, at []int) {
	lines, at, _ = g.flagged(w)
	return lines, at
}

// flagged is lines, with from: where the rows of the line each flag is on
// start.
func (g *gate) flagged(w int) (lines []string, at, from []int) {
	m := g.out.Msg
	if g.deliver {
		m = g.ans.Msg
	}
	shown, brief := flow.Exact(g.data), !g.full && flow.Matches(m, g.data)
	if brief {
		var ns []int
		for _, f := range g.flags {
			ns = append(ns, f.Line)
		}
		lines, shown = []string{bold.Styled(fit(g.ask, w))}, flow.Flagged(g.data, ns)
		if len(shown) > 0 {
			lines = append(lines, "Each line with a scanner flag, in full:")
		}
	} else {
		lines = append(strings.Split(flow.Printable(g.header), "\n"), fmt.Sprintf("Each line follows %q, a wrapped one goes on after %q, and a tab shows as →:", flow.Gutter, flow.More))
	}
	for _, l := range shown {
		screen := l.Wrap(w)
		if !brief {
			screen = strings.Split(strings.TrimSuffix(flow.Screen(l.Text+"\n", w), "\n"), "\n")
		}
		start := len(lines)
		lines = append(lines, screen...)
		for i, fl := range g.flags {
			if fl.Line == l.N {
				from = append(from, start)
				mark := map[bool]string{false: "[ ]", true: "[x]"}[g.acked[i]]
				s := fmt.Sprintf("  ⚑ %s %s %s at line %d col %d: %s", mark, fl.Kind, fl.Rule, fl.Line, fl.Col, fl.Excerpt)
				if i == g.sel {
					s = rev.Styled(s)
				}
				at, lines = append(at, len(lines)), append(lines, s)
			}
		}
	}
	if brief {
		lines = append(append(lines, lay(g.sum, w)...), fit(fmt.Sprintf("[ Full text ] shows all %d lines, exactly.", len(flow.Exact(g.data))), w))
	}
	return lines, at, from
}

// whole reports whether the rows from through at, a flagged line and its
// flag, are all on screen in a box h high, in rows approve's popup leaves
// uncovered (shown).
func (g *gate) whole(from, at, h int) bool {
	for k := from; k <= at; k++ {
		if !g.shown(k, h) {
			return false
		}
	}
	return true
}

// place is the top of g's window that shows the rows from through at,
// a flagged line and its flag, whole in a box h high: mid-screen, or, while
// approve's popup shows, just above it, or else just below it. A window
// too short for them shows them in part, and whole says so.
func (g *gate) place(from, at, h int) int {
	body := g.body(h)
	if !g.popOn(h) {
		return min(at-body/2, from)
	}
	if py := popY(body); at-from < py {
		return at - (py - 1)
	}
	return from - (popY(body) + popH)
}

// bar is the gate's last line, w columns wide, the keys or the prompt,
// with its buttons: full text (short view while it shows), back and the
// key list while it reads, none that sends, then how to open its actions
// menu, or, while Approve or Deliver waits (want), when it goes on; Yes
// and No on the confirm line
// once the terminal answered its query ("…" before; no buttons if both do
// not fit: the keys y and n work).
func (g *gate) bar(answered bool, w int) bar {
	to := cmp.Or(g.to, g.out.Msg.To.Project)
	ask, menu := fmt.Sprintf("Send this to %s?", to), "  right-click or m: approve, edit, delete"
	if g.deliver {
		ask, menu = fmt.Sprintf("Deliver this answer from %s to your Claude?", cmp.Or(g.to, g.ans.Msg.From)), "  right-click or m: deliver"
	}
	if g.want { // Approve or Deliver waits: no menu opens then
		menu = "  read to the end to go on"
	}
	switch g.mode {
	case 0:
		full := part{map[bool]string{false: "[ Full text ]", true: "[ Short view ]"}[g.full], "f"}
		return bar{full, {" ", ""}, {"[ Back ]", "q"}, {" ", ""}, {"[ ? keys ]", "?"}, {menu, ""}}
	case '?':
		return bar{{"Any key closes this list.", ""}}
	case confirming:
		if g.dialog() {
			return bar{{popBar, ""}}
		}
		ask = one(ask) + " y / n"
		if !answered {
			return bar{{ask + " …", ""}}
		}
		if b := (bar{{ask + "  ", ""}, {"[ Yes ]", "y"}, {" ", ""}, {"[ No ]", "n"}}); ansi.StringWidth(b.String()) <= w {
			return b
		}
		return bar{{ask, ""}} // no room for both buttons: the keys work
	case 'y':
		return bar{{"Acknowledge every flag without reading each? y/n", ""}}
	}
	return bar{{"…", ""}}
}

// view is the gate screen, w by h: the lines from top, then, pinned, the
// size of the bytes, which lines are shown and whether more follow, their
// SHA-256, the flags and a note, and the bar.
func (g *gate) view(w, h int, answered bool) string {
	if w < gateW || h < gateH {
		return "window too small for this screen (Esc closes it)"
	} else if g.data == nil { // the draft opens in my editor
		return "opening your editor…"
	}
	if g.mode == '?' { // the key list, not the bytes: nothing counts as read
		out := append(g.keys(), make([]string, h)...)[:h-1]
		for i := range out {
			out[i] = fit(out[i], w)
		}
		return strings.Join(append(out, bold.Styled(g.bar(answered, w).String())), "\n")
	}
	lines, _ := g.lines(w)
	n, body := len(lines), g.body(h)
	g.window(n, h)
	lines = append(lines[g.top:min(n, g.top+body)], make([]string, h)...)[:body]
	size := fmt.Sprintf("%d bytes · lines %d-%d of %d", len(g.data), g.top+1, min(n, g.top+body), n)
	if g.top+body < n {
		size += red.Styled(" · more below: pgdn, end")
	}
	status := fmt.Sprintf("%d of %d scanner flags acknowledged", len(g.acked)-strings.Count(fmt.Sprint(g.acked), "false"), len(g.flags))
	if g.deliver {
		status = "untrusted data from " + g.ans.Msg.From
	}
	last, untold := bold.Styled(g.bar(answered, w).String()), g.untold(w)
	if untold > 0 && g.mode == 0 && g.note == "" { // why approving opens the full text first
		status = why(untold) + " · " + status
	}
	if g.note != "" { // first: what to do now, before a narrow box cuts the line
		status = one(g.note) + " · " + status
	}
	if g.popOn(h) { // its buttons are the popup's: no other is live
		last = bold.Styled(popBar)
	}
	out := make([]string, 0, h)
	for _, l := range append(lines, bold.Styled(size), bold.Styled(fmt.Sprintf("sha256 %x", sha256.Sum256(g.data))), status, last) {
		out = append(out, fit(l, w))
	}
	v := strings.Join(out, "\n")
	if g.popOn(h) { // approve's popup, over the text: the rows it covers count as not seen (window)
		box, x, y, _ := g.box(w, h, answered)
		v = overlay(v, box, x, y, w)
	}
	return v
}
