package app

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// A pane whose foreground job runs claude says in its title whether that
// Claude is connected to rapt: "Claude · ● Connected" once its session
// waited for rapt (Config.Ready: its rapt wake hook runs) since that
// claude process started with rapt's rules, until it stops; "◐ Busy" once
// it has not waited for lostAfter (a long turn, or its watcher gone);
// "◌ Starting" before it first waits, within connectGrace or, opened by
// rapt, while its folder trust prompt may hold it; "Claude · ○
// Disconnected" for one without rapt's rules (Config.NoRules), or with them
// whose session has not waited since. Another claude process in the pane
// starts unconnected. A click on that title, or ctrl+p a on the focused
// pane, opens the connection popup: what it means, Reconnect and Open new
// session, each in a new tab; the pane itself stays as it is. Hooks can't
// be added to a running claude, and rapt can't tell for sure which
// conversation is the pane's, so Reconnect lets the person choose it
// (claude --resume, continued as a new session). Where Claude can't run
// connected in the pane's folder (Config.Launch refuses it), the popup
// offers the person's registered projects instead (Config.Projects).

// connectGrace is how long a claude started with rapt's rules may take to
// wait for rapt before its title says Disconnected.
const connectGrace = 15 * time.Second

// lostAfter is how long a connected session may not wait for rapt before
// its title says Busy: its watcher stops for each turn rapt woke it for,
// and starts again at the turn's end (a watcher killed, or hooks turned
// off since, looks the same: the popup says so). It stays connected while
// the same claude runs, so the hand-over waits for it rather than open
// another; rapt queues only for a session that waits.
var lostAfter = 2 * time.Minute

// Pick is a choice the workspace asks the person to make in a popup, as rapt ui asks which Claude takes a document given to the
// agent. It comes on Config.Picks, from any goroutine, and shows once no
// other popup or inbox screen does, one at a time.
type Pick struct {
	Key   string // a Pick with the Key of one shown or waiting is dropped
	Title string
	Text  string // what the choice is about, above the choices
	Items []Choice
	// Until is when the popup closes by itself, as if cancelled; zero: never.
	Until time.Time
	// Done gets the index of the chosen item, -1 if the person cancelled or
	// the popup expired, once, on the UI goroutine: it must not block.
	Done func(i int)
}

// Choice is one item of a Pick: its label, and the RAPT_PANE of the pane it
// names, if any, which gets the focus once it is chosen.
type Choice struct {
	Label string
	Pane  string
}

// Place is a folder Claude may open in: a registered project's, for the
// connection popup (Config.Projects).
type Place struct{ Name, Dir string }

// Conn is a pane whose Claude is connected, or starting: its RAPT_PANE,
// where it is ("tab 2 · pane 1 of 2 · core-api": its tab, its place among
// the tab's panes in the layout's order, and the tab's title) and the
// folder its claude runs in (else its tab's).
type Conn struct {
	Pane, Where, Dir string
	Starting         bool // its claude has rapt's rules but its session has not waited for rapt yet
}

// pickMsg is a Pick that came on Config.Picks.
type pickMsg Pick

// expireMsg ends a popup whose Pick expired.
type expireMsg struct{ d *dialog }

// launchMsg ends a Config.Launch: the argv to open in a new tab in dir, or
// why not. fallback offers the registered projects when it failed.
type launchMsg struct {
	dir      string
	argv     []string
	err      error
	fallback bool
}

// dialog is a popup over the panes: a title, lines of text, items to
// choose from with the arrows, a digit or a click, Enter to choose, Esc
// to cancel.
type dialog struct {
	key   string
	title string
	text  []string
	items []string
	sel   int
	until time.Time
	done  func(i int) tea.Cmd // -1: cancelled
	async bool                // a Pick: it may show while the person types or clicks elsewhere
	fence time.Time           // keys and clicks before it are dropped
}

// pickFence is how long a Pick's popup drops keys and clicks once it
// shows: it may come while the person types in a pane or clicks elsewhere.
var pickFence = 500 * time.Millisecond

// waitPick waits for the next Pick on Config.Picks.
func (a *App) waitPick() tea.Cmd {
	ch := a.cfg.Picks
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		p, ok := <-ch
		if !ok {
			return nil
		}
		return pickMsg(p)
	}
}

