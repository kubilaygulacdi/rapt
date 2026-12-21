package inbox

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/drafts"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

// keysOf is the keys of items.
func keysOf(items []part) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.key)
	}
	return out
}

// TestMenuItems: a row's menu has Open, then only what applies to it.
func TestMenuItems(t *testing.T) {
	for _, c := range []struct {
		name    string
		r       row
		editing bool
		want    []string
		words   []string
	}{
		{"my draft, ready", row{kind: 'D', thread: "T-1", seq: 1}, false, []string{"open", "approve", "edit", "delete"}, []string{"Open", "Approve", "Edit", "Delete"}},
		{"my draft answer, not finished", row{kind: 'D', thread: "T-1", seq: 2, todo: "answer Q6"}, false, []string{"open", "edit", "delete"}, []string{"Open", "Edit", "Delete"}},
		{"my request an older rapt drafted", row{kind: 'D', thread: "T-1", seq: 1, todo: "delete it", old: true}, false, []string{"open", "delete"}, []string{"Open", "Delete"}},
		{"my draft, in my editor", row{kind: 'D', thread: "T-1", seq: 1}, true, []string{"open"}, []string{"Open"}},
		{"an answer arrived", row{kind: 'A', thread: "T-1", seq: 2}, false, []string{"open", "deliver", "dismiss"}, []string{"Open", "Deliver", "Delete for me"}},
		{"a request an older rapt asked", row{kind: 'R', thread: "T-5", seq: 1}, false, []string{"open", "dismiss"}, []string{"Open", "Delete for me"}},
		{"a thread", row{kind: 't', thread: "T-1"}, false, []string{"open", "dismiss"}, []string{"Open", "Delete for me"}},
	} {
		m := New(context.Background(), Deps{})
		if c.editing {
			m.editing = &editing{thread: c.r.thread}
		}
		items := m.items(c.r)
		var words []string
		for _, it := range items {
			words = append(words, it.text)
		}
		if !slices.Equal(keysOf(items), c.want) || !slices.Equal(words, c.words) {
			t.Errorf("%s: %v %v, want %v %v", c.name, keysOf(items), words, c.want, c.words)
		}
	}
}

// TestMenuMouse: a right click on a thread's row selects it and opens its
// menu there, drawn over the box; none on a heading or the TEAM section. A
// click on an item chooses it, outside closes the menu; the keyboard's m,
// Up, Down, Enter and Esc do the same. Open shows the reading screen.
func TestMenuMouse(t *testing.T) {
	m := sidebar()
	m.snap.drafts = map[string]message.Message{"T-3": {Thread: "T-3", Seq: 1}}
	m.SetSize(60, 20)
	right := func(x, y int) { m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseRight}) }
	left := func(x, y int) { m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft}) }
	for _, y := range []int{0, 11} { // the headings
		if right(4, y); m.menu != nil {
			t.Fatalf("a right click on line %d opened a menu", y)
		}
	}
	right(4, 7) // Payment retries, my draft
	if th, _ := m.Selected(); m.menu == nil || th != "T-3" || !slices.Equal(keysOf(m.menu.items), []string{"open", "approve", "edit", "delete"}) {
		t.Fatalf("a right click on my draft: menu %+v, selected %s", m.menu, th)
	}
	v := ansi.Strip(m.View().Content)
	lines := strings.Split(v, "\n")
	col := func(l, s string) int { return ansi.StringWidth(l[:max(strings.Index(l, s), 0)]) }
	if col(lines[7], "┌─────────┐") != 4 || col(lines[9], "│ Approve │") != 4 || col(lines[12], "└") != 4 {
		t.Fatalf("the menu is not drawn at the click:\n%s", v)
	}
	left(30, 2) // outside: closes it, and does nothing else
	if m.menu != nil || m.thread {
		t.Fatalf("a click outside left the menu %v, or opened the thread", m.menu)
	}
	right(4, 7)
	left(6, 8) // Open
	if m.menu != nil || !m.thread {
		t.Fatalf("Open: menu %v, reading screen %v", m.menu, m.thread)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if m.menu == nil || m.menu.items[m.menu.sel].key != "delete" {
		t.Fatalf("m, then down 3 times: menu %+v", m.menu)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.menu != nil || m.question == nil || ansi.Strip(m.View().Content)[strings.LastIndex(ansi.Strip(m.View().Content), "\n")+1:] != "Delete this draft? y / n  [ Yes ] [ No ]" {
		t.Fatalf("Delete: no confirm line:\n%s", ansi.Strip(m.View().Content))
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape}) // any key but y keeps the draft
	if m.question != nil {
		t.Fatal("esc left the question")
	}
	m.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.menu != nil {
		t.Fatal("esc left the menu open")
	}
	m.SetSize(14, 20) // a box narrower than the menu: it is clipped, not wrapped
	m.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	for _, l := range strings.Split(m.View().Content, "\n") {
		if ansi.StringWidth(l) > 14 {
			t.Fatalf("a line wider than the box: %q", ansi.Strip(l))
		}
	}
}

