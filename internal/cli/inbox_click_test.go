package cli

import (
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// at is the cell in the middle of label on the screen: on the last line
// holding it if last, else on the first.
func (u *tui) at(label string, last bool) (x, y int) {
	u.t.Helper()
	lines := strings.Split(u.view(), "\n")
	for i := range lines {
		if last {
			i = len(lines) - 1 - i
		}
		if j := strings.Index(lines[i], label); j >= 0 {
			return ansi.StringWidth(lines[i][:j]) + ansi.StringWidth(label)/2, i
		}
	}
	u.t.Fatalf("the screen lacks %q:\n%s", label, u.view())
	return 0, 0
}

// selected is the selected row's lines, as shown: those reversed, above
// the last line, whose buttons may be.
func (u *tui) selected() string {
	var out []string
	lines := strings.Split(u.m.View().Content, "\n")
	for _, l := range lines[:len(lines)-1] {
		if strings.HasPrefix(l, "\x1b[7m") || strings.HasPrefix(l, "\x1b[2;7m") { // a thread's second line is faint too
			out = append(out, ansi.Strip(l))
		}
	}
	return strings.Join(out, "\n")
}

func click(x, y int) tea.Msg { return tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft} }

// yesNo is the buttons of approve's dialog, once the terminal answered its
// query.
const yesNo = "[ Yes ]   [ No ]"

// click clicks label, as at finds it.
func (u *tui) click(label string, last bool) {
	u.t.Helper()
	u.send(click(u.at(label, last)))
}

func (u *tui) wheel(x, y int, b tea.MouseButton) { u.send(tea.MouseWheelMsg{X: x, Y: y, Button: b}) }

// approvals counts the message.approved entries of Ada's audit for thread.
func approvals(t *testing.T, r *review, thread string) int {
	t.Helper()
	es, err := audit.New(audit.Path(config.Paths{Data: filepath.Join(r.tm.homes["ada"], "data")})).Read()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range es {
		if e.Thread == thread && e.Event == audit.MessageApproved {
			n++
		}
	}
	return n
}

// rightClick right-clicks label, as at finds it.
func (u *tui) rightClick(label string, last bool) {
	u.t.Helper()
	x, y := u.at(label, last)
	u.send(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseRight})
}

// TestTUIClickApprove: a right click on my draft opens its actions; a
// click on Approve opens the approve screen. Its short view leaves lines
// out, so the exact bytes show from their top, under approve's popup,
// which says how many lines are not seen yet; the wheel scrolls them, and
// reaching their last line gives the popup Yes, sending nothing. [ Yes ]
// shows only once the terminal answered the popup's query, so a click
// there before does nothing; [ No ] closes it; a double click on [ Yes ]
// sends once.
func TestTUIClickApprove(t *testing.T) {
	r := newReview(t)
	thread := r.ask(strings.Replace(reqBody, "One section per question.\n", "One section per question.\n"+strings.Repeat("More.\n", 60)+"LAST-LINE.\n", 1))
	ask := "Send this to Bora (core-api)?"
	u := newTUI(t, r.tm, "ada")
	u.m.SetSize(120, 40)
	u.pick(thread, "● ")
	u.rightClick("● ", false)
	u.want("│ Approve │")
	u.click("Approve", false)
	u.want("Each line follows", "more below", "Read to the end first: ", "[ No ]   [ Go to the end ]", "Approve: only a click on Yes in the popup sends")
	u.not("LAST-LINE", yesNo, "[ Send ]", "[ Short view ] [ Back ] [ ? keys ]")
	u.want(ask)
	u.wheel(60, 10, tea.MouseWheelUp)
	u.not(yesNo)
	for range 100 {
		if strings.Contains(u.view(), yesNo) {
			break
		}
		u.wheel(60, 10, tea.MouseWheelDown)
	}

	// The last line on screen gives the popup Yes; nothing is sent.
	u.want("LAST-LINE", ask, yesNo)
	if files := hubFiles(t, r.tm); strings.Contains(files, "threads/") || u.drains != 1 {
		t.Fatalf("the popup sent (%d drains):\n%s", u.drains, files)
	}
	yx, yy := u.at("[ Yes ]", false)
	u.click("[ No ]", true)
	u.not(ask)
	u.want("[ Short view ] [ Back ] [ ? keys ]")

	// A click where [ Yes ] goes, before the terminal answered, does nothing.
	_, drain := u.m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	y := click(yx, yy)
	if _, cmd := u.m.Update(y); cmd != nil {
		t.Fatal("a click while the drain ran did something")
	}
	_, fence := u.m.Update(drain())
	u.want(ask, "…")
	u.not(yesNo)
	if _, cmd := u.m.Update(y); cmd != nil {
		t.Fatal("a click before the terminal answered did something")
	}
	u.want("Nothing was sent: that click came before this question showed. Click Yes again.")
	u.send(fence())
	u.want(ask, yesNo)

	// Only the press acts: a release, or a drag (which selects text in the
	// shell), over [ Yes ] does nothing.
	for _, m := range []tea.Msg{tea.MouseReleaseMsg{X: yx, Y: yy, Button: tea.MouseLeft}, tea.MouseMotionMsg{X: yx, Y: yy, Button: tea.MouseLeft}} {
		if _, cmd := u.m.Update(m); cmd != nil {
			t.Fatalf("%T over [ Yes ] did something", m)
		}
	}
	u.want(ask, yesNo)

	// A double click on [ Yes ] sends once.
	_, first := u.m.Update(y)
	_, second := u.m.Update(y)
	if first == nil || second != nil {
		t.Fatalf("a double click on [ Yes ]: first %v, second %v", first != nil, second != nil)
	}
	u.send(first())
	u.want("Sent ")
	u.send(y)
	if n := approvals(t, r, thread); n != 1 {
		t.Errorf("%d approvals, want 1", n)
	}
}

