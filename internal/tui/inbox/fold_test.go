package inbox

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

const foldThread = "T-7f3k9q"

var foldAt = time.Date(2026, 12, 3, 10, 4, 0, 0, time.UTC)

// doc is document seq of the thread, titled "Doc <seq>", n lines long.
func doc(seq int, from string, n int) flow.Msg {
	var b strings.Builder
	fmt.Fprintf(&b, "# Doc %d\n\n", seq)
	for i := range n {
		fmt.Fprintf(&b, "Line %d of %d.\n", i+1, seq)
	}
	return flow.Msg{Path: fmt.Sprint("p", seq), Sum: fmt.Sprint("s", seq), Msg: message.Message{Thread: foldThread, Kind: message.KindDocument, Seq: seq, From: from,
		To: message.To{Project: "core-api", Owners: []string{"bora"}}, Created: foldAt.Add(time.Duration(seq) * time.Hour), Body: b.String()}}
}

// note is doc as a note of one line.
func note(seq int, from string) flow.Msg {
	x := doc(seq, from, 0)
	x.Msg.Kind, x.Msg.Body = message.KindNote, "A short note.\n"
	return x
}

// folding is ada's inbox with one thread of xs, her draft of n lines last
// if draft > 0, and what Deps.KeepOpened kept.
type folding struct {
	*Model
	t    *testing.T
	kept map[string]string
}

func newFolding(t *testing.T, w, h, draft int, xs ...flow.Msg) *folding {
	f := &folding{t: t, kept: map[string]string{}}
	f.Model = New(context.Background(), Deps{
		Now:        func() time.Time { return foldAt.Add(48 * time.Hour) },
		Tick:       func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil },
		KeepOpened: func(got map[string]string) { maps.Copy(f.kept, got) },
	})
	f.synced, f.snap = true, foldSnap(draft, xs...)
	f.SetSize(w, h)
	f.cur = 1
	return f
}

func foldSnap(draft int, xs ...flow.Msg) snapshot {
	s := snapshot{panes: map[string]*pane{}, me: "ada", names: map[string]string{"ada": "Ada", "bora": "Bora"}, drafts: map[string]message.Message{}, held: map[string][]flow.Msg{}, ahead: map[string][]flow.Msg{},
		views: map[string][]flow.Msg{foldThread: xs}}
	var ms []message.Message
	r := row{kind: 't', thread: foldThread, title: "Doc 1", project: "core-api", who: "Bora", glyph: needs, status: "replied", full: "Bora replied", from: "bora"}
	for _, x := range xs {
		if x.Err != nil {
			continue
		}
		if ms = append(ms, x.Msg); x.Msg.From != "ada" {
			if r.ver = x.Msg.Seq; x.Msg.Kind == message.KindDocument {
				r.give, r.sum, r.path = x.Msg.Seq, x.Sum, x.Path
			}
		}
	}
	s.states = map[string]message.Thread{foldThread: {ID: foldThread, Messages: ms}}
	if draft > 0 {
		d := doc(len(xs)+1, "ada", draft).Msg
		d.ID, d.Version = message.NewID(foldAt), 1
		if len(ms) > 0 {
			d.InReplyTo = message.NewID(foldAt)
		}
		s.drafts[foldThread] = d
		r.kind, r.seq, r.ver, r.full = 'D', d.Seq, d.Seq, "Your document, not sent yet"
	}
	s.secs[0] = []row{r}
	return s
}

func (f *folding) press(codes ...rune) {
	for _, c := range codes {
		f.Update(tea.KeyPressMsg{Code: c})
	}
}

// screen is the reading screen's lines.
func (f *folding) screen() (out []string) {
	lines := strings.Split(ansi.Strip(f.View().Content), "\n")
	for _, l := range lines[:f.body()] {
		if f.side() < f.w {
			_, l, _ = strings.Cut(l, "│")
		}
		out = append(out, strings.TrimRight(l, " "))
	}
	return out
}

// at is the screen line that starts with s, -1 for none.
func (f *folding) at(s string) int {
	return slices.IndexFunc(f.screen(), func(l string) bool { return strings.HasPrefix(strings.TrimLeft(l, " "), s) }) // past a text's margin
}

func (f *folding) want(when string, starts ...string) {
	f.t.Helper()
	for _, s := range starts {
		if f.at(s) < 0 {
			f.t.Fatalf("%s: no line starts with %q:\n%s", when, s, strings.Join(f.screen(), "\n"))
		}
	}
}