// TestRowButton: the selected thread's row, and no other, ends in ⋯, at
// the same column at every width, with the reading screen beside the rows
// or not; the other rows keep their columns. A left click on it opens the
// row's actions menu, below it, as a right click does; on the rest of the
// row, or on the same column of a row not selected, a left click opens
// the reading screen. Out of focus, no row is selected and none has one.
func TestRowButton(t *testing.T) {
	for _, c := range []struct {
		w, side   int
		cur, line int // the selected row, and its first line
		items     []string
	}{
		{120, 48, 4, 7, []string{"open", "approve", "edit", "delete"}}, // my draft
		{60, 24, 5, 9, []string{"open", "deliver", "dismiss"}},         // an answer arrived
		{30, 30, 2, 3, []string{"open", "dismiss"}},                    // the sidebar alone, a request an older rapt asked
		{24, 24, 4, 7, []string{"open", "approve", "edit", "delete"}},
	} {
		fresh := func() *Model {
			m := sidebar()
			m.snap.drafts = map[string]message.Message{"T-3": {Thread: "T-3", Seq: 1}}
			m.SetSize(c.w, 20)
			m.cur = c.cur
			return m
		}
		m := fresh()
		lines := strings.Split(ansi.Strip(m.View().Content), "\n")
		for i, l := range lines {
			if at := strings.Index(l, "⋯"); (i == c.line) != (at >= 0) || at >= 0 && ansi.StringWidth(l[:at]) != c.side-2 {
				t.Errorf("width %d: line %d has ⋯ at %d, want it at %d on line %d alone:\n%s", c.w, i, ansi.StringWidth(l[:max(at, 0)]), c.side-2, c.line, strings.Join(lines, "\n"))
			}
			l, _, _ = strings.Cut(l, "│")
			if l = strings.TrimRight(l, " "); i != c.line && i < 10 && i%2 == 1 && ansi.StringWidth(l) > c.side-1-btnW { // the rows' first lines
				t.Errorf("width %d: line %d runs into the button's columns: %q", c.w, i, l)
			}
		}

		// A click on ⋯ opens the row's menu, below it; the reading screen
		// stays closed.
		m.Update(tea.MouseClickMsg{X: c.side - 2, Y: c.line, Button: tea.MouseLeft})
		if m.menu == nil || m.thread || !slices.Equal(keysOf(m.menu.items), c.items) {
			t.Fatalf("width %d: a click on ⋯: menu %+v, reading screen %v", c.w, m.menu, m.thread)
		}
		if v := strings.Split(ansi.Strip(m.View().Content), "\n"); !strings.Contains(v[c.line+2], "┌") {
			t.Errorf("width %d: the menu is not below the row:\n%s", c.w, strings.Join(v, "\n"))
		}

		// The rest of the row, either line, opens it on the reading screen.
		for _, y := range []int{c.line, c.line + 1} {
			m = fresh()
			m.Update(tea.MouseClickMsg{X: 4, Y: y, Button: tea.MouseLeft})
			if th, _ := m.Selected(); m.menu != nil || !m.thread || th != m.rows()[c.cur].thread {
				t.Errorf("width %d: a click on the row's line %d: menu %+v, reading screen %v, selected %s", c.w, y, m.menu, m.thread, th)
			}
		}

		// ⋯'s column on a row not selected: that row, on the reading screen.
		m = fresh()
		m.Update(tea.MouseClickMsg{X: c.side - 2, Y: 12, Button: tea.MouseLeft})
		if th, _ := m.Selected(); m.menu != nil || !m.thread || th != "T-8" {
			t.Errorf("width %d: a click at ⋯'s column on another row: menu %+v, reading screen %v, selected %s", c.w, m.menu, m.thread, th)
		}

		// Out of focus, no row has one.
		m = fresh()
		m.Focus(false)
		if v := ansi.Strip(m.View().Content); strings.Contains(v, "⋯") {
			t.Errorf("width %d: ⋯ out of focus:\n%s", c.w, v)
		}
	}
}