// pick shows p, or queues it behind the popup that shows; one whose Key a
// shown or queued popup has is dropped, with Done not called.
func (a *App) pick(p Pick) tea.Cmd {
	if p.Key != "" {
		for _, d := range append([]*dialog{a.dlg}, a.dlgs...) {
			if d != nil && d.key == p.Key {
				return nil
			}
		}
	}
	d := &dialog{key: p.Key, title: p.Title, text: strings.Split(p.Text, "\n"), until: p.Until, async: true}
	var panes []string
	for _, c := range p.Items {
		d.items, panes = append(d.items, c.Label), append(panes, c.Pane)
	}
	done := p.Done
	d.done = func(i int) tea.Cmd {
		if done != nil {
			done(i)
		}
		if i >= 0 && i < len(panes) && panes[i] != "" {
			a.focusPane(panes[i])
		}
		return nil
	}
	return a.show(d)
}

// show opens d, or queues it while another popup shows; one past its Until
// is cancelled at once.
func (a *App) show(d *dialog) tea.Cmd {
	if !d.until.IsZero() && !time.Now().Before(d.until) {
		return d.done(-1)
	}
	if a.dlg != nil {
		a.dlgs = append(a.dlgs, d)
		return nil
	}
	a.dlg = d
	if d.async {
		d.fence = time.Now().Add(pickFence)
	}
	if d.until.IsZero() {
		return nil
	}
	return tea.Tick(time.Until(d.until), func(time.Time) tea.Msg { return expireMsg{d} })
}

// refence drops input to a Pick's popup for pickFence again, as it shows
// once more after an inbox screen or the help hid it: a key or click meant
// for what hid it is not for the popup.
func (a *App) refence() {
	if a.dlg != nil && a.dlg.async {
		a.dlg.fence = time.Now().Add(pickFence)
	}
}

// close closes the popup with the item i (-1: cancelled) and shows the
// next one waiting.
func (a *App) close(i int) tea.Cmd {
	d := a.dlg
	a.dlg = nil
	cmds := []tea.Cmd{d.done(i)}
	for a.dlg == nil && len(a.dlgs) > 0 {
		next := a.dlgs[0]
		a.dlgs = a.dlgs[1:]
		cmds = append(cmds, a.show(next))
	}
	return tea.Batch(cmds...)
}

// expire cancels d if it still shows or waits.
func (a *App) expire(d *dialog) tea.Cmd {
	if a.dlg == d {
		return a.close(-1)
	}
	for i, w := range a.dlgs {
		if w == d {
			a.dlgs = append(a.dlgs[:i:i], a.dlgs[i+1:]...)
			return d.done(-1)
		}
	}
	return nil
}

// dialogKey handles a key while a popup shows: it takes every key.
func (a *App) dialogKey(k string) tea.Cmd {
	d := a.dlg
	switch {
	case time.Now().Before(d.fence):
	case k == "esc" || k == "q":
		return a.close(-1)
	case k == "up" || k == "k" || k == "shift+tab":
		d.sel = (d.sel + len(d.items) - 1) % max(len(d.items), 1)
	case k == "down" || k == "j" || k == "tab":
		d.sel = (d.sel + 1) % max(len(d.items), 1)
	case k == "enter" && len(d.items) > 0:
		return a.close(d.sel)
	case len(k) == 1 && k >= "1" && k <= "9" && int(k[0]-'1') < len(d.items):
		return a.close(int(k[0] - '1'))
	}
	return nil
}

// between is the window between the title and the status bar, where a
// popup shows centered, over the panes and the sidebar.
func (a *App) between() rect { return rect{0, 1, a.w, a.h - 2} }

// dialogBox is the popup's frame, centered over main, the lines it shows
// (scrolled so the selected item stays in view when they don't all fit),
// and the index, among those, of the first item's line (negative when it
// scrolled out of view).
func (a *App) dialogBox(main rect) (r rect, lines []string, first int) {
	d := a.dlg
	w := min(main.w-2, 76)
	inner := w - 4
	if inner < 10 || main.h < 5 {
		return rect{}, nil, 0
	}
	for _, t := range d.text {
		lines = append(lines, wrap(clean(t), inner)...)
	}
	lines = append(lines, "")
	first = len(lines)
	for i, it := range d.items {
		mark := "  "
		if i == d.sel {
			mark = "› "
		}
		l := ansi.Truncate(fmt.Sprintf("%s%d %s", mark, i+1, clean(it)), inner, "…")
		if i == d.sel {
			l = selStyle.Render(l + strings.Repeat(" ", inner-ansi.StringWidth(l)))
		}
		lines = append(lines, l)
	}
	h := min(len(lines)+4, main.h)
	if room := h - 4; len(lines) > room { // keep the selected item in view
		off := max(first+d.sel-room+1, 0)
		lines, first = lines[off:off+room], first-off
	}
	r = rect{main.x + (main.w-w)/2, main.y + max((main.h-h)/2, 0), w, h}
	return r, lines, first
}