func (f *folding) not(when string, starts ...string) {
	f.t.Helper()
	for _, s := range starts {
		if f.at(s) >= 0 {
			f.t.Fatalf("%s: a line starts with %q:\n%s", when, s, strings.Join(f.screen(), "\n"))
		}
	}
}

// click is a left click on the reading screen's line that starts with s.
func (f *folding) click(s string) {
	f.t.Helper()
	f.want("to click", s)
	x := 3
	if f.side() < f.w {
		x += f.side()
	}
	f.Update(tea.MouseClickMsg{X: x, Y: f.at(s), Button: tea.MouseLeft})
}

func (f *folding) opened(when string, seqs ...int) {
	f.t.Helper()
	want := map[string]string{}
	for _, s := range seqs {
		want[fmt.Sprint("p", s)] = fmt.Sprint("s", s)
	}
	got := maps.Clone(f.kept)
	maps.DeleteFunc(got, func(k, _ string) bool { return strings.HasPrefix(k, ShownHeld) })
	if !maps.Equal(got, want) {
		f.t.Fatalf("%s: opened %v, want %v", when, got, want)
	}
}

func alternating(n, lines int) (xs []flow.Msg) {
	for i := 1; i <= n; i++ {
		xs = append(xs, doc(i, []string{"bora", "ada"}[i%2], lines))
	}
	return xs
}

// TestOpenLatest: opening a thread shows its latest document's text on the
// first screen, however many came before it and however small the box, at
// each width it is then laid out at; opened again, scrolled and expanded
// before or not, it does so again.
func TestOpenLatest(t *testing.T) {
	for _, n := range []int{1, 2, 3, 7, 40} {
		for _, size := range [][2]int{{128, 40}, {80, 25}, {87, 17}, {38, 17}, {30, 40}, {34, 12}, {60, 10}, {80, 8}} {
			f := newFolding(t, size[0], size[1], 0, alternating(n, 60)...)
			latest := func(when string) {
				t.Helper()
				f.want(fmt.Sprintf("%d documents, %v, %s", n, size, when), fmt.Sprintf("Line 1 of %d.", n))
			}
			f.press(tea.KeyEnter)
			latest("opened")
			f.SetSize(128, 30)
			latest("wider")
			f.SetSize(size[0], size[1])
			latest("back")
			f.press(tea.KeyHome)
			if f.View(); n > 1 {
				f.press(tea.KeyTab, tea.KeyEnter)
			}
			f.press(tea.KeyPgDown, tea.KeyEscape, tea.KeyEnter)
			latest("opened again")
		}
	}
}

// TestFoldInPlace: a click on an earlier title opens it where it is, and
// folds it again, each on its own, after a scroll too; nothing else opens.
// Only what showed in full counts as opened.
func TestFoldInPlace(t *testing.T) {
	f := newFolding(t, 128, 40, 0, alternating(4, 10)...)
	f.press(tea.KeyEnter)
	f.want("opened", "▸ You · Doc 1", "▸ Bora · Doc 2 · unread", "▸ You · Doc 3", "── Bora · document")
	f.opened("opened", 4)

	y := f.at("▸ Bora · Doc 2")
	f.click("▸ Bora · Doc 2")
	if f.at("▾ Bora · document") != y {
		t.Fatalf("not opened in place, at %d:\n%s", y, strings.Join(f.screen(), "\n"))
	}
	f.want("Doc 2 open", "Line 1 of 2.", "Line 1 of 4.", "▸ You · Doc 1", "▸ You · Doc 3")
	f.opened("Doc 2 open", 2, 4)
	f.click("▸ You · Doc 3") // both open
	f.want("both open", "Line 1 of 2.", "Line 1 of 3.")
	f.click("▾ Bora · document")
	f.want("Doc 2 folded", "▸ Bora · Doc 2 · 3 Dec", "Line 1 of 3.")
	f.not("Doc 2 folded", "Line 1 of 2.")

	// After a scroll, the title under the pointer is the one that opens.
	f.SetSize(128, 14)
	f.press(tea.KeyHome, tea.KeyDown, tea.KeyDown)
	y = f.at("▸ 2 earlier documents")
	f.click("▸ 2 earlier documents")
	if f.at("▾ Earlier documents") != y {
		t.Fatalf("the older ones, not in place:\n%s", strings.Join(f.screen(), "\n"))
	}
	f.click("▸ You · Doc 1")
	f.want("scrolled", "▾ You · document", "Line 1 of 1.")
	f.click("Line 1 of 1.") // text: nothing
	f.want("text clicked", "▾ You · document", "Line 1 of 1.")

	// A click on a title beside the rows, the thread not open: opens both.
	f = newFolding(t, 128, 40, 0, alternating(4, 10)...)
	f.screen()
	f.opened("a preview")
	f.click("▸ Bora · Doc 2")
	if f.opened("from the preview", 2, 4); !f.thread {
		t.Fatal("a click on a title did not open the thread")
	}
}