// TestRightClickReading: a right click on the reading screen opens the
// actions of the row it shows; a left click on a row opens it.
func TestRightClickReading(t *testing.T) {
	m := sidebar()
	m.SetSize(120, 20)
	m.Update(tea.MouseClickMsg{X: 4, Y: 9, Button: tea.MouseLeft}) // Refund states, an answer
	if th, _ := m.Selected(); th != "T-4" || !m.thread {
		t.Fatalf("a left click on a row: selected %s, reading screen %v", th, m.thread)
	}
	m.Update(tea.MouseClickMsg{X: 90, Y: 4, Button: tea.MouseRight})
	if m.menu == nil || !slices.Equal(keysOf(m.menu.items), []string{"open", "deliver", "dismiss"}) {
		t.Fatalf("a right click on the reading screen: %+v", m.menu)
	}
}

// fakeFlow is a flow with only its drafts, audit log and data directory,
// in a temporary directory: enough for Edit and Delete.
func fakeFlow(t *testing.T) *flow.Flow {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil { // private to me, as rapt's data directory
		t.Fatal(err)
	}
	log := audit.New(filepath.Join(dir, "audit.log"))
	return &flow.Flow{Drafts: drafts.New(filepath.Join(dir, "drafts"), log), Log: log, Data: dir}
}

// drafted is m on f, with my request draft saved there as its one row.
func drafted(t *testing.T, f *flow.Flow) (*Model, message.Message) {
	t.Helper()
	dr, _ := request(t, "c")
	if err := f.Drafts.Save(dr); err != nil {
		t.Fatal(err)
	}
	m := New(context.Background(), Deps{Open: func(context.Context) (*flow.Flow, error) { return f, nil }, Now: func() time.Time { return clock }})
	m.synced, m.focused = true, true
	m.snap.secs[0] = []row{{kind: 'D', thread: dr.Thread, seq: dr.Seq, title: "Refund webhook", project: "core-api", who: "Bora", glyph: needs}}
	m.snap.drafts = map[string]message.Message{dr.Thread: dr}
	m.SetSize(80, 12)
	m.cur = 2 // below the Inbox's and the Outbox's headings
	return m, dr
}

// events is the audit log's events.
func events(t *testing.T, f *flow.Flow) []audit.Event {
	t.Helper()
	es, err := f.Log.Read()
	if err != nil {
		t.Fatal(err)
	}
	var out []audit.Event
	for _, e := range es {
		out = append(out, e.Event)
	}
	return out
}

// TestDeleteConfirm: Delete asks "Delete this draft? y / n" with [ Yes ]
// and [ No ]: y or a click on Yes deletes the draft, audited, and says
// nothing was sent; n, a click on No or any other key keeps it.
func TestDeleteConfirm(t *testing.T) {
	yes, no := len("Delete this draft? y / n  ")+2, len("Delete this draft? y / n  [ Yes ] ")+2
	for _, c := range []struct {
		name    string
		answer  tea.Msg
		deleted bool
	}{
		{"y", tea.KeyPressMsg{Code: 'y', Text: "y"}, true},
		{"a click on Yes", tea.MouseClickMsg{X: yes, Y: 11, Button: tea.MouseLeft}, true},
		{"n", tea.KeyPressMsg{Code: 'n', Text: "n"}, false},
		{"a click on No", tea.MouseClickMsg{X: no, Y: 11, Button: tea.MouseLeft}, false},
		{"another key", tea.KeyPressMsg{Code: 'x', Text: "x"}, false},
		{"esc", tea.KeyPressMsg{Code: tea.KeyEscape}, false},
	} {
		f := fakeFlow(t)
		m, dr := drafted(t, f)
		m.act("delete")
		_, cmd := m.Update(c.answer)
		if m.question != nil {
			t.Fatalf("%s: the question stays", c.name)
		}
		if cmd != nil {
			msg := cmd()
			if _, ok := msg.(deleted); !ok {
				t.Fatalf("%s: %T, want deleted", c.name, msg)
			}
			m.Update(msg)
		}
		_, err := f.DraftAt(dr.Thread, dr.Seq)
		if gone := err != nil; gone != c.deleted {
			t.Errorf("%s: deleted %v (%v), want %v", c.name, gone, err, c.deleted)
		}
		if c.deleted && (!strings.Contains(m.note, "nothing was sent") || m.bad || !slices.Contains(events(t, f), audit.DraftDeleted)) {
			t.Errorf("%s: note %q, audit %v", c.name, m.note, events(t, f))
		}
	}
}

