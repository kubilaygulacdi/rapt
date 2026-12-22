package inbox

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// menu is the actions menu: a right click on a thread's row, on the
// reading screen or on a gate screen opens it at the click, m (or Enter on
// the reading screen) beside the selected row. It is drawn over the box,
// clipped to it; Up, Down and Enter choose, Esc or a click outside closes
// it; the pointer over an item selects it (hover). Its items are rapt's
// words only. Each presses a key of the row (Model.act) or of the gate
// screen (gateKey).
type menu struct {
	thread   string
	messages []message.Message // the signed thread when this menu opened
	seq      int
	gate     bool   // the gate screen's
	items    []part // an item's words and the key it presses
	x, y     int    // its top-left cell in the box
	sel      int
}

// items are the actions of r, a thread's row, by its state: Open, then
// what applies: on my draft, Approve (not on a draft answer not finished:
// Edit finishes it in my editor), Edit and Delete, and on a request or
// follow-up an older rapt drafted, Delete alone; on an answer
// arrived, Deliver; on a thread of documents with one someone else wrote,
// Give to agent, but while it is handed over, or Retry once its delivery
// failed, both when an earlier one is still held for me; on my draft in
// such a thread too, while one is held. Sent and received threads also have
// Delete for me.
// A draft open in my editor has Open alone.
func (m *Model) items(r row) []part {
	it := []part{{"Open", "open"}}
	if m.editing != nil && m.editing.thread == r.thread {
		return it
	}
	switch r.kind {
	case 'D':
		switch {
		case r.old:
			return append(it, part{"Delete", "delete"})
		case r.todo == "":
			it = append(it, part{"Approve", "approve"})
		}
		it = append(it, part{"Edit", "edit"}, part{"Delete", "delete"})
		it = append(it, m.gives(r)...)
	case 'A':
		it = append(it, part{"Deliver", "deliver"})
	case 't':
		it = append(it, m.gives(r)...)
	}
	if m.canDismiss(r) {
		it = append(it, part{"Delete for me", "dismiss"})
	}
	return it
}

// gives are r's Retry and Give to agent, those that apply.
func (m *Model) gives(r row) (it []part) {
	again := m.retriable(r)
	if again {
		it = append(it, part{"Retry", "retry"})
	}
	if m.givable(r) && (!again || len(m.snap.held[r.thread]) > 0) {
		it = append(it, part{m.giveWords(r), "give"})
	}
	return it
}

// gateItems are the actions of the gate screen g: Approve (or Deliver),
// the exact text or the short view, Edit and Delete on my draft, Back.
func gateItems(g *gate) []part {
	full := map[bool]string{false: "Full text", true: "Short view"}[g.full]
	if g.deliver {
		return []part{{"Deliver", "d"}, {full, "f"}, {"Back", "q"}}
	}
	return []part{{"Approve", "a"}, {full, "f"}, {"Edit", "e"}, {"Delete", "r"}, {"Back", "q"}}
}

// openMenu opens the menu of r's actions with its corner at x, y.
// None opens while a gate screen is open or opening: a row's actions
// never act under one.
func (m *Model) openMenu(r row, x, y int) {
	if !r.item() || r.thread == "" || m.gate != nil || m.opening {
		return
	}
	m.menu = &menu{thread: r.thread, seq: r.seq, messages: m.snap.states[r.thread].Messages, items: m.items(r), x: x, y: y}
}

// size is the menu's width and height: its widest item in a frame.
func (mn *menu) size() (w, h int) {
	for _, it := range mn.items {
		w = max(w, ansi.StringWidth(it.text))
	}
	return w + 4, len(mn.items) + 2
}

// place is where the menu goes in a box w by h: at its corner, moved left
// and up as far as it must to fit.
func (mn *menu) place(w, h int) (x, y int) {
	mw, mh := mn.size()
	return max(min(mn.x, w-mw), 0), max(min(mn.y, h-mh), 0)
}

// lines are the menu's lines, its selected item reversed.
func (mn *menu) lines() []string {
	mw, _ := mn.size()
	out := []string{"┌" + strings.Repeat("─", mw-2) + "┐"}
	for i, it := range mn.items {
		t := " " + pad(it.text, mw-4) + " "
		if i == mn.sel {
			t = rev.Styled(t)
		}
		out = append(out, "│"+t+"│")
	}
	return append(out, "└"+strings.Repeat("─", mw-2)+"┘")
}

// over draws the menu over view, the box's lines, w by h.
func (mn *menu) over(view string, w, h int) string {
	x, y := mn.place(w, h)
	return overlay(view, mn.lines(), x, y, w)
}

// overlay draws box, its lines, over view, w columns wide, with its
// top-left cell at x, y, clipped to view.
func overlay(view string, box []string, x, y, w int) string {
	lines := strings.Split(view, "\n")
	for i, l := range box {
		if y+i >= len(lines) {
			break
		}
		base := pad(lines[y+i], w)
		l = fit(l, w-x)
		lines[y+i] = ansi.Cut(base, 0, x) + ansi.ResetStyle + l + ansi.ResetStyle + ansi.Cut(base, x+ansi.StringWidth(l), w)
	}
	return strings.Join(lines, "\n")
}