// TestFoldKeys: Tab selects each heading in turn, round and back, Enter and
// Space open and fold the one selected; Enter with none selected on the
// screen opens the menu, as m does.
func TestFoldKeys(t *testing.T) {
	f := newFolding(t, 128, 40, 60, alternating(3, 60)...)
	f.press(tea.KeyEnter)
	f.want("opened", "▸ You · Doc 1", "▸ Bora · Doc 2")
	picked := func(when, want string) {
		t.Helper()
		f.View()
		if h, ok := f.chosen(f.selected()); !ok || h.key != want {
			t.Fatalf("%s: selected %q (%v), want %q", when, h.key, ok, want)
		}
	}
	f.press(tea.KeyTab)
	picked("tab", "p1")
	f.press(tea.KeyTab)
	picked("tab", "p2")
	f.press(tea.KeyEnter)
	if f.want("enter", "▾ Bora · document", "Line 1 of 2."); f.menu != nil {
		t.Fatal("enter on a title opened the menu")
	}
	f.press(tea.KeySpace)
	f.want("space", "▸ Bora · Doc 2")
	f.press(tea.KeyTab)
	picked("tab", "p3")
	f.press(tea.KeyTab) // below the screen: it scrolls there
	picked("tab", draftKey)
	f.want("tab", "── draft · ")
	f.press(tea.KeyTab)
	picked("round", "p1")
	f.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	picked("back", draftKey)
	f.press(tea.KeyHome)
	f.View()
	f.press(tea.KeyEnter)
	if f.menu == nil {
		t.Fatal("enter with no title selected on the screen: no menu")
	}
}

// TestFoldPaging: PgDn from the top shows every line of the thread, though
// the last line of a screen may name what is below; that line, clicked,
// goes there. My draft counts as read only once its end shows.
func TestFoldPaging(t *testing.T) {
	for _, h := range []int{5, 7, 8, 12, 17, 25, 40} {
		f := newFolding(t, 60, h, 25, append(alternating(3, 30), note(4, "bora"))...)
		f.press(tea.KeyEnter)
		f.View()
		if _, ok := f.reads[foldThread]; ok {
			t.Fatalf("height %d: the draft counts as read as the thread opens", h)
		}
		f.press(tea.KeyHome)
		saw := map[string]bool{}
		for range 80 {
			for _, l := range f.screen() {
				saw[l] = true
			}
			f.press(tea.KeyPgDown)
		}
		for _, seq := range []int{3, 5} {
			for i := 1; i <= map[int]int{3: 30, 5: 25}[seq]; i++ {
				if l := fmt.Sprintf("Line %d of %d.", i, seq); !saw[l] {
					t.Errorf("height %d: PgDn never showed %q", h, l)
				}
			}
		}
		if _, ok := f.reads[foldThread]; !saw["A short note."] || !ok {
			t.Errorf("height %d: the note shown %v, the draft read %v", h, saw["A short note."], ok)
		}
	}
	f := newFolding(t, 128, 25, 25, append(alternating(3, 60), note(4, "bora"))...)
	f.press(tea.KeyEnter)
	f.click("↓ Bora · note: A short note.")
	f.want("the note", "── Bora · note", "A short note.", "── draft · ")
}

// TestFoldSync: what a sync brings while a thread is open comes as a title,
// moves nothing and is not opened; opened again, it shows.
func TestFoldSync(t *testing.T) {
	xs := alternating(4, 8)
	f := newFolding(t, 128, 40, 0, xs[:3]...)
	f.press(tea.KeyEnter)
	f.click("▸ Bora · Doc 2")
	before := f.screen()
	f.Update(snapMsg{snapshot: foldSnap(0, xs...)})
	after := f.screen()
	i := f.at("▸ Bora · Doc 4 · unread")
	if i < 0 || !slices.Equal(before[:i], after[:i]) {
		t.Fatalf("a sync moved it:\n%s\n---\n%s", strings.Join(before, "\n"), strings.Join(after, "\n"))
	}
	f.opened("synced", 2)
	f.press(tea.KeyEscape, tea.KeyEnter)
	f.want("opened again", "▸ Bora · Doc 2", "Line 1 of 4.")
	f.opened("opened again", 2, 4)
}