// TestEditRoundTrip: Edit writes the draft's text, the markdown below the
// front matter, to a file in rapt's data directory (0600), holds the
// thread's approve lock, and has my editor run on it (EditRun, Deps.Editor).
// What the editor left becomes the draft, audited; text rapt can't read,
// a draft over the size limit or an editor that failed keeps the draft as
// it was, saying why. The file goes, the lock is released.
func TestEditRoundTrip(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(body string) string
		fail error // the editor's exit
		took time.Duration
		body func(old string) string
		note string
		bad  bool
	}{
		{"an edit", func(b string) string { return strings.Replace(b, "\nc\n", "\nMore context.\n", 1) },
			nil, 0, func(b string) string { return strings.Replace(b, "\nc\n", "\nMore context.\n", 1) }, "Saved your edit of Refund webhook.", false},
		{"CRLF line ends", func(b string) string {
			return strings.ReplaceAll(strings.Replace(b, "\nc\n", "\nWindows.\n", 1), "\n", "\r\n")
		}, nil, 0, func(b string) string { return strings.Replace(b, "\nc\n", "\nWindows.\n", 1) }, "Saved your edit", false},
		{"no change", func(b string) string { return b }, nil, 0, func(b string) string { return b }, "No change: the draft is as it was.", false},
		{"an editor that returned at once", func(b string) string { return b }, nil, time.Second, func(b string) string { return b },
			"Your editor returned at once; nothing was changed. Set EDITOR to an editor that waits (for example code --wait).", true},
		{"no question left", func(b string) string { return strings.Replace(b, "**Q1.** Why?", "Why?", 1) },
			nil, 0, func(b string) string { return b }, "your edit was not saved, the draft is as it was: the text has no **Q<n>.** line", true},
		{"over the size limit", func(b string) string { return b + strings.Repeat("x", message.MaxSize) },
			nil, 0, func(b string) string { return b }, "your edit was not saved, the draft is as it was", true},
		{"the editor failed", func(b string) string { return "gone" }, errors.New("exit status 1"), 0,
			func(b string) string { return b }, "your editor stopped with an error (exit status 1): the draft is as it was", true},
	} {
		f := fakeFlow(t)
		m, dr := drafted(t, f)
		at := clock
		m.deps.Now = func() time.Time { return at }
		var file string
		m.deps.Editor = func(p string) ([]string, error) { file = p; return []string{"fake-editor", p}, nil }
		cmd := m.act("edit")
		if cmd == nil {
			t.Fatalf("%s: Edit did nothing: %s", c.name, m.note)
		}
		_, cmd = m.Update(cmd())
		run, ok := cmd().(EditRun)
		if argv, dir, _ := run.Run(); !ok || !slices.Equal(argv, []string{"fake-editor", file}) || dir != f.Data {
			t.Fatalf("%s: %v %q, want the editor on %s in %s", c.name, argv, dir, file, f.Data)
		}
		st, err := os.Stat(file)
		if err != nil || filepath.Dir(file) != f.Data || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
			t.Fatalf("%s: the file %s: %v %v", c.name, file, st, err)
		}
		if b, _ := os.ReadFile(file); string(b) != dr.Body {
			t.Fatalf("%s: the file holds %q, want the draft's text %q", c.name, b, dr.Body)
		}
		if _, err := f.Lock(dr.Thread); err == nil {
			t.Fatalf("%s: the approve lock is free while the editor runs", c.name)
		}
		if m.thread || m.items(m.selected())[len(m.items(m.selected()))-1].key != "open" {
			t.Errorf("%s: while editing, the row's menu %v", c.name, keysOf(m.items(m.selected())))
		}
		if err := os.WriteFile(file, []byte(c.edit(dr.Body)), 0o600); err != nil {
			t.Fatal(err)
		}
		at = clock.Add(cmp.Or(c.took, time.Minute)) // how long the editor ran
		_, cmd = m.Update(run.Done(c.fail))
		m.Update(cmd())
		if !strings.Contains(m.note, c.note) || m.bad != c.bad || m.editing != nil {
			t.Errorf("%s: note %q (bad %v), want %q (bad %v)", c.name, m.note, m.bad, c.note, c.bad)
		}
		now, err := f.DraftAt(dr.Thread, dr.Seq)
		if err != nil || now.Body != c.body(dr.Body) {
			t.Errorf("%s: the draft is now %q (%v), want %q", c.name, now.Body, err, c.body(dr.Body))
		}
		if edited := slices.Contains(events(t, f), audit.DraftEdited); edited != (now.Body != dr.Body) {
			t.Errorf("%s: draft.edited audited %v", c.name, edited)
		}
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the file stays: %v", c.name, err)
		}
		unlock, err := f.Lock(dr.Thread)
		if err != nil {
			t.Errorf("%s: the lock stays: %v", c.name, err)
		} else {
			unlock()
		}
	}
}

