package inbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

// TestNoRowActionUnderGate: a row's menu never stays over a gate screen,
// nor opens under one, open or opening; a row's action never runs then;
// a gate that opens while another is open never replaces it, and its lock
// is released; nothing opens by itself while a menu is open.
func TestNoRowActionUnderGate(t *testing.T) {
	f := fakeFlow(t)
	m, _ := drafted(t, f)
	m.SetSize(100, 30)
	right := func() { m.Update(tea.MouseClickMsg{X: 4, Y: 2, Button: tea.MouseRight}) }

	m.opening = true // Approve chosen, the hub sync slow
	right()
	m.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	if m.menu != nil || m.act("approve") != nil || m.act("edit") != nil {
		t.Fatalf("a row's menu or action while a gate opens: %+v", m.menu)
	}

	m.opening = false
	right() // a menu open as the gate arrives
	if m.menu == nil {
		t.Fatal("no menu on the row")
	}
	var unlocked [2]int
	g1 := &gate{unlock: func() { unlocked[0]++ }}
	m.opening = true
	m.Update(opened{g: g1})
	if m.gate != g1 || m.menu != nil {
		t.Fatalf("the gate opened under the menu: gate %v, menu %+v", m.gate == g1, m.menu)
	}
	m.menu = &menu{thread: m.selected().thread, seq: m.selected().seq, items: []part{{"Edit", "edit"}}} // a stale one
	if cmd, press := m.choose("edit"); cmd != nil || press != "" || m.editing != nil {
		t.Fatal("a row's action ran under the gate")
	}
	g2 := &gate{unlock: func() { unlocked[1]++ }}
	m.opening = true
	m.Update(opened{g: g2})
	if m.gate != g1 || unlocked != [2]int{0, 1} || m.opening {
		t.Fatalf("a second gate: open %v, unlocked %v, opening %v", m.gate == g1, unlocked, m.opening)
	}
	m.closeGate("", nil)
	if unlocked[0] != 1 {
		t.Fatal("the gate's lock was not released on close")
	}

	m.pending = []pend{{m.selected().thread, clock}}
	m.menu = &menu{items: []part{{"Open", "open"}}}
	if m.openPending() != nil || m.opening || len(m.pending) != 1 {
		t.Fatal("a draft opened by itself while a menu was open")
	}
}

// TestDeleteChanged: Delete deletes the draft as it was read, nothing
// else: one that changed between the question and y stays, and the note
// says so. From the approve screen, the draft it showed is deleted.
func TestDeleteChanged(t *testing.T) {
	f := fakeFlow(t)
	m, dr := drafted(t, f)
	m.act("delete")
	changed := dr
	changed.Body = strings.Replace(dr.Body, "\nc\n", "\nAn agent's edit.\n", 1)
	if err := f.Drafts.Save(changed); err != nil {
		t.Fatal(err)
	}
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m.Update(cmd())
	if now, err := f.DraftAt(dr.Thread, dr.Seq); err != nil || now.Body != changed.Body || !m.bad || !strings.Contains(m.note, "Nothing was deleted: the draft changed since you saw it.") {
		t.Fatalf("a changed draft: %v, note %q", err, m.note)
	}

	m.gate = &gate{out: flow.Outgoing{Msg: changed}, unlock: func() {}}
	m.SetSize(100, 30)
	m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	if m.gate != nil || m.question == nil {
		t.Fatal("r on the approve screen did not ask")
	}
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m.Update(cmd())
	if _, err := f.DraftAt(dr.Thread, dr.Seq); err == nil || m.bad {
		t.Fatalf("the draft the screen showed stays: note %q", m.note)
	}
}

// TestWantedScroll: while the confirm line is asked for, the short view
// scrolls as ever: no key but one that acknowledges flags jumps to the
// exact bytes. Acknowledging the last flag does, when the short view
// leaves lines out.
func TestWantedScroll(t *testing.T) {
	id := func(h string) string { return h }
	long, longFile, q := answer(t, "In refunds.Advance.\n\n"+strings.Repeat("More.\n", 30))
	m := New(context.Background(), Deps{Drain: func() error { return nil }})
	m.SetSize(100, 12)
	g := &gate{out: flow.Outgoing{Msg: long, Bytes: longFile}, data: longFile, ask: "Answer Ada?", sum: flow.Summary(long, q, id), unlock: func() {},
		flags: []scan.Flag{{Line: 1, Rule: "r1"}}, acked: []bool{false}}
	m.gate = g
	key := func(k string, code rune) { m.Update(tea.KeyPressMsg{Code: code, Text: k}) }
	key("a", 'a')
	if !g.want || g.full {
		t.Fatalf("a with a flag left: want %v, full %v", g.want, g.full)
	}
	for _, k := range []rune{tea.KeyDown, tea.KeyPgDown, tea.KeyEnd, tea.KeyUp} {
		key("", k)
		if g.full || g.mode != 0 {
			t.Fatalf("a scroll key jumped to the exact bytes (mode %q)", g.mode)
		}
	}
	key("A", 'A')
	key("y", 'y') // every flag acknowledged: the exact bytes, from their top
	if !g.full || g.top != 0 || !g.want {
		t.Fatalf("the last flag acknowledged: full %v, top %d", g.full, g.top)
	}
	key("f", 'f') // the short view again: it scrolls, and stays
	key("", tea.KeyDown)
	if g.full {
		t.Fatal("down in the short view jumped to the exact bytes")
	}
}

// TestSweepEdits: an edit that starts removes the files of edits left
// behind over a day old, rapt's own names only.
func TestSweepEdits(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-48 * time.Hour)
	files := map[string]bool{".edit-T-1-1.md": false, ".edit-T-1-2.md": true, "notes.md": true, ".edit-T-1-3.txt": true} // kept?
	for name := range files {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if name != ".edit-T-1-2.md" { // the fresh one
			if err := os.Chtimes(p, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	sweepEdits(dir, time.Now())
	for name, kept := range files {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != kept {
			t.Errorf("%s: kept %v, want %v", name, err == nil, kept)
		}
	}
}