// TestTUIClickRows: a release or a drag does nothing. A click on a row
// selects it and opens it on the reading screen, never a gate. The wheel
// moves the selection over the rows and scrolls the text beside them.
// Deliver, in the row's actions, opens the deliver screen; its confirm
// line shows once the text was read, and [ Yes ] delivers.
func TestTUIClickRows(t *testing.T) {
	tm, _, _, _ := reviewThread(t)
	tm.draftDocument("ada", "core-api", reqBody)
	u := newTUI(t, tm, "ada")
	u.m.SetSize(160, 20) // the rows have room for their status
	u.pick("", "Approve draft")
	x, y := u.at("· deliver answer", false)
	u.send(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft}, tea.MouseMotionMsg{X: x, Y: y, Button: tea.MouseLeft})
	if sel := u.selected(); !strings.Contains(sel, "Approve draft") {
		t.Fatalf("a release or a drag selected %q", sel)
	}
	u.send(click(x, y))
	if sel := u.selected(); !strings.Contains(sel, "· deliver answer") || !u.m.Wide() || u.m.Gated() {
		t.Fatalf("a click on a row selected %q; reading %v, gated %v", sel, u.m.Wide(), u.m.Gated())
	}
	u.want("│── #2 · Bora · answer · ") // an older rapt's thread: at its last message, none folded
	u.keys("home")
	u.want("│Answer arrived: deliver it to your Claude\n", "core-api · Bora #", "── #1 · You · request · ")
	u.keys("f") // the exact text, longer than the screen
	head := "bora 2  partly_answered  ada asked core-api"
	u.want(head)
	u.wheel(80, 5, tea.MouseWheelDown)
	u.not(head)
	u.wheel(80, 5, tea.MouseWheelUp)
	u.want(head)
	u.keys("f")
	u.wheel(x, y, tea.MouseWheelUp)
	if sel := u.selected(); !strings.Contains(sel, "Approve draft") {
		t.Fatalf("the wheel up selected %q", sel)
	}
	u.wheel(x, y, tea.MouseWheelDown)

	u.rightClick("· deliver answer", false)
	u.click("│ Deliver ", false) // the menu's item, not the row's words above it
	u.want("rapt will deliver this text")
	for range 50 {
		if strings.Contains(u.view(), "to your Claude? y / n  [ Yes ] [ No ]") {
			break
		}
		u.wheel(80, 5, tea.MouseWheelDown)
	}
	u.click("[ Yes ]", true)
	u.want("Delivered Bora #2.")
	u.not("· deliver answer")
}

// TestTUIRequestMenu: a request an older rapt asked shows read only: Enter
// opens it on the reading screen, with no buttons, its row says to reply
// with a document, and it can be removed locally. A typed letter does
// nothing, on the rows or there.
func TestTUIRequestMenu(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	thread := ask(reqBody)
	u := newTUI(t, tm, "bora")
	u.pick(thread, "· old format")
	letters := strings.Split("g r x i a d", " ")
	u.keys(letters...)
	u.keys("enter")
	u.want("── #1 · Ada · request · ", "m actions · esc back", "Ada used the old format. Both need v0.2+ for new documents.")
	u.keys(letters...)
	if u.m.Gated() || !u.m.Wide() {
		t.Fatalf("a letter acted: gated %v, reading %v:\n%s", u.m.Gated(), u.m.Wide(), u.view())
	}
	u.keys("m")
	u.want("│ Open          │", "│ Delete for me │")
	u.not("Draft answer")
	u.keys("esc")
	u.keys("esc")
	if u.m.Wide() {
		t.Fatal("esc left the reading screen open")
	}
}