// drawDialog draws the popup over rows, the frame's.
func (a *App) drawDialog(rows []string, main rect) {
	r, lines, _ := a.dialogBox(main)
	if r.w == 0 {
		return
	}
	body := make([]string, 0, len(lines)+2)
	body = append(body, "")
	for _, l := range lines {
		body = append(body, " "+l)
	}
	for i, l := range titled(r, clean(a.dlg.title), focusStyle, focusStyle, strings.Join(body, "\n")) {
		if y := r.y + i; y < len(rows) {
			rows[y] = ansi.Cut(rows[y], 0, r.x) + l + ansi.Cut(rows[y], r.x+r.w, a.w)
		}
	}
}

// dialogMouse handles a mouse event while a popup shows: a click on an
// item in view chooses it; nothing else reaches a pane or the sidebar.
func (a *App) dialogMouse(msg tea.MouseMsg) tea.Cmd {
	c, ok := msg.(tea.MouseClickMsg)
	if !ok || c.Button != tea.MouseLeft || time.Now().Before(a.dlg.fence) {
		return nil
	}
	r, lines, first := a.dialogBox(a.between())
	// the box's first row is its border, then a blank line, then lines
	if row := c.Y - r.y - 2; r.has(c.X, c.Y) && row >= 0 && row < len(lines) {
		if i := row - first; i >= 0 && i < len(a.dlg.items) {
			return a.close(i)
		}
	}
	return nil
}

// clean is s with each control character, and each that reorders text,
// shown as ?: a popup shows labels made of folder and project names and
// error text, which must not drive the terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r >= 0x7f && r < 0xa0 || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 || r == 0x200e || r == 0x200f || r == 0x061c {
			return '?'
		}
		return r
	}, s)
}

// wrap breaks s into lines of at most w columns, at spaces where it can.
func wrap(s string, w int) []string {
	if s == "" {
		return []string{""}
	}
	var out []string
	line := ""
	for _, word := range strings.Fields(s) {
		switch {
		case line == "":
			line = word
		case ansi.StringWidth(line)+1+ansi.StringWidth(word) <= w:
			line += " " + word
		default:
			out = append(out, line)
			line = word
		}
		for ansi.StringWidth(line) > w {
			out = append(out, ansi.Cut(line, 0, w))
			line = ansi.Cut(line, w, ansi.StringWidth(line))
		}
	}
	return append(out, line)
}

// connected reports whether p's claude is connected: its session waited for
// rapt since it started with rapt's rules.
func (p *tile) connected() bool { return p.ruled && p.linked }

// disconnected reports whether p runs a claude rapt can't hand anything
// to: one without rapt's rules, or with them whose session has not waited
// for rapt within connectGrace, unless rapt opened it.
func (p *tile) disconnected(now time.Time) bool {
	return p.bare || p.ruled && !p.linked && !p.starting(now)
}

// starting reports whether p's claude has rapt's rules and its session has
// not waited for rapt yet, within connectGrace or, opened by rapt, while
// it may wait for the person (its folder trust prompt).
func (p *tile) starting(now time.Time) bool {
	return p.ruled && !p.linked && (p.launched || now.Sub(p.since) < connectGrace)
}

// busy reports whether p's connected session has not waited for rapt for
// lostAfter: a long turn, or its watcher gone.
func (p *tile) busy(now time.Time) bool {
	return p.connected() && !p.lost.IsZero() && now.Sub(p.lost) >= lostAfter
}

// badge is what p's title says of its claude, "" if it runs none.
func (p *tile) badge(now time.Time) string {
	switch {
	case p.busy(now):
		return "Claude · ◐ Busy"
	case p.connected():
		return "Claude · ● Connected"
	case p.disconnected(now):
		return "Claude · ○ Disconnected"
	case p.ruled:
		return "Claude · ◌ Starting"
	}
	return ""
}

// where is the folder p's claude runs in: as its process says, else its
// tab's.
func (a *App) where(n *node) string {
	if n.p.dir != "" {
		return n.p.dir
	}
	for _, t := range a.tabs {
		for _, l := range t.root.leaves() {
			if l == n {
				return t.dir
			}
		}
	}
	return ""
}

