package inbox

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/poke/internal/audit"
	"github.com/kubilaygulacdi/poke/internal/delivery"
	"github.com/kubilaygulacdi/poke/internal/flow"
	"github.com/kubilaygulacdi/poke/internal/hub"
	"github.com/kubilaygulacdi/poke/internal/message"
	"github.com/kubilaygulacdi/poke/internal/scan"
)

// gate is the approve or the deliver screen. It shows data, the exact bytes
// of one flow.Prepare (approve) or one delivery.Pick (deliver), held here
// until the screen closes: nothing else changes them. Their size and
// SHA-256 stay on screen. Only the typed thread id, then Enter, sends or
// delivers them, and only once their last line has been on screen and every
// scanner flag is acknowledged. A Cmd never changes a gate: what it returns
// replaces it.
type gate struct {
	deliver bool
	f       *flow.Flow
	out     flow.Outgoing // approve
	ans     flow.Msg      // deliver
	data    []byte
	header  string
	unlock  func() // the approve lock of the thread
	flags   []scan.Flag
	acked   []bool
	sel     int    // the selected flag
	top     int    // the first line shown
	seen    bool   // the last line has been on screen
	mode    byte   // 0 reading, 'y' asking y/n, 'w' draining, 't' typing, 'b' busy
	ask     byte   // 'A' (y/n: acknowledge all) or 'r' (typing: discard)
	gen     int    // the drain in progress
	typed   string // the id, or the word discard, typed so far
	note    string
}