// TestTUINewRows: what the first sync lists is not new to me. A draft that
// comes later is bold, selected or not, until it has been opened; no row
// has a mark before its glyph.
func TestTUINewRows(t *testing.T) {
	r := newReview(t)
	first := r.ask(reqBody)
	u := newTUI(t, r.tm, "ada")
	u.want("NEEDS YOU", " ● Refund")
	bold := func() int { // bold rows, selected (reversed) or not
		v := u.m.View().Content
		return strings.Count(v, "\x1b[1m Refund webhook") + strings.Count(v, "\x1b[1;7m Refund webhook")
	}
	if n := bold(); n != 0 {
		t.Fatalf("%d rows bold after the first sync:\n%q", n, u.m.View().Content)
	}

	second := r.ask(reqBody)
	u.poll()
	if n := strings.Count(u.view(), "· Bora"); n != 2 {
		t.Fatalf("%d rows, want 2:\n%s", n, u.view())
	}
	if n := bold(); n != 1 {
		t.Fatalf("%d rows bold, want 1:\n%q", n, u.m.View().Content)
	}
	u.pick(first, " ● ")
	u.pick(second, " ● ")
	if n := bold(); n != 1 {
		t.Fatalf("selected, %d rows bold, want 1", n)
	}
	u.keys("enter", "q") // its approve screen, and back
	if n := bold(); n != 0 {
		t.Fatalf("opened: %d rows bold, want 0:\n%s", n, u.view())
	}
}

// TestShowAskedToAgent: 'rapt show' to an agent's shell never prints a
// request someone else asked: its seq, and that its person reads it in
// rapt; the asker's own shell shows it.
func TestShowAskedToAgent(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	thread := ask(reqBody)
	out := tm.run("bora", "", exitOK, "\nnot shown to your agent: your human reads it in rapt and replies with a document\n", "", "show", "--full", thread)
	if strings.Contains(out, "Where does a refund change state?") {
		t.Errorf("bora's agent reads the request:\n%s", out)
	}
	tm.run("ada", "", exitOK, "**Q1.** Where does a refund change state?", "", "show", thread)
}

// TestShowAnswerToAgent: 'rapt show' to Ada's agent's shell prints Bora's
// answer, and his note, in a question thread an older rapt asked only by
// seq until Ada delivers the answer: then the answer as delivered, the
// note still never. Bora's own shell shows his answer.
func TestShowAnswerToAgent(t *testing.T) {
	tm, thread, _, _ := reviewThread(t)
	tm.legacy("bora", message.Message{Thread: thread, Kind: message.KindNote, To: message.To{Project: "core-api"}, Body: "A NOTE OF BORA'S.\n"})
	tm.run("bora", thread+"\n", exitOK, "Sent your note.", "", "approve", thread)
	out := tm.run("ada", "", exitOK, "\nnot delivered to your agent: your human delivers it in rapt\n", "", "show", "--full", thread)
	check(t, "ada's show", out, "\nnot shown to your agent: your human reads it in rapt\n")
	check(t, "ada's show", out, flow.Gutter+"**Q1.** Where does a refund change state?") // her own request
	if strings.Contains(out, "In advance()") || strings.Contains(out, "A NOTE") {
		t.Errorf("ada's agent reads an answer not delivered, or the note:\n%s", out)
	}
	tm.run("ada", thread+"\n", exitOK, "Delivered bora 2.", "", "deliver", thread)
	out = tm.run("ada", "", exitOK, flow.Gutter+"**A1.** [answered] In advance()", "", "show", thread)
	if strings.Contains(out, "A NOTE") {
		t.Errorf("ada's agent reads the note:\n%s", out)
	}
	tm.run("bora", "", exitOK, flow.Gutter+"**A1.** [answered] In advance()", "", "show", thread)
}

// TestOlderDraftRefused: a request an older rapt left as Ada's draft never
// goes out: 'rapt approve' refuses it, saying to delete it and draft a
// document, and keeps it; her row says so, and its actions are Open and
// Delete, never Approve or Edit. Delete takes it.
func TestOlderDraftRefused(t *testing.T) {
	r := newReview(t)
	thread := r.tm.draftAsk("ada", "core-api", reqBody)
	r.tm.run("ada", thread+"\n", exitError, "", "this request was drafted by an older rapt: delete it and draft a document instead", "approve", thread)
	if draftOf(t, r.tm, "ada", thread) == "" || strings.Contains(hubFiles(t, r.tm), "threads/") {
		t.Fatal("the refused draft went, or reached the hub")
	}
	u := newTUI(t, r.tm, "ada")
	u.pick(thread, "delete it")
	u.keys("enter")
	u.want("│Drafted by an older rapt: delete it and draft a document instead\n", "│core-api\n")
	u.keys("m")
	u.want("│ Open   │", "│ Delete │")
	u.not("Approve", "│ Edit")
	u.keys("down", "enter")
	u.want("Delete this draft? y / n")
	u.keys("y")
	u.want("Deleted your draft; nothing was sent.")
	if draftOf(t, r.tm, "ada", thread) != "" {
		t.Fatal("the draft is still there")
	}
}