// TestEditClose: an edit still open when the inbox closes (rapt quits)
// releases the lock and removes its file.
func TestEditClose(t *testing.T) {
	f := fakeFlow(t)
	m, dr := drafted(t, f)
	m.deps.Editor = func(p string) ([]string, error) { return []string{"fake-editor", p}, nil }
	_, cmd := m.Update(m.act("edit")())
	run := cmd().(EditRun)
	argv, _, _ := run.Run()
	m.Close()
	if _, err := os.Stat(argv[1]); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file stays: %v", err)
	}
	if unlock, err := f.Lock(dr.Thread); err != nil {
		t.Errorf("the lock stays: %v", err)
	} else {
		unlock()
	}
}

// TestApproveOpens: the menu's Approve opens the approve screen asking for
// the confirm line at once (gate.want): with nothing left out of the short
// view and every line on screen, the confirm line follows; when the short
// view leaves lines out (flow.Unshown), the exact bytes show first, and the
// confirm line only once their last line has been on screen. Flags not
// acknowledged hold it back, saying so.
func TestApproveOpens(t *testing.T) {
	id := func(h string) string { return h }
	whole, wholeFile, q := answer(t, "In refunds.Advance.")
	long, longFile, _ := answer(t, "In refunds.Advance.\n\n"+strings.Repeat("More.\n", 30))
	for _, c := range []struct {
		name    string
		msg     message.Message
		file    []byte
		flagged bool
		h       int
		confirm bool
		full    bool
		note    string
	}{
		{"all shown", whole, wholeFile, false, 40, true, false, ""},
		{"lines left out, the full text fits", long, longFile, false, 400, true, true, ""},
		{"lines left out, the full text scrolls", long, longFile, false, 20, false, true, "Read to the end first: "},
		{"a flag", whole, wholeFile, true, 40, false, false, "1 scanner flag isn't acknowledged yet"},
	} {
		m := New(context.Background(), Deps{Drain: func() error { return nil }})
		m.SetSize(100, c.h)
		g := &gate{out: flow.Outgoing{Msg: c.msg, Bytes: c.file}, data: c.file, ask: "Answer Ada?", sum: flow.Summary(c.msg, q, id), want: true, unlock: func() {}}
		if c.flagged {
			g.flags, g.acked = []scan.Flag{{Line: 3, Rule: "r1"}}, []bool{false}
		}
		m.opening = true
		_, cmd := m.Update(opened{g: g})
		if cmd == nil {
			t.Fatalf("%s: Approve asked nothing", c.name)
		}
		_, cmd = m.Update(cmd())
		if (cmd != nil) != c.confirm || (g.mode == 'w') != c.confirm || g.full != c.full || !strings.Contains(ansi.Strip(m.View().Content), c.note) {
			t.Errorf("%s: confirm %v (mode %q), full %v, note %q", c.name, cmd != nil, g.mode, g.full, g.note)
		}
		if v := ansi.Strip(m.View().Content); !c.confirm && (g.dialog() || strings.Contains(v, "[ Yes ]")) {
			t.Errorf("%s: Yes shows before all was read and acknowledged:\n%s", c.name, v)
		}
	}
	// Opened with no ask for the confirm line (not want), it shows none.
	m := New(context.Background(), Deps{Drain: func() error { return nil }})
	m.SetSize(100, 40)
	g := &gate{out: flow.Outgoing{Msg: whole, Bytes: wholeFile}, data: wholeFile, sum: flow.Summary(whole, q, id), unlock: func() {}}
	m.opening = true
	if m.Update(opened{g: g}); g.mode == 'w' || g.mode == confirming {
		t.Errorf("a gate opened without Approve asked for the confirm line")
	}
}

