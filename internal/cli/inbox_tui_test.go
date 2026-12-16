package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
)

// tui is a person's inbox model with the deps 'rapt inbox --tui' gives it,
// driven as Bubble Tea drives it but one message at a time. Its clock is
// fake and never ticks by itself; opens counts the syncs and peeks their
// cheap looks (failing with peekErr if set), waits holds each wait of the
// loop before its next check, notices each Notice, looks each second a new
// row was selected for, lost each wait for a query's answer, and ticks the
// agents' next look, to end by hand.
type tui struct {
	t       *testing.T
	m       *inbox.Model
	now     time.Time
	opens   int
	peeks   int
	peekErr error
	waits   []time.Duration
	notices []string
	alerts  []string // each Alert: the workspace's bell
	claudes []string // each OpenClaude: a folder the workspace opens Claude in
	focused []string // each FocusPane: a pane the workspace gives the focus to
	drains  int
	noTTY   bool // the terminal check fails
	looks   []func(time.Time) tea.Msg
	lost    []func(time.Time) tea.Msg
	ticks   []func(time.Time) tea.Msg
	out     *bytes.Buffer           // what rapt wrote on stdout, stderr and the terminal
	editor  func(file string) error // my editor, run on the file of an Edit; nil: it fails
}

var clock = time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)

func newTUI(t *testing.T, tm *team, name string) *tui {
	t.Helper()
	return newTUIWith(t, tm, name)
}