// index is the number of the item at x, y in a box w by h, -1 if none,
// and whether x, y is on the menu at all.
func (mn *menu) index(x, y, w, h int) (i int, on bool) {
	mx, my := mn.place(w, h)
	mw, mh := mn.size()
	if x < mx || x >= mx+mw || y < my || y >= my+mh {
		return -1, false
	}
	if i := y - my - 1; i >= 0 && i < len(mn.items) {
		return i, true
	}
	return -1, true
}

// at is the key of the item at x, y in a box w by h, and whether x, y is
// on the menu at all.
func (mn *menu) at(x, y, w, h int) (key string, on bool) {
	i, on := mn.index(x, y, w, h)
	if i < 0 {
		return "", on
	}
	return mn.items[i].key, true
}

// hover selects the item under the pointer at c, as Up and Down do; off
// the items it leaves the selection as it is. It reports whether the
// selection changed.
func (mn *menu) hover(c tea.Mouse, w, h int) bool {
	if i, _ := mn.index(c.X, c.Y, w, h); i >= 0 && i != mn.sel {
		mn.sel = i
		return true
	}
	return false
}

// menuKey handles a key while the menu is open: Up and Down select, Enter
// or space chooses, Esc closes it; other keys do nothing. press is the key
// of the gate screen's item chosen, which Update presses as a key typed
// on it, as a click on one of its buttons is.
func (m *Model) menuKey(k string) (cmd tea.Cmd, press string) {
	mn := m.menu
	switch k {
	case "up", "k":
		mn.sel = (mn.sel + len(mn.items) - 1) % len(mn.items)
	case "down", "j", "tab":
		mn.sel = (mn.sel + 1) % len(mn.items)
	case "esc", "q":
		m.menu = nil
	case "enter", "space":
		return m.choose(mn.items[mn.sel].key)
	}
	return nil, ""
}

// menuClick handles a click while the menu is open: on an item, it
// chooses it; anywhere else it closes the menu, and a right click on a
// row there opens that row's. press is as menuKey's.
func (m *Model) menuClick(c tea.Mouse) (cmd tea.Cmd, press string) {
	k, on := m.menu.at(c.X, c.Y, m.w, m.h)
	switch {
	case k != "":
		return m.choose(k)
	case on:
		return nil, ""
	}
	m.menu = nil
	if c.Button == tea.MouseRight {
		return m.rightClick(c), ""
	}
	return nil, ""
}

// choose closes the menu and does its item: a row's action, or, on the
// gate screen, the key to press there (press).
func (m *Model) choose(k string) (cmd tea.Cmd, press string) {
	mn := m.menu
	m.menu = nil
	if mn.gate {
		if m.gate == nil {
			return nil, ""
		}
		return nil, k
	} else if m.gate != nil || m.opening { // a row's action, never under a gate screen
		return nil, ""
	}
	i := -1
	for n, r := range m.rows() {
		if r.item() && r.thread == mn.thread && r.seq == mn.seq {
			i = n
		}
	}
	// A sync changed the row meanwhile, or what Give to agent gives: nothing
	// is done.
	if i < 0 || k == "give" && !slices.EqualFunc(mn.messages, m.snap.states[mn.thread].Messages, same) {
		m.note = "That row changed meanwhile: open its menu again."
		return nil, ""
	}
	m.cur = i
	if k == "dismiss" {
		m.confirmDismiss(mn)
		return nil, ""
	}
	return m.act(k), ""
}

// rightClick opens a menu at c: the gate screen's, while it reads; on a
// thread's row, that row's, selecting it; on the reading screen, the
// selected row's.
func (m *Model) rightClick(c tea.Mouse) tea.Cmd {
	if c.X < 0 || c.Y < 0 || c.X >= m.w || c.Y >= m.h {
		return nil
	}
	if g := m.gate; g != nil {
		if g.mode == 0 && !g.want && m.w >= gateW && m.h >= gateH { // none while Approve or Deliver waits
			m.menu = &menu{gate: true, items: gateItems(g), x: c.X, y: c.Y}
		}
		return nil
	}
	m.question = nil
	if !m.synced {
		return nil
	}
	if m.thread && (c.X >= m.side() || m.side() == m.w) {
		m.openMenu(m.selected(), c.X, c.Y)
		return nil
	}
	rows, body := m.rows(), m.h-len(m.foot())
	if n, _ := rowAt(rows, m.top(body), c.Y); c.Y < body && n >= 0 && rows[n].item() && rows[n].thread != "" {
		if n != m.cur {
			m.cur, m.scroll, m.parked = n, 0, false
		}
		m.openMenu(rows[n], c.X, c.Y)
	}
	return nil
}

// menuHere opens the selected row's menu from the keyboard: below the
// row, or, on the reading screen alone in the box, at its top.
func (m *Model) menuHere() {
	if m.thread && m.side() == m.w {
		m.openMenu(m.selected(), 2, 1)
		return
	}
	body, rows := m.h-len(m.foot()), m.rows()
	cur := min(m.cur, len(rows)-1)
	off := offsets(rows)
	m.openMenu(m.selected(), 3, off[cur]+height(rows[cur])-m.top(body))
}