// TestGateMenu: a right click on the approve screen opens its actions,
// none on the deliver screen but Deliver, the text and Back; Approve there
// asks for the confirm line as the a key does. While the gate drains or
// confirms, no menu opens.
func TestGateMenu(t *testing.T) {
	id := func(h string) string { return h }
	whole, wholeFile, q := answer(t, "In refunds.Advance.")
	m := New(context.Background(), Deps{Drain: func() error { return nil }})
	m.SetSize(100, 40)
	g := &gate{out: flow.Outgoing{Msg: whole, Bytes: wholeFile}, data: wholeFile, sum: flow.Summary(whole, q, id), unlock: func() {}}
	m.gate = g
	m.Update(tea.MouseClickMsg{X: 10, Y: 5, Button: tea.MouseRight})
	if m.menu == nil || !slices.Equal(keysOf(m.menu.items), []string{"a", "f", "e", "r", "q"}) || m.menu.items[0].text != "Approve" {
		t.Fatalf("the approve screen's menu: %+v", m.menu)
	}
	_, cmd := m.Update(tea.MouseClickMsg{X: 12, Y: 6, Button: tea.MouseLeft}) // Approve
	if cmd == nil || g.mode != 'w' || m.menu != nil {
		t.Fatalf("Approve in the gate's menu: mode %q, menu %v", g.mode, m.menu)
	}
	m.Update(tea.MouseClickMsg{X: 10, Y: 5, Button: tea.MouseRight})
	if m.menu != nil {
		t.Error("a menu opened while the gate drains")
	}
	m.gate = &gate{deliver: true, ans: flow.Msg{Msg: whole}, data: wholeFile, sum: flow.Summary(whole, q, id), unlock: func() {}}
	m.Update(tea.MouseClickMsg{X: 10, Y: 5, Button: tea.MouseRight})
	if m.menu == nil || !slices.Equal(keysOf(m.menu.items), []string{"d", "f", "q"}) {
		t.Fatalf("the deliver screen's menu: %+v", m.menu)
	}
	if v := ansi.Strip(m.View().Content); !strings.Contains(v, "│ Deliver") {
		t.Errorf("the menu is not drawn over the gate:\n%s", v)
	}
}

// The workspace's narrow sidebar still has room for both mouse targets.
func TestDismissNarrow(t *testing.T) {
	for _, button := range []string{"[ Yes ]", "[ No ]"} {
		m := sidebar()
		m.SetSize(30, 20)
		yes := false
		m.question = &question{"Delete for me?", func() tea.Cmd { yes = true; return nil }}
		lines := strings.Split(ansi.Strip(m.View().Content), "\n")
		line := lines[len(lines)-1]
		if !strings.Contains(line, "Delete for me? [ Yes ] [ No ]") {
			t.Fatalf("truncated confirmation %q", line)
		}
		m.Update(tea.MouseClickMsg{X: strings.Index(line, button) + 2, Y: 19, Button: tea.MouseLeft})
		if m.question != nil || yes != (button == "[ Yes ]") {
			t.Fatalf("wrong action for %s", button)
		}
	}
}

// Another window can remove the last row while an agent is starting.
func TestDismissDuringHandoff(t *testing.T) {
	m := New(t.Context(), Deps{})
	m.giving["T-1"] = &giving{}
	if m.spinTick() == nil {
		t.Fatal("removing the row stopped retries for a pending handoff")
	}
	delete(m.giving, "T-1")
	m.ticking = false
	if m.spinTick() != nil {
		t.Fatal("kept retrying after the handoff finished")
	}
}