// newTUIWith is newTUI with its deps changed by mods.
func newTUIWith(t *testing.T, tm *team, name string, mods ...func(*inbox.Deps)) *tui {
	t.Helper()
	home := tm.homes[name]
	out := &bytes.Buffer{}
	env := Env{
		Stdout: out, Stderr: out,
		Getenv: func(k string) string { return map[string]string{"RAPT_HOME": home, "EDITOR": "fake-editor"}[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		},
	}
	u := &tui{t: t, out: out}
	env.TTY = func() (io.ReadWriteCloser, error) {
		if u.noTTY {
			return nil, errors.New("this process is not the foreground job of its terminal")
		}
		return fakeTTY{strings.NewReader(""), io.Discard}, nil
	}
	d := tuiDeps(env, fakeTTY{strings.NewReader(""), out})
	open := d.Open
	d.Open = func(ctx context.Context) (*flow.Flow, error) { u.opens++; return open(ctx) }
	peek := d.Peek
	d.Peek = func(ctx context.Context) (string, error) {
		if u.peeks++; u.peekErr != nil {
			return "", u.peekErr
		}
		return peek(ctx)
	}
	drain := d.Drain
	d.Drain = func() error { u.drains++; return drain() }
	d.Tick = func(d time.Duration, f func(time.Time) tea.Msg) tea.Cmd {
		if d == time.Second {
			u.looks = append(u.looks, f)
		} else if d == inbox.SpinEvery {
			u.ticks = append(u.ticks, f)
		} else if d >= inbox.Every {
			u.waits = append(u.waits, d)
		} else {
			u.lost = append(u.lost, f)
		}
		return nil
	}
	u.now, d.Now = clock, func() time.Time { return u.now }
	for _, mod := range mods {
		mod(&d)
	}
	u.m = inbox.New(context.Background(), d)
	u.m.SetSize(160, 400)
	u.send(u.m.Init()())
	return u
}

// send gives the model msgs, and what the commands it returns produce. The
// terminal answers each query a gate sends with its confirm line (DA1).
func (u *tui) send(msgs ...tea.Msg) {
	for len(msgs) > 0 {
		msg := msgs[0]
		msgs = msgs[1:]
		if b, ok := msg.(tea.BatchMsg); ok {
			for _, c := range b {
				msgs = append(msgs, c())
			}
		} else if r, ok := msg.(tea.RawMsg); ok && r.Msg == ansi.RequestPrimaryDeviceAttributes {
			msgs = append(msgs, uv.PrimaryDeviceAttributesEvent{62, 22})
		} else if n, ok := msg.(inbox.Notice); ok {
			u.notices = append(u.notices, string(n))
		} else if a, ok := msg.(inbox.Alert); ok {
			u.alerts = append(u.alerts, string(a))
		} else if o, ok := msg.(inbox.OpenClaude); ok {
			u.claudes = append(u.claudes, o.ClaudeIn())
		} else if f, ok := msg.(inbox.FocusPane); ok {
			u.focused = append(u.focused, f.FocusPane())
		} else if r, ok := msg.(inbox.EditRun); ok { // the workspace's pane, or the terminal, runs my editor
			argv, _, _ := r.Run()
			err := errors.New("no editor in this test")
			if u.editor != nil {
				err = u.editor(argv[len(argv)-1])
			}
			u.now = u.now.Add(time.Minute) // a person edits: the editor did not return at once
			msgs = append(msgs, r.Done(err))
		} else if msg != nil {
			if _, cmd := u.m.Update(msg); cmd != nil {
				msgs = append(msgs, cmd())
			}
		}
	}
}

// keys presses each key: a named one ("enter", "space", "down") or a rune.
func (u *tui) keys(keys ...string) {
	named := map[string]rune{"enter": tea.KeyEnter, "esc": tea.KeyEscape, "tab": tea.KeyTab, "space": tea.KeySpace, "down": tea.KeyDown, "up": tea.KeyUp, "pgdown": tea.KeyPgDown, "end": tea.KeyEnd}
	for _, k := range keys {
		if c, ok := named[k]; ok {
			u.send(tea.KeyPressMsg{Code: c})
		} else {
			u.send(tea.KeyPressMsg{Code: []rune(k)[0], Text: k})
		}
	}
}

// read opens the gate's full text, reads it to its end and shows the short
// view again.
func (u *tui) read() { u.keys("f", "end", "f") }

// apply gives the model msg, each message of a batch, and returns the last
// command it returned.
func (u *tui) apply(msg tea.Msg) (last tea.Cmd) {
	msgs := []tea.Msg{msg}
	if b, ok := msg.(tea.BatchMsg); ok {
		msgs = nil
		for _, c := range b {
			msgs = append(msgs, c())
		}
	}
	for _, m := range msgs {
		if _, cmd := u.m.Update(m); cmd != nil {
			last = cmd
		}
	}
	return last
}

// menu chooses the i-th item, from 0, of the selected row's actions menu
// (m, then Down and Enter): on my draft 1 is Approve, on an answer Deliver.
func (u *tui) menu(i int) {
	u.keys("m")
	for range i {
		u.keys("down")
	}
	u.keys("enter")
}

// typed types s, a key press per rune.
func (u *tui) typed(s string) {
	for _, r := range s {
		u.keys(string(r))
	}
}

func (u *tui) view() string { return ansi.Strip(u.m.View().Content) }

// poll is the loop's next check, as its tick.
func (u *tui) poll() { u.send(inbox.TickMsg(u.now)) }

// pick selects the first sidebar row of thread ("": any) whose lines
// hold text, from the rows (the reading screen closed first).
func (u *tui) pick(thread, text string) {
	u.t.Helper()
	if u.m.Wide() && !u.m.Gated() { // the reading screen: back to the rows, where the arrows select
		u.keys("esc")
	}
	u.keys(strings.Split(strings.Repeat("up ", 50), " ")[:50]...)
	for range 50 {
		if th, _ := u.m.Selected(); (thread == "" || th == thread) && strings.Contains(u.selected(), text) {
			return
		}
		u.keys("down")
	}
	u.t.Fatalf("no row of %q holds %q:\n%s", thread, text, u.view())
}

func (u *tui) want(wants ...string) {
	u.t.Helper()
	v := u.view()
	for _, w := range wants {
		if !strings.Contains(v, w) {
			u.t.Fatalf("the screen lacks %q:\n%s", w, v)
		}
	}
}

func (u *tui) not(nots ...string) {
	u.t.Helper()
	v := u.view()
	for _, w := range nots {
		if strings.Contains(v, w) {
			u.t.Fatalf("the screen holds %q:\n%s", w, v)
		}
	}
}

// TestTUISidebar: Ada asked core-api, Bora answered, and Ada drafted a
// note. Each sidebar lists what the flow verified, one row per thread: its
// title, the other person and what is going on, never a thread id or a
// state word, in full below rows too narrow for it; the reading screen
// shows each message's full text, my note not sent yet last, and the
// exact text each message checked and each question's status; a tick checks again and shows the time, reading
// nothing when nothing moved.
func TestTUISidebar(t *testing.T) {
	tm, thread, _, _ := reviewThread(t)
	note := filepath.Join(t.TempDir(), "note.md")
	if err := os.WriteFile(note, []byte("Thanks.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tm.run("ada", "", exitOK, "at seq 3", "", "note", "--file", note, thread)
	ada := newTUI(t, tm, "ada")
	ada.m.SetSize(30, 40) // the rows alone
	ada.want("OUTBOX", " ! core-api · Refun… · Bora", "INBOX", "\nReady: check and send\n", "synced 12:00:00")
	ada.not(thread, "partly", "note", "deliver")
	if n := strings.Count(ada.view(), "· Bora"); n != 1 {
		t.Errorf("%d rows for the thread, want 1:\n%s", n, ada.view())
	}
	ada.m.SetSize(160, 400)
	ada.pick(thread, "! core-api")
	ada.want("│Ready: check and send · "+thread, "│── Ada · request · ", "│Q1. Where does a refund change state?", "│── Bora · answer · ",
		"│A1. [answered] In advance(), src/refunds/job.go:40.", "│A2. [not_found] There is no field list yet.", "│── Your note, not sent yet · ", "│Thanks.")
	ada.not("valid, signed by", "**A1.**")
	ada.keys("f") // [ Full text ]: each message checked, its exact text
	ada.want(thread+"  partly_answered  ada asked core-api", "  Q1  answered", "  Q2  not_found", "valid, signed by ada: request 1",
		"valid, signed by bora: answer 2", flow.Gutter+"**A1.** [answered] In advance(), src/refunds/job.go:40.")
	ada.keys("f")
	ada.want("│Ready: check and send · " + thread)
	bora := newTUI(t, tm, "bora")
	bora.want("OUTBOX", "INBOX", " ✓ core-api · Refund webhook: checko… · Ada  answered in part")
	bora.not("→ ", "← ")
	ada.poll() // the first read audited what it received: a check sees that as new
	opens := ada.opens
	ada.now = clock.Add(time.Hour)
	ada.poll()
	ada.want("synced 13:00:00")
	if ada.opens != opens {
		t.Errorf("a tick with nothing new read %d times, want none", ada.opens-opens)
	}
}

// flagged is a request whose body holds an email address the scanner
// flags: a made-up one at a reserved name, built from parts.
var flagged = strings.Replace(reqBody, "Cite file:line.", "Cite file:line. Ask "+"bora"+"@"+"refunds"+".internal"+" if stuck.", 1)

// sizeRe finds the gate's size and SHA-256 lines.
var sizeRe = regexp.MustCompile(`([0-9]+) bytes · lines [0-9]+-[0-9]+ of [0-9]+.*\nsha256 ([0-9a-f]{64})\n`)

// TestTUIApprove: Ada drafts a document with a scanner flag. Her inbox lists
// it in the Outbox; Enter opens it on the reading screen, never the approve
// screen. Approve, in its actions menu, opens the approve screen on its
// short view and the flag inline, and shows no confirm line until the flag
// is acknowledged and the full text, which the short view leaves lines of
// out, was on screen; then its dialog. No key sends there: y, n, Enter
// and Space do nothing, Esc and [ No ] close it; a click on [ Yes ] sends
// exactly the bytes it showed, auditing the acknowledgement with the
// approval.
func TestTUIApprove(t *testing.T) {
	r := newReview(t)
	thread := r.ask(flagged)
	ask := "Send this to Bora (core-api)?"
	u := newTUI(t, r.tm, "ada")
	u.want("OUTBOX", " ! core-api · Refund webhook: checkout-… · Bora  not sent yet", "INBOX", "synced 12:00:00")

	// Enter reads it; Approve is in the menu. Unacknowledged flags block it.
	u.pick(thread, "! core-api")
	u.keys("enter")
	u.want("Your document, not sent yet", "Q1. Where does a refund change state?")
	if u.m.Gated() {
		t.Fatal("Enter opened the approve screen")
	}
	u.keys("esc")
	u.menu(1)
	u.want("\nEach line with a scanner flag, in full:\n", "\n  Refund webhook: checkout-web and core-api …\n", "[ Full text ] shows all ",
		"⚑ [ ] pii email at line", ": bora…(21)", "0 of 1 scanner flags acknowledged", "1 scanner flag isn't acknowledged yet", "[ Go to the flag ]")
	u.keys("a", "y")
	u.not(yesNo)
	u.m.SetSize(160, 7) // the flag is off screen: space goes to it first
	u.keys("space")
	u.want("0 of 1 scanner flags acknowledged", "⚑ [ ] pii email")
	u.m.SetSize(160, 400) // the resize closed the popup: Approve again
	u.keys("a")
	r.tm.run("ada", thread+"\n", exitError, "", "another approve of "+thread+" is running", "approve", thread)

	// The last flag acknowledged, the full text shows, as the short view
	// leaves lines out, here all on screen, and the dialog follows. Keys
	// typed while the drain runs, or before the terminal answered the query
	// sent after the dialog, do nothing.
	_, drain := u.m.Update(tea.KeyPressMsg{Code: tea.KeySpace})
	u.want("1 of 1 scanner flags acknowledged")
	drained := drain() // the drain ran; what it returns is not handed over yet
	u.keys("y", "enter", "q")
	u.not(yesNo)
	fence := u.apply(drained)
	u.want(ask, "…")
	u.not(yesNo)
	u.keys("y", "n", "enter")
	u.want(ask, "…")
	u.send(fence())
	u.want(ask, yesNo)
	if files := hubFiles(t, r.tm); u.drains != 1 || strings.Contains(files, "threads/") {
		t.Fatalf("%d drains before the confirm line, want 1; the hub:\n%s", u.drains, files)
	}

	// The terminal check runs again before sending.
	u.noTTY = true
	u.click("[ Yes ]", false)
	u.want("reads your confirmation only on the terminal it runs in the foreground of")
	u.noTTY = false
	u.pick(thread, "! core-api")
	u.menu(1)
	u.keys("space") // a new screen: the flag again, then the full text and the dialog

	// No key sends from the dialog; Esc and [ No ] close it: nothing is
	// sent, the screen and the draft stay, and no button on it sends.
	u.keys("y", "Y", "n", "enter", "space", "a")
	u.want(ask, yesNo)
	for _, close := range []func(){func() { u.keys("esc") }, func() { u.click("[ No ]", false) }} {
		u.want(ask, yesNo)
		close()
		u.not(ask)
		u.want("Each line follows", "[ Short view ] [ Back ] [ ? keys ]  right-click or m: approve, edit, delete")
		u.keys("a")
	}
	if files := hubFiles(t, r.tm); strings.Contains(files, "threads/") {
		t.Fatalf("a closed dialog sent:\n%s", files)
	}

	// A click on [ Yes ] sends the bytes shown, here as they are.
	u.want(ask, yesNo, flow.Gutter+"**Q1.** Where does a refund change state?")
	shown := u.view()
	u.click("[ Yes ]", false)
	m := regexp.MustCompile(`Sent (\S+) \(hub commit`).FindStringSubmatch(u.view())
	if m == nil {
		t.Fatalf("not sent:\n%s", u.view())
	}
	blob := gitIn(t, r.tm.remote, "cat-file", "blob", "main:"+m[1])
	size := sizeRe.FindStringSubmatch(shown)
	if size == nil || size[1] != fmt.Sprint(len(blob)) || size[2] != fmt.Sprintf("%x", sha256.Sum256([]byte(blob))) {
		t.Errorf("the screen showed %q; the hub has %d bytes, sha256 %x", size, len(blob), sha256.Sum256([]byte(blob)))
	}
	body := regexp.MustCompile(`(?m)^  ⚑ .*\n`).ReplaceAllString(shown, "")
	if !strings.Contains(body, flow.Screen(blob, 160)) {
		t.Errorf("the screen showed:\n%s\nthe hub has:\n%s", shown, blob)
	}
	es, err := audit.New(audit.Path(config.Paths{Data: filepath.Join(r.tm.homes["ada"], "data")})).Read()
	if err != nil || !strings.Contains(fmt.Sprint(es), "flag.acknowledged") || !strings.Contains(fmt.Sprint(es), "email line 34") ||
		!strings.Contains(fmt.Sprint(es), "scanner flags acknowledged: 1, list sha256 ") {
		t.Errorf("the audit log lacks the acknowledged flag (%v):\n%v", err, es)
	}
	u.want("· Bora  waiting for Bora")
}

// TestTUIRefreshUnderGate: neither a tick nor a sync that started before
// the approve screen opened changes what it shows.
func TestTUIRefreshUnderGate(t *testing.T) {
	r := newReview(t)
	thread := r.ask(reqBody)
	u := newTUI(t, r.tm, "ada")
	_, pending := u.m.Update(inbox.TickMsg(clock)) // a check, still running
	u.pick(thread, "! core-api")
	u.menu(1)
	shown, opens := u.view(), u.opens
	second := r.ask(reqBody)
	u.send(pending(), inbox.TickMsg(clock.Add(time.Hour)))
	if v := u.view(); v != shown || u.opens != opens+1 {
		t.Fatalf("a refresh under the approve screen (%d syncs, want %d) changed it from:\n%s\nto:\n%s", u.opens, opens+1, shown, v)
	}
	u.keys("esc", "q")
	u.pick(second, "! core-api")
}

// TestTUIRenumber: Bora's note takes seq 2 while Ada's approve screen
// shows hers there. Her Yes sends nothing; the screen shows her note moved
// to seq 3, and only a and Yes again send it.
func TestTUIRenumber(t *testing.T) {
	r := newReview(t)
	thread, _, _ := r.send(reqBody)
	r.tm.run("ada", "", exitOK, "at seq 2", "", "note", "--file", r.file("From Ada.\n"), thread)
	u := newTUI(t, r.tm, "ada")
	u.pick(thread, "! core-api")
	u.menu(1)
	u.want("Send a note to Bora — Refund webhook: checkout-web and core-api (core-api)?\n", "\n  From Ada.\n", "Send this to Bora (core-api)?", yesNo)
	r.tm.run("bora", "", exitOK, "at seq 2", "", "note", "--file", r.file("From Bora.\n"), thread)
	r.tm.run("bora", thread+"\n", exitOK, "/002-note.v1.md (hub commit", "", "approve", thread)
	u.click("[ Yes ]", false)
	u.want("Your draft moved from seq 2 to seq 3, the thread's next on the hub. Read it again. (hub path", "[ Full text ] [ Back ] [ ? keys ]")
	u.keys("f")
	u.want("/003-note.v1.md\n")
	u.keys("f")
	u.not(yesNo, "Sent ")
	u.keys("y")
	u.not("Sent ")
	u.keys("a")
	u.click("[ Yes ]", false)
	u.want("/003-note.v1.md (hub commit")
}

// TestTUIDeliver: Bora's answer waits in Ada's Outbox. Enter reads it;
// Deliver, in its actions, opens the deliver screen on its exact bytes,
// which the short view leaves lines of out, and, read, the confirm line.
// n delivers nothing; d then y lets her agent read it with rapt_read.
func TestTUIDeliver(t *testing.T) {
	tm, thread, _, _ := reviewThread(t)
	u := newTUI(t, tm, "ada")
	u.want("· Bora  deliver")
	u.pick(thread, "  deliver")
	u.keys("enter")
	u.want("── Bora · answer · ", "A1. [answered] In advance(), src/refunds/job.go:40.")
	if u.m.Gated() {
		t.Fatal("Enter opened the deliver screen")
	}
	u.keys("esc")
	u.menu(1)
	u.want("The answer threads/", "/002-answer.v1.md", "rapt will deliver exactly these bytes", flow.Gutter+"**A1.** [answered] In advance(), src/refunds/job.go:40.",
		"Deliver this answer from Bora to your Claude? y / n  [ Yes ] [ No ]")
	u.keys("n")
	u.not("[ Yes ] [ No ]")
	u.keys("f")
	u.want("Deliver Bora's answer — Refund webhook: checkout-web and core-api — to your agent?\n",
		"\n  1. Where does a refund change state? — In advance(), src/refunds/job.go:40.\n", "[ Full text ] shows all ")
	cs := mcpSession(t, tm, "ada")
	callTool(t, cs, "rapt_read", map[string]any{"thread": thread}, true, "")
	u.keys("d", "y")
	u.want("Delivered seq 2 of "+thread, "answered in part")
	u.not("· Bora  deliver")
	callTool(t, cs, "rapt_read", map[string]any{"thread": thread}, false, "In advance(), src/refunds/job.go:40.")
}

// TestTUIInvalid: an answer Carol, not an owner, signed is listed under
// Invalid, which Enter on its heading opens, with its reason, and no key
// acts on it.
func TestTUIInvalid(t *testing.T) {
	r := newReview(t)
	_, req, _ := r.send(reqBody)
	ref := message.Ref{Project: "core-api", Commit: "0123456789abcdef0123456789abcdef01234567"}
	answerBy(t, r.tm, "carol", gitIn(t, r.tm.remote, "cat-file", "blob", "main:"+req), 2, ref, ansBody)
	u := newTUI(t, r.tm, "ada")
	u.want("INVALID (1), never acted on ▸")
	u.not("002-answer.v1.md: carol")
	u.pick("", "INVALID")
	u.keys("enter")
	u.want("INVALID (1), never acted on ▾")
	u.pick("", "/002-answer.v1.md: carol")
	u.want("/002-answer.v1.md: carol is not an owner of core-api")
	opens, before := u.opens, u.view()
	u.keys("enter", "a", "d")
	if v := u.view(); v != before || u.opens != opens || u.m.Gated() {
		t.Fatalf("a key acted on an invalid message:\n%s", v)
	}
}

// TestTUISmoke runs 'rapt inbox --tui' in tmux: Ada reads her flagged
// draft, then sends it with Approve in its actions menu.
func TestTUISmoke(t *testing.T) {
	tmux, err := exec.LookPath("tmux")
	if err != nil || testing.Short() {
		t.Skip("needs tmux, and not -short")
	}
	bin := filepath.Join(t.TempDir(), "rapt")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/rapt").CombinedOutput(); err != nil {
		t.Fatalf("build rapt: %v\n%s", err, out)
	}
	r := newReview(t)
	thread := r.ask(flagged)
	sock := filepath.Join(t.TempDir(), "s")
	run := func(args ...string) string {
		out, _ := exec.Command(tmux, append([]string{"-S", sock}, args...)...).CombinedOutput()
		return string(out)
	}
	home := r.tm.homes["ada"]
	run("new-session", "-d", "-x", "120", "-y", "40", "-s", "rapt", fmt.Sprintf("env -i PATH=%q HOME=%q RAPT_HOME=%q TERM=xterm-256color GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null %q inbox --tui; echo EXIT=$?; sleep 30", os.Getenv("PATH"), home, home, bin))
	t.Cleanup(func() { run("kill-server") })
	wait := func(want string) string {
		t.Helper()
		var screen string
		for range 300 {
			if screen = run("capture-pane", "-p", "-t", "rapt"); strings.Contains(screen, want) {
				return screen
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("tmux never showed %q:\n%s", want, screen)
		return ""
	}
	t.Logf("sidebar:\n%s", wait("! core-api"))
	run("send-keys", "-t", "rapt", "Enter") // the reading screen
	t.Logf("reading screen:\n%s", wait("Your document, not sent yet"))
	run("send-keys", "-t", "rapt", "m")
	t.Logf("menu:\n%s", wait("│ Approve │"))
	run("send-keys", "-t", "rapt", "Down", "Enter")
	t.Logf("approve screen:\n%s", wait("⚑ [ ] pii email"))
	run("send-keys", "-t", "rapt", "Space") // the flag acknowledged, the full text from its top, under the popup
	wait("Send this to Bora (core-api)?")
	run("send-keys", "-t", "rapt", "End") // read on the reading screen already, or not: Yes follows
	t.Logf("dialog:\n%s", wait(yesNo))
	shown := wait(yesNo)
	time.Sleep(time.Second) // Yes counts once its own query is answered, a double click's interval after it showed
	clickAt(t, run, shown, "[ Yes ]")
	wait("Sent threads/")
	run("send-keys", "-t", "rapt", "q")
	wait("EXIT=0")
	if !strings.Contains(hubFiles(t, r.tm), thread+"/001-document.v1.md") {
		t.Errorf("the hub lacks the document:\n%s", hubFiles(t, r.tm))
	}
}

// TestTUITeam: below the Outbox, the TEAM section as the hub holds it
// after the sync: its name, the approved people, me first, each with the
// projects they own, then Carol, who waits for an admin: Ada, the admin,
// reads that as waiting for her. Its rows are never selected.
func TestTUITeam(t *testing.T) {
	tm, _, _, _ := reviewThread(t)
	tm.register("carol", "carol")
	tm.run("carol", "", exitOK, "Joined the hub.", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
	name := tm.run("ada", "", exitOK, "", "", "hub", "status")
	name = strings.TrimSpace(regexp.MustCompile(`(?m)^name\s+(.*)$`).FindStringSubmatch(name)[1])
	for who, want := range map[string][]string{
		"ada":  {"TEAM · " + name + " (2)", " ├ Ada · you · admin", " ├ Bora · core-api", " └ Carol · waiting for you"},
		"bora": {"TEAM · " + name + " (2)", " ├ Bora · you", " ├ Ada · admin", " └ Carol · waiting"},
	} {
		u := newTUI(t, tm, who)
		u.m.SetSize(40, 40)
		var rows []string
		for l := range strings.Lines(u.view()) {
			rows = append(rows, strings.TrimRight(l, " \n"))
		}
		if i := slices.Index(rows, want[0]); i < 0 || !slices.Equal(rows[i:i+len(want)], want) {
			t.Errorf("%s: want the rows %q:\n%s", who, want, u.view())
		}
		u.keys(strings.Split(strings.Repeat("down ", 20), " ")[:20]...)
		if th, _ := u.m.Selected(); th == "" {
			t.Errorf("%s: the selection left the threads:\n%s", who, u.view())
		}
	}
}

// TestTUIEditThenApprove: Approve, in my draft's menu, opens its full
// text first when the short view leaves lines out, and the confirm line
// once it was read. e on the approve screen has my editor change the
// draft's text, saved as the draft; the edited draft is new: Approve shows
// its full text again, with what the edit added, before y sends it.
func TestTUIEditThenApprove(t *testing.T) {
	r := newReview(t)
	thread := r.ask(reqBody)
	u := newTUI(t, r.tm, "ada")
	u.editor = func(file string) error {
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		return os.WriteFile(file, []byte(strings.Replace(string(b), "## What we plan\n", "One more line of context.\n\n## What we plan\n", 1)), 0o600)
	}
	ask := "Send this to Bora (core-api)?"
	u.pick(thread, "! core-api")
	u.menu(1)
	u.want("Each line follows", ask, yesNo)
	u.not("One more line of context.")
	u.keys("esc", "e")
	u.want("Saved your edit of ")
	if u.m.Gated() || u.drains != 1 {
		t.Fatalf("after the edit: gated %v, %d drains", u.m.Gated(), u.drains)
	}
	u.pick(thread, "! core-api")
	u.menu(1)
	u.want("Each line follows", flow.Gutter+"One more line of context.", ask, yesNo)
	if u.drains != 2 {
		t.Fatalf("%d drains, want 2", u.drains)
	}
	u.click("[ Yes ]", false)
	u.want("Sent threads/")
}
