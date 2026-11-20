package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
)

// TestTUINextStep: Bora's agent left Q2 to her. Her row and its thread say
// so in plain words, never that the thread waits for an answer; the main
// button opens the answer form: who asked, the question in their words,
// the agent's note framed as its own. Letters typed, and Enter, are her
// answer; an empty one is not saved, nor the agent's note, nor anything
// on Back; [ Editor ] opens the draft as it is in her editor.
// Saved, the draft holds her answer and no TODO(rapt) line, and the send
// screen opens, [ Send ] first. Each screen lists its keys on ?; her
// editor is behind e there. The agent's note copied in her editor makes
// the row say so, and its main button opens her editor. A draft whose
// check fails says so. Ada's row says the thread is at Bora's side.
func TestTUINextStep(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	thread := ask(reqBody)
	note := "Which fields may leave core-api is the owners' call."
	agent := &fakeAgent{status: "success", output: fmt.Sprintf(answered, "needs_human", note)}
	raptAs(tm, "bora", agent, nil, nil, "reply", "--agent", thread)
	before := draftOf(t, tm, "bora", thread)
	edits, copyNote := 0, false
	bora := newTUIWith(t, tm, "bora", nil, func(d *inbox.Deps) {
		d.Exec = func(c tea.ExecCommand, fn tea.ExecCallback) tea.Cmd { return func() tea.Msg { return fn(c.Run()) } }
		d.Edit = func(_ context.Context, f *flow.Flow, m message.Message) (message.Message, error) {
			if edits++; !copyNote {
				return m, nil
			}
			b, err := message.Render(m)
			b = regexp.MustCompile(`(?m)^\*\*A2\.\*\* .*$`).ReplaceAll(b, []byte("**A2.** [by_human] "+note))
			if err != nil {
				return m, err
			}
			return f.Edit(m, b)
		}
	})
	bora.want("· Ada  answer Q2", "↑↓ select · enter open · ? keys")
	bora.not("waiting for", "needs your OK")
	bora.keys("?")
	bora.want("Keys in the inbox", "  tab          on a thread, go to the next button", "Any key closes this list.")
	bora.keys("x")
	bora.not("Keys in the inbox")
	bora.pick(thread, "answer Q2")
	bora.keys("enter")
	bora.want("│Q2 needs your answer · "+thread, "[ Answer Q2 ] [ Full text ] [ Back ] [ ? keys ]")
	bora.keys("enter") // [ Answer Q2 ]: the form
	bora.want("Ada asks core-api: Q2 is left to you.", "Q2, in Ada's words:", "│ Which refund fields are safe to send?",
		"The agent's note to you, its words; it never goes out:", "│ "+note, "Your answer:", "enter new line · ctrl+s save · shift+tab buttons · esc back",
		"[ Back ] [ ? keys ] [ Editor ] [ I don't know ] [ Save ]")
	bora.not("(1 of")
	bora.save() // nothing typed
	bora.want("Write your answer first, or choose I don't know.")
	bora.shiftTab(4)
	bora.keys("enter") // [ ? keys ]
	bora.want("Keys on this screen", "  ctrl+s         save this answer", "  esc            back to the inbox; nothing is saved", "Any key closes this list.")
	bora.keys("x")
	bora.typed("a e f q r ?")
	bora.keys("enter")
	bora.typed("today")
	bora.want("│ a e f q r ?\n│ today█")
	bora.keys("esc")
	if bora.m.Gated() || edits != 0 || draftOf(t, tm, "bora", thread) != before {
		t.Fatalf("esc: gated %v, %d edits, draft changed %v", bora.m.Gated(), edits, draftOf(t, tm, "bora", thread) != before)
	}
	bora.keys("enter")
	bora.shiftTab(3)
	bora.keys("enter") // [ Editor ]: the draft as it is
	bora.want("Q2 needs your answer: choose Answer Q2 to answer here.")
	if bora.m.Gated() || edits != 1 {
		t.Fatalf("[ Editor ]: gated %v, %d edits", bora.m.Gated(), edits)
	}

	// The agent's note is not her answer: nothing is saved.
	bora.keys("enter")
	bora.typed(strings.ToUpper(note))
	bora.save()
	bora.want("That is the agent's note to you, which never goes out: write your own answer.", "Q2 is left to you.")
	if draftOf(t, tm, "bora", thread) != before {
		t.Fatal("the agent's note was saved")
	}
	for range note {
		bora.send(tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	bora.typed("id and state; never the amount.")
	bora.not("That is the agent's note")
	bora.save()
	bora.want("Send your answer to Ada", "[ Send ] [ Full text ] [ Back ] [ ? keys ]")
	bora.not("[ Edit ]", "a approve")
	if d := draftOf(t, tm, "bora", thread); !strings.Contains(d, "\n**A2.** [by_human] id and state; never the amount.\n") || strings.Contains(d, "TODO(rapt)") {
		t.Fatalf("the draft:\n%s", d)
	}
	bora.calm()
	bora.keys("?")
	bora.want("Keys on this screen", "  e              edit the draft in your editor", "  A              acknowledge every flag", "Any key closes this list.")
	bora.keys("x")
	copyNote = true
	bora.keys("e") // her editor: the agent's note copied
	bora.want("Your answer repeats the agent's note, which never goes out: choose Rewrite answer to write it in your editor.")
	bora.keys("esc")
	bora.want("· Ada  rewrite answer")
	bora.keys("enter")
	bora.want("[ Rewrite answer ] [ Full text ]")
	copyNote = false
	bora.keys("enter")
	if edits != 3 {
		t.Fatalf("%d edits, want 3", edits)
	}
	bora.want("Your answer repeats the agent's note")

	// The agent's notes can't be read: the row says so, never that her
	// answer repeats one.
	notes, _ := filepath.Glob(filepath.Join(tm.homes["bora"], "data", "agent-notes", thread, "*.json"))
	if len(notes) != 1 {
		t.Fatalf("agent notes %v, want one file", notes)
	}
	if err := os.WriteFile(notes[0], []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	newTUI(t, tm, "bora").want("· Ada  can't check")

	ada := newTUI(t, tm, "ada")
	ada.want("· Bora  waiting for Bora")
	ada.pick(thread, "waiting for Bora")
	ada.keys("enter")
	ada.want("│At Bora's side: waiting for the answer · " + thread)
}

// TestTUITwoUnfinished: two runs of Bora's agent on one request each left
// Q2 to her: two drafts in one thread. Her inbox lists the thread once and
// reads on, sync after sync.
func TestTUITwoUnfinished(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	thread := ask(reqBody)
	agent := &fakeAgent{status: "success", output: fmt.Sprintf(answered, "needs_human", "Which fields may leave core-api is the owners' call.")}
	for range 2 {
		raptAs(tm, "bora", agent, nil, nil, "reply", "--agent", thread)
	}
	u := newTUI(t, tm, "bora")
	u.want("· Ada  answer Q2")
	if n := strings.Count(u.view(), "· Ada"); n != 1 {
		t.Fatalf("%d rows for the thread, want 1:\n%s", n, u.view())
	}
	u.poll()
	u.want("· Ada  answer Q2")
}

// TestTUIAnswerForm: the agent left Q1 and Q2 to Bora; the form asks one
// at a time. An answer with a character that does not show, the agent's
// note as an answer, or one rapt reads as unfinished, is not saved: the
// form shows that answer again, saying why, till she types. A paste
// keeps its lines; [ I don't know ], clicked, makes Q2 not found and
// still open, with what she typed. Then the send screen, which esc closes
// at once; opened again, e there says how to set an editor if none is.
func TestTUIAnswerForm(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	thread := ask(reqBody)
	out := `{"answers":[{"id":"Q1","status":"needs_human","answer":"Ask the owners of the refund job, not the agent.","sources":[]},` +
		`{"id":"Q2","status":"needs_human","answer":"Which fields may leave core-api is the owners' call.","sources":[]}]}`
	raptAs(tm, "bora", &fakeAgent{status: "success", output: out}, nil, nil, "reply", "--agent", thread)
	u := newTUIWith(t, tm, "bora", nil, func(d *inbox.Deps) {
		d.Exec = func(c tea.ExecCommand, fn tea.ExecCallback) tea.Cmd { return func() tea.Msg { return fn(c.Run()) } }
	})
	u.pick(thread, "answer Q1, Q2")
	u.keys("enter", "enter")
	u.want("Ada asks core-api: Q1 is left to you (1 of 2).", "│ Where does a refund change state?", "│ Ask the owners of the refund job, not the agent.")
	before := draftOf(t, tm, "bora", thread)
	erase := func(s string) {
		for range []rune(s) {
			u.send(tea.KeyPressMsg{Code: tea.KeyBackspace})
		}
	}
	u.send(tea.PasteMsg{Content: "zero\u200bwidth"})
	u.save()
	u.want("Your answer holds characters that do not show as written, marked <U+…> above: delete them.", "│ zero<U+200B>width█", "(1 of 2)")
	erase("zero\u200bwidth")
	for _, c := range []struct{ q1, why string }{
		{"TODO(rapt) later", "a TODO(rapt) mark is left in the draft: write your answer another way, or choose Editor to fix the draft in your editor."},
		{"The agent gave no answer.", "rapt still reads Q1 as not answered: write your answer another way, or choose Editor to fix the draft in your editor."},
	} {
		u.typed(c.q1)
		u.save()
		u.send(tea.PasteMsg{Content: "which FIELDS may leave core-api is the owners' call"})
		u.save()
		u.want("That is the agent's note to you, which never goes out: write your own answer.", "(2 of 2)")
		erase("which FIELDS may leave core-api is the owners' call")
		u.typed("x")
		u.save()
		u.want(c.why, "(1 of 2)", "│ "+c.q1+"█")
		u.typed("!")
		u.not(c.why)
		if draftOf(t, tm, "bora", thread) != before {
			t.Fatal("an answer refused was saved")
		}
		erase(c.q1 + "!")
	}
	u.send(tea.PasteMsg{Content: "In advance().\r\nEvery change goes through it.  \n"})
	u.want("│ In advance().\n│ Every change goes through it.  \n│ █")
	u.save()
	u.want("Q2 is left to you (2 of 2).", "│ Which refund fields are safe to send?")
	u.not("Every change")
	u.want("│ xx█") // as saved before, twice
	erase("xx")
	u.typed("not sure")
	u.send(tea.PasteMsg{Content: strings.Repeat("y", 8<<10)})
	u.want("Not added: an answer here holds at most 8192 bytes.", "│ not sure█")
	u.click("[ I don't know ]", true)
	u.want("Send your answer to Ada", "[ Send ] [ Full text ]")
	d := draftOf(t, tm, "bora", thread)
	for _, want := range []string{"\n**A1.** [by_human] In advance().\n    Every change goes through it.\n", "\n**A2.** [not_found] not sure\n", "## Still open\n\nQ2\n"} {
		if !strings.Contains(d, want) {
			t.Fatalf("the draft lacks %q:\n%s", want, d)
		}
	}
	if strings.Contains(d, "TODO(rapt)") || strings.Contains(d, "needs_human") {
		t.Fatalf("the draft:\n%s", d)
	}
	u.keys("esc") // at once, as always
	if u.m.Gated() {
		t.Fatal("esc right after the form did not close the send screen")
	}
	if runtime.GOOS != "windows" { // there notepad is the editor without one set
		u.keys("enter") // its send screen, opened from the row: no quiet moment
		u.keys("e")
		u.want("no editor is set: start rapt with EDITOR set, as in EDITOR=nano rapt ui")
	}
}

// TestTUIAnswerTypedAhead: Enter in the form starts a new line and Tab
// does nothing, so typing on sends nothing. Saved, the send screen takes
// no key typed, and no click, before the terminal answered the query
// sent after its drain: "today" typed on, its a and y, neither confirm
// nor send. Nor once it answered: a key counts only after a quiet moment,
// timed by a tick.
func TestTUIAnswerTypedAhead(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	thread := ask(reqBody)
	raptAs(tm, "bora", &fakeAgent{status: "success", output: fmt.Sprintf(answered, "needs_human", "The owners decide.")}, nil, nil, "reply", "--agent", thread)
	u := newTUI(t, tm, "bora")
	u.pick(thread, "answer Q2")
	u.keys("enter", "enter")
	u.typed("x")
	u.keys("tab", "enter", "tab", "tab", "tab", "tab", "enter")
	u.typed("today")
	u.want("│ x\n│ \n│ today█")
	if !u.m.Gated() || strings.Contains(u.view(), "Send your answer") {
		t.Fatalf("enter left the form:\n%s", u.view())
	}
	_, save := u.m.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	_, settle := u.m.Update(save())
	u.want("Send your answer to Ada", "\n… dropping the keys typed ahead: waiting for the terminal's answer (esc: back)")
	drains := u.drains
	x, y := u.at("…", true)
	for _, k := range append([]tea.Msg{click(x, y), click(x+2, y)}, keyMsgs("today ay")...) {
		if _, cmd := u.m.Update(k); cmd != nil {
			t.Fatalf("%v typed ahead did something", k)
		}
	}
	u.send(settle())
	if u.drains != drains+1 {
		t.Fatalf("%d drains, want %d", u.drains, drains+1)
	}
	u.want("[ Send ] [ Full text ] [ Back ] [ ? keys ]")
	// Each key, 150 ms after the one before, sees the ticks of those before
	// it fire: none ends the wait. No clock is read, so none can say the
	// keys were a second apart.
	for _, k := range append(keyMsgs(" today ay"), click(u.at("[ Send ]", true))) {
		fired := len(u.quiets)
		u.send(k)
		for _, f := range u.quiets[:fired] {
			u.send(f(u.now))
		}
		u.now = u.now.Add(150 * time.Millisecond)
	}
	u.want("That key came straight after others, so it did not count: wait a moment, then press it again.")
	u.not("to Ada?", "Sent ", "Keys on this screen")
	if draftOf(t, tm, "bora", thread) == "" {
		t.Fatal("the answer was sent")
	}
	u.calm()
	u.keys("?")
	u.want("Keys on this screen")
}

// calm fires the last tick of the wait for no key on the send screen
// after the answer form.
func (u *tui) calm() { u.send(u.quiets[len(u.quiets)-1](u.now)) }

// shiftTab presses shift+tab n times.
func (u *tui) shiftTab(n int) {
	for range n {
		u.send(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	}
}

// keyMsgs is s as key presses, one per rune.
func keyMsgs(s string) (out []tea.Msg) {
	for _, r := range s {
		out = append(out, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return out
}

// save presses ctrl+s.
func (u *tui) save() { u.send(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl}) }