type (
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
// screen of my draft at seq, as 'poke approve' starts: sync, take the lock,
// load the draft, check it has not landed, renumber it, prepare it.
func (m *Model) open(deliver bool, thread string, seq int) tea.Cmd {
	ctx, d := m.ctx, m.deps
	return func() tea.Msg {
		f, err := d.Open(ctx)
		g := &gate{deliver: deliver, f: f, unlock: func() {}}
		if err == nil && deliver {
			g.ans, g.data, g.header, err = delivery.Pick(f, thread, seq)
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
			err = g.show(dr)
		}
		if err != nil {
			g.unlock()
			return opened{err: err}
		}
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
	g.acked, g.header = make([]bool, len(g.flags)), "poke will sign and push exactly these bytes as "+g.out.Path
	return err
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
	case tea.PasteMsg:
		if g != nil && g.mode == 't' {
			g.typed = strings.TrimSpace(g.typed + msg.Content)
			g.typed = g.typed[:min(len(g.typed), 64)]
		}
	case drained:
		switch {
		case g == nil || msg.g != g || msg.gen != g.gen || g.mode != 'w':
		case msg.err != nil:
			m.closeGate("", msg.err)
		default:
			g.mode, g.typed, g.ask = 't', "", 0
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
// or works are dropped.
func (m *Model) gateKey(k tea.KeyPressMsg) tea.Cmd {
	g, key := m.gate, k.String()
	unacked := slices.Index(g.acked, false)
	switch g.mode {
	case 'w', 'b':
		return nil
	case 'y':
		if g.mode = 0; key == "y" {
			g.acked = slices.Repeat([]bool{true}, len(g.acked))
		}
		return nil
	case 't':
		switch key {
		case "esc":
			g.mode, g.typed = 0, ""
		case "enter":
			if g.ask == 'r' && strings.TrimSpace(g.typed) != "discard" {
				g.mode, g.typed, g.note = 0, "", "Nothing was discarded: type the word discard to discard the draft."
				return nil
			} else if g.mode = 'b'; g.ask == 'r' {
				return m.discard(g)
			}
			return m.confirm(g)
		case "backspace":
			if r := []rune(g.typed); len(r) > 0 {
				g.typed = string(r[:len(r)-1])
			}
		default:
			if len(g.typed) < 64 {
				g.typed += k.Text
			}
		}
		return nil
	}
	lines, at := g.lines(m.w)
	g.window(len(lines), m.h-footer)
	switch key {
	case "q", "esc":
		m.closeGate("", nil)
		return m.sync()
	case "up", "k", "down", "j", "pgup", "pgdown", "home", "end":
		g.top += map[string]int{"up": -1, "k": -1, "down": 1, "j": 1, "pgup": footer - m.h, "pgdown": m.h - footer, "home": -len(lines), "end": len(lines)}[key]
	case "tab", "space":
		// space acknowledges the selected flag only once it is on screen.
		if len(g.flags) == 0 {
			break
		} else if seen := at[g.sel] >= g.top && at[g.sel] < g.top+m.h-footer; key == "tab" || seen {
			g.acked[g.sel] = g.acked[g.sel] || key == "space"
			g.sel = (g.sel + 1) % len(g.flags)
		}
		g.top = at[g.sel] - (m.h-footer)/2
	case "A":
		if unacked >= 0 {
			g.mode, g.ask = 'y', 'A'
		}
	case "r":
		if !g.deliver {
			g.mode, g.ask, g.typed = 't', 'r', ""
		}
	case "e":
		if !g.deliver {
			return m.edit(g)
		}
	case "a", "d":
		if (key == "d") != g.deliver {
			return nil
		}
		if unacked >= 0 {
			g.note = "Acknowledge every flag first: tab to it and press space, or A for all."
			return nil
		} else if !g.seen {
			g.top, g.note = len(lines), "Read to the end first: this is the last screen. Press "+key+" again."
			g.window(len(lines), m.h-footer)
			return nil
		}
		// Discard what was typed ahead before the prompt shows.
		g.mode, g.gen = 'w', g.gen+1
		gen, drain := g.gen, m.deps.Drain
		return func() tea.Msg { return drained{g, gen, drain()} }
	}
	g.top = max(min(g.top, len(lines)-(m.h-footer)), 0)
	return nil
}

// window fits g.top to n lines shown body rows at a time, and notes when
// the window reaches the last line.
func (g *gate) window(n, body int) {
	g.top = max(min(g.top, n-body), 0)
	g.seen = g.seen || g.top+body >= n
}

// discard deletes g's draft, after the word discard was typed.
func (m *Model) discard(g *gate) tea.Cmd {
	f, o := g.f, g.out
	return func() tea.Msg {
		err := f.Drafts.Delete(o.Msg.Thread, o.Msg.Seq, o.Msg.Version)
		return result{g: g, note: "Discarded your draft at seq " + fmt.Sprint(o.Msg.Seq) + " of " + o.Msg.Thread + "; nothing was sent.", err: err}
	}
}

// confirm sends or delivers g's bytes with the id the user typed, after
// the terminal check, through the functions 'poke approve' and 'poke
// deliver' use. A draft someone else's message pushed past comes back
// renumbered, to be read and confirmed again.
func (m *Model) confirm(g *gate) tea.Cmd {
	ctx, d, typed := m.ctx, m.deps, strings.TrimSpace(g.typed)
	if g.deliver {
		a := g.ans
		return func() tea.Msg {
			err := d.Check()
			if err == nil {
				err = delivery.Deliver(func() (*flow.Flow, error) { return d.Open(ctx) }, a, typed, d.Now())
			}
			return result{g: g, err: err, note: fmt.Sprintf("Delivered seq %d of %s. Tell your agent: poke: answer for %s from %s is ready — call poke_read(%q)", a.Msg.Seq, a.Msg.Thread, a.Msg.Thread, a.Msg.From, a.Msg.Thread)}
		}
	}
	// Each flag acknowledged is audited on its own, before the approval,
	// which names how many and the SHA-256 of their list.
	o, acks := g.out, make([]string, len(g.flags))
	for i, fl := range g.flags {
		acks[i] = fmt.Sprintf("%s line %d", fl.Rule, fl.Line)
	}
	if len(acks) > 0 {
		o.Acked = fmt.Sprintf("scanner flags acknowledged: %d, list sha256 %x", len(acks), sha256.Sum256([]byte(strings.Join(acks, "\n"))))
	}
	return func() tea.Msg {
		if err := d.Check(); err != nil {
			return result{g: g, err: err}
		}
		sum := sha256.Sum256(o.Bytes)
		for _, a := range acks {
			e := audit.Entry{Event: audit.FlagAcknowledged, Thread: o.Msg.Thread, MsgID: o.Msg.ID, Path: o.Path, ContentSHA256: hex.EncodeToString(sum[:]), Detail: a}
			if _, err := g.f.Log.Append(e); err != nil {
				return result{g: g, err: err}
			}
		}
		sent, commit, err := g.f.Approve(ctx, o, typed)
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

// edit suspends the TUI to edit g's draft in $EDITOR as 'poke approve
// --edit' does, then shows its new bytes.
func (m *Model) edit(g *gate) tea.Cmd {
	ctx, edit, next := m.ctx, m.deps.Edit, &gate{f: g.f, unlock: g.unlock}
	run := func() error {
		dr, err := edit(ctx, g.f, g.out.Msg)
		if err == nil {
			err = next.show(dr)
		}
		return err
	}
	return tea.Exec(execFn(run), func(err error) tea.Msg { return result{g: g, next: next, err: err} })
}

// footer is how many rows the gate keeps below the lines: their size and
// place, their SHA-256, the flags and a note, the prompt or the keys.
const footer = 4

type execFn func() error

func (e execFn) Run() error        { return e() }
func (execFn) SetStdin(io.Reader)  {}
func (execFn) SetStdout(io.Writer) {}
func (execFn) SetStderr(io.Writer) {}

// lines lays out what the gate shows, w columns wide: its header, then
// the bytes as 'poke approve' shows them, each scanner flag on its own line
// after the line it is on. at is each flag's line.
func (g *gate) lines(w int) (lines []string, at []int) {
	lines = strings.Split(flow.Printable(g.header), "\n")
	lines = append(lines, fmt.Sprintf("Each line follows %q, a wrapped one goes on after %q, and a tab shows as →:", flow.Gutter, flow.More))
	n := 0
	for l := range strings.Lines(flow.Printable(string(g.data))) {
		n++
		lines = append(lines, strings.Split(strings.TrimSuffix(flow.Screen(l, w), "\n"), "\n")...)
		for i, fl := range g.flags {
			if fl.Line == n {
				mark := map[bool]string{false: "[ ]", true: "[x]"}[g.acked[i]]
				s := fmt.Sprintf("  ⚑ %s %s %s at line %d col %d: %s", mark, fl.Kind, fl.Rule, fl.Line, fl.Col, fl.Excerpt)
				if i == g.sel {
					s = rev.Styled(s)
				}
				at, lines = append(at, len(lines)), append(lines, s)
			}
		}
	}
	return lines, at
}

// view is the gate screen, w by h: the lines from top, then, pinned, the
// size of the bytes, which lines are shown and whether more follow, their
// SHA-256, the flags and a note, and the prompt or the keys.
func (g *gate) view(w, h int) string {
	lines, _ := g.lines(w)
	n, body := len(lines), h-footer
	g.window(n, body)
	lines = append(lines[g.top:min(n, g.top+body)], make([]string, h)...)[:body]
	size := fmt.Sprintf("%d bytes · lines %d-%d of %d", len(g.data), g.top+1, min(n, g.top+body), n)
	if g.top+body < n {
		size += red.Styled(" · more below: pgdn, end")
	}
	thread, verb, key := g.out.Msg.Thread, "sign and send it", "a approve · e edit · r discard · tab next flag · space acknowledge · A all"
	if g.deliver {
		thread, verb, key = g.ans.Msg.Thread, "deliver them", "d deliver"
	}
	status := fmt.Sprintf("%d of %d scanner flags acknowledged", len(g.acked)-strings.Count(fmt.Sprint(g.acked), "false"), len(g.flags))
	if g.deliver {
		status = "untrusted data from " + g.ans.Msg.From
	}
	prompt := map[byte]string{0: key + " · ↑↓ pgup pgdn scroll · q back", 'w': "…", 'b': "…",
		't': "Type " + thread + " to " + verb + ", esc to stop: " + one(g.typed) + "█",
		'y': "Acknowledge every flag without reading each? y/n"}[g.mode]
	if g.mode == 't' && g.ask == 'r' {
		prompt = "Type discard to delete this draft, esc to stop: " + one(g.typed) + "█"
	}
	if g.note != "" {
		status += " · " + one(g.note)
	}
	out := make([]string, 0, h)
	for _, l := range append(lines, bold.Styled(size), bold.Styled(fmt.Sprintf("sha256 %x", sha256.Sum256(g.data))), status, bold.Styled(prompt)) {
		out = append(out, fit(l, w))
	}
	return strings.Join(out, "\n")
}