// TestFoldHeld: a held document folded is not shown: Give to agent shows
// every such one in full first, from the first of them, and only then
// gives; one opened by hand counts too. One my agent read before me keeps
// its row until its own title is opened.
func TestFoldHeld(t *testing.T) {
	xs := []flow.Msg{doc(1, "ada", 5), doc(2, "bora", 40), doc(3, "bora", 5), doc(4, "bora", 40), doc(5, "bora", 5)}
	f := newFolding(t, 128, 30, 0, xs...)
	f.snap.held[foldThread] = []flow.Msg{xs[1], xs[3]}
	f.press(tea.KeyEnter)
	f.want("opened", "Line 1 of 5.")
	if n := len(f.unopened(f.selected())); n != 2 {
		t.Fatalf("%d held left to show, want 2", n)
	}
	f.act("give")
	if f.want("give", "▾ Bora · document", "Line 1 of 2."); !strings.HasPrefix(f.note, "2 documents here are held for you: read first") {
		t.Fatalf("note %q", f.note)
	}
	f.want("give", "↓ Bora · Doc 4")
	if l := f.screen()[f.at("▾ Bora · document")]; !strings.Contains(l, " · held for you ─") {
		t.Fatalf("the held one's heading: %q", l)
	}
	if n := len(f.unopened(f.selected())); n != 0 {
		t.Fatalf("%d held left to show after Give showed them", n)
	}
	f.opened("give", 2, 4, 5)

	f = newFolding(t, 128, 30, 0, xs...)
	f.snap.held[foldThread], f.snap.ahead[foldThread] = []flow.Msg{xs[3]}, []flow.Msg{xs[2]}
	f.press(tea.KeyEnter)
	f.click("▸ Bora · Doc 4 · held for you")
	if n := len(f.unopened(f.selected())); n != 0 {
		t.Fatalf("opened by hand: %d held left", n)
	}
	if _, ok := f.ahead(f.selected()); !ok {
		t.Fatal("the one my agent read counts as opened, folded")
	}
	f.press(tea.KeyHome)
	f.click("▸ Bora · Doc 3 · agent read it")
	if _, ok := f.ahead(f.selected()); ok {
		t.Fatal("opened, my agent's read is still ahead of me")
	}
}

// TestFoldHeldTitle: a held document has its own title among many older
// ones, in order, never only their count; the rest count what they ask.
func TestFoldHeldTitle(t *testing.T) {
	xs := alternating(20, 5)
	f := newFolding(t, 128, 24, 0, xs...)
	f.snap.held[foldThread] = xs[3:4]
	f.press(tea.KeyEnter)
	f.want("opened", "▸ 16 earlier documents · 7 unread", "▸ Bora · Doc 4 · held for you", "▸ Bora · Doc 18", "▸ You · Doc 19", "Line 1 of 20.")
	if c, h, n := f.at("▸ 16"), f.at("▸ Bora · Doc 4"), f.at("▸ Bora · Doc 18"); c+1 != h || h+1 != n {
		t.Fatalf("out of order:\n%s", strings.Join(f.screen(), "\n"))
	}
	if n := len(f.unopened(f.selected())); n != 1 {
		t.Fatalf("its title alone counts as shown: %d left", n)
	}
}

// TestFoldedTitle: the time goes before a title is cut, then the name; the
// mark and what kind of message it is stay. An invalid message folds too.
func TestFoldedTitle(t *testing.T) {
	x := doc(2, "bora", 0)
	x.Msg.Body = "# Stage 2 of the refund request\n"
	at := " · " + when(x.Msg)
	for _, c := range []struct {
		it   item
		w    int
		want string
	}{
		{item{Msg: x}, 60, "▸ Bora · Stage 2 of the refund request" + at},
		{item{Msg: x}, 47, "▸ Bora · Stage 2 of the refund request"},
		{item{Msg: x}, 30, "▸ Bora · Stage 2 of the refun…"},
		{item{Msg: x, mark: "held for you"}, 34, "▸ Stage 2 of the r… · held for you"},
		{item{Msg: note(2, "ada")}, 60, "▸ You · note: A short note." + at},
		{item{Msg: flow.Msg{Path: "x", Err: fmt.Errorf("bad")}}, 60, "▸ INVALID, never acted on"},
	} {
		p := &pane{w: c.w, me: "ada", name: func(string) string { return "Bora" }}
		if got := ansi.Strip(p.folded(c.it)); got != c.want {
			t.Errorf("at %d: %q, want %q", c.w, got, c.want)
		}
	}
}