// connect opens the connection popup for n's claude; for a pane that runs
// none, a note says so. Its lines stay short, paths cut in the middle, to
// fit an 80×24 window.
func (a *App) connect(n *node) tea.Cmd {
	p := n.p
	if !p.bare && !p.ruled {
		return a.say("no Claude runs in this pane: type claude to start one", noticeFor)
	}
	dir := a.where(n)
	if p.connected() {
		title, text := "Claude · ● Connected", "rapt can hand this Claude what you give to your agent."
		if p.busy(time.Now()) {
			title, text = "Claude · ◐ Busy", "rapt hands it documents once its current turn ends. If it stays busy while idle, its rapt wake hook stopped: open a new session."
		}
		return a.show(&dialog{
			title: title,
			text:  []string{text},
			items: []string{"Open new session · " + short(dir, 40), "Close"},
			done: func(i int) tea.Cmd {
				if i == 0 {
					return a.launch(dir, false, true)
				}
				return nil
			},
		})
	}
	why := "Started without rapt's connection: rapt can't hand it documents. A running Claude can't be connected."
	if p.ruled {
		why = "Its rapt wake hook doesn't run (hooks turned off?): rapt can't hand it documents."
	}
	return a.show(&dialog{
		title: "Claude · ○ Disconnected",
		text:  []string{why, "A new session opens in a new tab; this one stays."},
		items: []string{"Reconnect · choose a conversation", "Open new session · " + short(dir, 40), "Cancel"},
		done: func(i int) tea.Cmd {
			if i == 0 || i == 1 {
				return a.launch(dir, i == 0, true)
			}
			return nil
		},
	})
}

// short is path cut in the middle to at most w columns.
func short(path string, w int) string {
	if ansi.StringWidth(path) <= w {
		return path
	}
	head := (w - 1) / 3
	n := ansi.StringWidth(path)
	return ansi.Cut(path, 0, head) + "…" + ansi.Cut(path, n-(w-1-head), n)
}

// launch asks Config.Launch, off the UI goroutine, for a connected claude
// in dir (resume: continuing its latest conversation), to open in a new
// tab; fallback: if it can't, the popup offers the registered projects.
func (a *App) launch(dir string, resume, fallback bool) tea.Cmd {
	l := a.cfg.Launch
	if l == nil || dir == "" {
		return a.say("rapt can't open a connected Claude here: no claude with rapt's tools", noticeFor)
	}
	return func() tea.Msg {
		argv, err := l(dir, resume)
		return launchMsg{dir, argv, err, fallback}
	}
}

// launched opens msg's claude in a new tab, with the focus, or says why
// not; from the connection popup, it then offers the registered projects.
func (a *App) launched(msg launchMsg) tea.Cmd {
	if msg.err == nil {
		cmd, err := a.newTabArgv(msg.dir, msg.argv)
		if err == nil {
			a.tabs[a.cur].root.p.launched = true
			a.inbox = false
			a.relayout()
			return cmd
		}
		msg.err = err
	}
	why := fmt.Sprintf("Could not open Claude in %s: %v", short(msg.dir, 40), msg.err)
	var places []Place
	if msg.fallback && a.cfg.Projects != nil {
		places = a.cfg.Projects()
	}
	if len(places) == 0 {
		return a.say(why, noticeFor)
	}
	d := &dialog{title: "Open Claude in a project", text: []string{why + ".", "Open a new connected Claude in one of your projects?"}}
	for _, p := range places {
		d.items = append(d.items, p.Name+" · "+short(p.Dir, 36))
	}
	d.items = append(d.items, "Cancel")
	d.done = func(i int) tea.Cmd {
		if i >= 0 && i < len(places) {
			return a.launch(places[i].Dir, false, false)
		}
		return nil
	}
	return a.show(d)
}

// badgeAt is the pane whose title, in its top border, is at x, y, if it
// runs a claude; nil if none.
func (a *App) badgeAt(f frame, x, y int) *node {
	for n, r := range f.panes {
		if y != r.y || n.p == nil || !n.p.bare && !n.p.ruled {
			continue
		}
		t := a.tabs[a.cur]
		w := ansi.StringWidth(ansi.Truncate(" "+n.p.title(t.zoom && n == t.focus, time.Now())+" ", r.w-4, "…"))
		if x >= r.x+2 && x < r.x+2+w {
			return n
		}
	}
	return nil
}