// TestFoldFootNamesCovered: the line at the foot covers the screen's last
// line: a held document's heading there is what it names, at each height,
// never one further down, and a click goes to it.
func TestFoldFootNamesCovered(t *testing.T) {
	xs := []flow.Msg{doc(1, "bora", 12), doc(2, "bora", 5), doc(3, "bora", 80)}
	covered := false
	for h := 8; h < 40; h++ {
		f := newFolding(t, 128, h, 0, xs...)
		f.snap.held[foldThread] = xs[:2]
		f.act("give")
		s := f.screen()
		second := f.pane(f.selected(), f.paneW()).heads[1]
		last := s[len(s)-1]
		if second.key != "p2" {
			t.Fatalf("height %d: the second heading is %q", h, second.key)
		}
		if covered = covered || second.line == f.scroll+len(s)-1; second.line >= f.scroll+len(s)-1 {
			if !strings.HasPrefix(last, "↓ Bora · Doc 2 ") {
				t.Fatalf("height %d: the foot says %q, Doc 2's heading at line %d of %d:\n%s", h, last, second.line-f.scroll, len(s), strings.Join(s, "\n"))
			}
			f.click("↓ Bora · Doc 2")
			f.want(fmt.Sprintf("height %d, clicked", h), "Line 1 of 2.")
		}
	}
	if !covered {
		t.Fatal("no height put Doc 2's heading on the last line")
	}
}

// TestFoldKeysLast: a reply that came while a long thread was open is the
// thread's last line, on the screen's last one: Tab selects it and Enter
// opens it there.
func TestFoldKeysLast(t *testing.T) {
	xs := alternating(4, 60)
	f := newFolding(t, 128, 25, 0, xs[:3]...)
	f.press(tea.KeyEnter)
	f.Update(snapMsg{snapshot: foldSnap(0, xs...)})
	f.View()
	for range 4 { // Doc 1, Doc 2, Doc 3, then the new one
		f.press(tea.KeyTab)
		f.View()
	}
	if s := f.screen(); !strings.HasPrefix(s[len(s)-1], "▸ Bora · Doc 4 · unread") {
		t.Fatalf("Tab did not reach it:\n%s", strings.Join(s, "\n"))
	}
	f.press(tea.KeyEnter)
	if f.menu != nil {
		t.Fatal("Enter on it opened the menu")
	}
	f.want("entered", "▾ Bora · document")
	f.opened("entered", 4)
}

// TestFoldPreviewKeepsRow: opening a thread from its preview, by the line at
// the foot or by Tab, moves its row to another group once it clears "Agent
// read it": the selection stays on it.
func TestFoldPreviewKeepsRow(t *testing.T) {
	for name, open := range map[string]func(*folding){
		"the foot": func(f *folding) { f.click("↓ You · note: A short note.") },
		"tab":      func(f *folding) { f.thread = true; f.press(tea.KeyTab) }, // the wheel moved the selection to it
	} {
		xs := []flow.Msg{doc(1, "ada", 5), doc(2, "bora", 60), note(3, "ada")}
		f := newFolding(t, 128, 25, 0, xs...)
		f.snap.ahead[foldThread] = xs[1:2]
		r := f.snap.secs[0][0]
		r.glyph, r.status, r.full = busy, "waiting for Bora", "Sent · waiting for Bora's reply"
		other := row{kind: 't', thread: "T-other", title: "Other", project: "core-api", who: "Bora", glyph: needs, status: "replied", full: "Bora replied"}
		f.snap.secs[0] = []row{r, other}
		f.cur = slices.IndexFunc(f.rows(), func(r row) bool { return r.thread == foldThread })
		if f.screen(); f.group(r) != gNeeds {
			t.Fatalf("%s: the row is not under NEEDS YOU", name)
		}
		open(f)
		if th, _ := f.Selected(); th != foldThread || f.group(r) != gWaiting {
			t.Errorf("%s: selected %s, the row in group %d", name, th, f.group(r))
		}
	}
}

// TestFoldTinyBox: a box of any size draws, no higher than it is, the
// thread open or not, with a question on its last line or not.
func TestFoldTinyBox(t *testing.T) {
	for w := 1; w <= 60; w += 3 {
		for h := 1; h <= 9; h++ {
			f := newFolding(t, w, h, 5, alternating(4, 10)...)
			for _, open := range []bool{false, true} {
				if open {
					f.press(tea.KeyEnter)
				}
				for _, q := range []*question{nil, {"Delete this draft?", nil}} {
					f.question = q
					if n := strings.Count(f.View().Content, "\n") + 1; n > h {
						t.Fatalf("%d×%d, open %v: %d lines", w, h, open, n)
					}
				}
				f.question = nil
			}
			f.press(tea.KeyTab, tea.KeyEnter, tea.KeyPgDown, tea.KeyEnd)
			f.View()
		}
	}
}
