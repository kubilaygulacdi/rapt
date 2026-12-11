package cli

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/tui/app"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
)

// ui is 'rapt ui' as name, the inbox in its sidebar slot built as the
// command builds it, on a 120×40 window: its commands run in goroutines and
// their messages are delivered one at a time, as Bubble Tea does. The
// inbox's clock is fake and never ticks by itself.
type ui struct {
	t    *testing.T
	a    *app.App
	box  *inbox.Model
	msgs chan tea.Msg
}

func newUI(t *testing.T, tm *team, name string, argv ...string) *ui {
	t.Helper()
	return newUIWith(t, tm, name, argv...)
}

// newUIWith is newUI; the loop ticks on the real clock.
func newUIWith(t *testing.T, tm *team, name string, argv ...string) *ui {
	t.Helper()
	home := tm.homes[name]
	env := Env{
		Stdout: io.Discard, Stderr: io.Discard,
		Getenv: func(k string) string { return map[string]string{"RAPT_HOME": home}[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		},
		TTY: func() (io.ReadWriteCloser, error) { return fakeTTY{strings.NewReader(""), io.Discard}, nil },
	}
	d := tuiDeps(env, fakeTTY{strings.NewReader(""), io.Discard})
	// A sync may still run when the test ends: cleanup lets none start and
	// waits for those running, before the rapt home is removed.
	var mu sync.Mutex
	var busy sync.WaitGroup
	closed := false
	enter := func() bool {
		mu.Lock()
		defer mu.Unlock()
		if !closed {
			busy.Add(1)
		}
		return !closed
	}
	open, peek := d.Open, d.Peek
	d.Open = func(ctx context.Context) (*flow.Flow, error) {
		if !enter() {
			return nil, errors.New("the test ended")
		}
		defer busy.Done()
		return open(ctx)
	}
	d.Peek = func(ctx context.Context) (string, error) {
		if !enter() {
			return "", errors.New("the test ended")
		}
		defer busy.Done()
		return peek(ctx)
	}
	d.Tick = func(d time.Duration, f func(time.Time) tea.Msg) tea.Cmd {
		if d == inbox.SpinEvery {
			return tea.Tick(d, f)
		}
		return nil
	}
	d.Now = func() time.Time { return clock }
	u := &ui{t: t, box: inbox.New(context.Background(), d), msgs: make(chan tea.Msg, 4096)}
	a, err := app.New(app.Config{Argv: argv, Dir: t.TempDir(), Env: env.Environ(), Cols: 120, Rows: 40, Sidebar: u.box})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		a.Close()
		u.box.Close()
		mu.Lock()
		closed = true
		mu.Unlock()
		busy.Wait()
	})
	u.a = a
	u.deliver(tea.WindowSizeMsg{Width: 120, Height: 40})
	u.run(a.Init())
	return u
}

func (u *ui) run(cmd tea.Cmd) {
	if cmd != nil {
		go func() { u.msgs <- cmd() }()
	}
}

func (u *ui) deliver(msg tea.Msg) {
	switch msg := msg.(type) {
	case nil:
	case tea.BatchMsg:
		for _, c := range msg {
			u.run(c)
		}
	case tea.RawMsg: // the terminal answers a gate's query (DA1)
		if msg.Msg == ansi.RequestPrimaryDeviceAttributes {
			u.run(func() tea.Msg { return uv.PrimaryDeviceAttributesEvent{62, 22} })
		}
	default:
		_, cmd := u.a.Update(msg)
		u.run(cmd)
	}
}

func (u *ui) view() string { return ansi.Strip(u.a.View().Content) }

// until delivers messages until the screen holds want, and returns it.
func (u *ui) until(want string) string {
	u.t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		if v := u.view(); strings.Contains(v, want) {
			return v
		}
		select {
		case msg := <-u.msgs:
			u.deliver(msg)
		case <-deadline:
			u.t.Fatalf("the screen never showed %q:\n%s", want, u.view())
		}
	}
}

// settle delivers messages for d.
func (u *ui) settle(d time.Duration) {
	for end := time.After(d); ; {
		select {
		case msg := <-u.msgs:
			u.deliver(msg)
		case <-end:
			return
		}
	}
}

var ctrlP = tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl}

// keys presses each key: ctrl+p, a named one ("enter", "esc", "end") or a
// rune; typed types a string a rune at a time.
func (u *ui) keys(keys ...string) {
	named := map[string]rune{"enter": tea.KeyEnter, "esc": tea.KeyEscape, "end": tea.KeyEnd}
	for _, k := range keys {
		switch c, ok := named[k]; {
		case k == "ctrl+p":
			u.deliver(ctrlP)
		case ok:
			u.deliver(tea.KeyPressMsg{Code: c})
		default:
			u.deliver(tea.KeyPressMsg{Code: []rune(k)[0], Text: k})
		}
	}
}

// click clicks the middle of label, on the first line of the workspace
// holding it, as the terminal reports a left click.
func (u *ui) click(label string) {
	u.t.Helper()
	x, y, ok := cellOf(u.view(), label)
	if !ok {
		u.t.Fatalf("the screen lacks %q:\n%s", label, u.view())
	}
	u.deliver(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
}

// cellOf is the cell in the middle of label on screen, on the first line
// holding it.
func cellOf(screen, label string) (x, y int, ok bool) {
	for y, l := range strings.Split(screen, "\n") {
		if i := strings.Index(l, label); i >= 0 {
			return ansi.StringWidth(l[:i]) + ansi.StringWidth(label)/2, y, true
		}
	}
	return 0, 0, false
}

// clickAt clicks label on screen, a tmux pane's capture, through run
// (tmux), as a terminal reports a left click (SGR): its press and release.
func clickAt(t *testing.T, run func(...string) string, screen, label string) {
	t.Helper()
	x, y, ok := cellOf(screen, label)
	if !ok {
		t.Fatalf("the screen lacks %q:\n%s", label, screen)
	}
	args := []string{"send-keys", "-t", "rapt", "-H"}
	for _, b := range []byte(fmt.Sprintf("\x1b[<0;%d;%dM\x1b[<0;%d;%dm", x+1, y+1, x+1, y+1)) {
		args = append(args, fmt.Sprintf("%02x", b))
	}
	run(args...)
}

func (u *ui) typed(s string) {
	for _, r := range s {
		u.keys(string(r))
	}
}

// TestUIInboxFocus: keys typed in a pane, a, m and Enter included, never
// reach the inbox, so they can't open a gate; after ctrl+p i they do, and
// after Esc they go back to the pane.
func TestUIInboxFocus(t *testing.T) {
	r := newReview(t)
	r.ask(reqBody)
	u := newUI(t, r.tm, "ada", "cat")
	u.until("! core-api · Refun")
	u.keys("a", "d", "m", "enter")
	u.typed("first")
	u.keys("enter")
	u.until("first")
	u.settle(time.Second)
	if v := u.view(); u.box.Gated() || u.box.Wide() || strings.Contains(v, "│ Approve │") {
		t.Fatalf("a key typed in the pane reached the inbox:\n%s", v)
	}
	u.keys("ctrl+p", "i", "m", "down", "enter") // Approve
	u.until("sha256 ")
	u.keys("q", "esc")
	u.typed("second")
	u.keys("enter")
	if v := u.until("second"); strings.Contains(v, "[ Full text ] shows all ") {
		t.Fatalf("the gate is still open:\n%s", v)
	}
}

// uiSizeRe finds the gate's size and SHA-256 lines inside the shell's box.
var uiSizeRe = regexp.MustCompile(`([0-9]+) bytes · lines [0-9]+-[0-9]+ of [0-9]+.*\n│sha256 ([0-9a-f]{64})`)

// TestUIGatePaneOutput: while the approve screen shows the exact bytes
// beside the pane, the pane prints and exits, in view, and ctrl+p | is
// pressed: the screen is unchanged, its last line still counts as unread,
// and no pane was split.
func TestUIGatePaneOutput(t *testing.T) {
	r := newReview(t)
	r.ask(strings.Replace(reqBody, "One section per question.\n", "One section per question.\n"+strings.Repeat("More.\n", 60)+"The end.\n", 1))
	go_ := filepath.Join(t.TempDir(), "go")
	u := newUI(t, r.tm, "ada", "sh", "-c", `while [ ! -e "$0" ]; do sleep 0.05; done; seq 1 50; touch "$0.done"; exit 3`, go_)
	u.until("! core-api · Refun")
	u.keys("ctrl+p", "i", "m", "down", "enter") // Approve: the exact bytes, as the short view leaves lines out
	u.until("more below: pgdn, end")
	shown := u.box.View().Content
	if err := os.WriteFile(go_, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; u.settle(50 * time.Millisecond) {
		if _, err := os.Stat(go_ + ".done"); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("the pane never finished")
		}
	}
	u.settle(time.Second)
	u.keys("ctrl+p", "|")
	if v := u.box.View().Content; v != shown {
		t.Fatalf("pane output, its exit or ctrl+p | changed the approve screen from:\n%s\nto:\n%s", shown, v)
	}
	if v := u.view(); strings.Count(v, "╭─ sh") != 1 || !strings.Contains(v, "│50") || !strings.Contains(v, "[exited: 3]") || !strings.Contains(v, "rapt will sign") {
		t.Fatalf("want the approve screen beside one pane, which printed 50 and exited:\n%s", v)
	}
	u.keys("ctrl+p", "q")
	u.until("quit? the open inbox screen sends nothing y/n")
	u.keys("n", "a")
	u.until("Read to the end first: ")
	u.keys("q", "esc")
	if v := u.until("[exited: 3]"); strings.Count(v, "╭─ sh") != 1 || !strings.Contains(v, "│50") {
		t.Fatalf("want one pane, which printed 50 and exited:\n%s", v)
	}
}

// TestUIQuitReleasesLock: with the approve screen open, its approve lock
// is held; ctrl+p q asks first, y quits, and closing the inbox, as 'rapt
// ui' does on its way out, releases the lock.
func TestUIQuitReleasesLock(t *testing.T) {
	r := newReview(t)
	thread := r.ask(reqBody)
	u := newUI(t, r.tm, "ada", "cat")
	u.until("! core-api · Refun")
	u.keys("ctrl+p", "i", "m", "down", "enter")
	u.until("sha256 ")
	r.tm.run("ada", thread+"\n", exitError, "", "another approve of "+thread+" is running", "approve", thread)
	u.keys("ctrl+p", "q")
	u.until("quit? the open inbox screen sends nothing y/n")
	if _, cmd := u.a.Update(tea.KeyPressMsg{Code: 'y', Text: "y"}); cmd == nil || cmd() != (tea.QuitMsg{}) {
		t.Fatal("y did not quit")
	}
	u.box.Close()
	r.tm.run("ada", "no\n", exitError, "", `you typed "no"`, "approve", thread)
}

// TestUITerminalCheck: 'rapt ui' runs the inbox's gate only on the terminal
// it is the foreground job of, through approve's own check, which fails
// here; it never starts without it.
func TestUITerminalCheck(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out, errOut strings.Builder
	code := Run(context.Background(), []string{"ui", "--", "true"}, Env{
		Stdout: &out, Stderr: &errOut, Stdin: f,
		Getenv:     func(k string) string { return map[string]string{"RAPT_HOME": t.TempDir()}[k] },
		Environ:    os.Environ,
		IsTerminal: func() bool { return true }, OutIsTerminal: func() bool { return true },
		TTY: func() (io.ReadWriteCloser, error) {
			return nil, errors.New("this process is not the foreground job of its terminal")
		},
		Getwd: func() (string, error) { return t.TempDir(), nil },
	})
	if code != exitError || !strings.Contains(errOut.String(), "ui shows the inbox and reads your confirmation only on the terminal it runs in the foreground of") {
		t.Errorf("rapt ui without its terminal: code %d, stderr %q", code, errOut.String())
	}
}

// TestUIGateInput: while the approve screen is open, typed keys, a
// paste and the wheel go to it only, never to the pane.
func TestUIGateInput(t *testing.T) {
	r := newReview(t)
	r.ask(reqBody)
	u := newUI(t, r.tm, "ada", "cat")
	u.until("! core-api · Refun")
	u.keys("ctrl+p", "i", "m", "down", "enter")
	u.until("sha256 ")
	if v := u.view(); !strings.Contains(v, "╮╭─ cat") {
		t.Fatalf("the approve screen covers the pane:\n%s", v)
	}
	u.typed("T-xy")
	u.deliver(tea.PasteMsg{Content: "zw"})
	u.deliver(tea.MouseWheelMsg{X: 60, Y: 20, Button: tea.MouseWheelDown})
	if !u.box.Gated() {
		t.Fatal("the approve screen closed")
	}
	u.keys("q", "esc")
	u.typed("ok")
	u.keys("enter")
	if v := u.until("│ok"); strings.Contains(v, "xy") || strings.Contains(v, "zw") {
		t.Fatalf("the pane got what was typed on the approve screen:\n%s", v)
	}
}

// TestUIApprove: Ada sends her draft from the approve screen inside 'rapt
// ui'; the hub has the bytes the screen showed.
func TestUIApprove(t *testing.T) {
	r := newReview(t)
	thread := r.ask(reqBody)
	u := newUI(t, r.tm, "ada", "cat")
	u.until("! core-api · Refun")
	u.keys("ctrl+p", "i", "m", "down", "enter") // Approve: the short view leaves lines out, so the full text
	u.until("Read to the end first: ")
	u.keys("end")
	shown := u.until(yesNo)
	if !strings.Contains(shown, "Send this to Bora (core-api)?") {
		t.Fatalf("the dialog does not name who receives it:\n%s", shown)
	}
	u.keys("y", "enter")
	u.until(yesNo)        // no key sends
	u.settle(time.Second) // Yes counts once its own query is answered, a double click's interval after it showed
	u.click("[ Yes ]")
	u.until("· Sent")
	u.until("Your document to Bora was sent") // the sync after it, at once
	blob := gitIn(t, r.tm.remote, "cat-file", "blob", "main:"+regexp.MustCompile(`threads/\S+/`+thread+`/001-document.v1.md`).FindString(hubFiles(t, r.tm)))
	if s := uiSizeRe.FindStringSubmatch(shown); s == nil || s[1] != fmt.Sprint(len(blob)) || s[2] != fmt.Sprintf("%x", sha256.Sum256([]byte(blob))) {
		t.Errorf("the screen showed %q; the hub has %d bytes, sha256 %x:\n%s", s, len(blob), sha256.Sum256([]byte(blob)), shown)
	}
}

// TestUIInboxSmoke runs 'rapt ui -- bash' in tmux with a joined hub and
// one draft: ctrl+p i, Approve in the draft's actions, read to the end, a
// click on the dialog's [ Yes ].
func TestUIInboxSmoke(t *testing.T) {
	tmux, err := exec.LookPath("tmux")
	if err != nil || testing.Short() {
		t.Skip("needs tmux, and not -short")
	}
	bin := filepath.Join(t.TempDir(), "rapt")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/rapt").CombinedOutput(); err != nil {
		t.Fatalf("build rapt: %v\n%s", err, out)
	}
	r := newReview(t)
	thread := r.ask(reqBody)
	sock := filepath.Join(t.TempDir(), "s")
	run := func(args ...string) string {
		out, _ := exec.Command(tmux, append([]string{"-S", sock, "-f", "/dev/null"}, args...)...).CombinedOutput()
		return string(out)
	}
	home := r.tm.homes["ada"]
	run("new-session", "-d", "-x", "120", "-y", "40", "-s", "rapt", fmt.Sprintf("env -i PATH=%q HOME=%q RAPT_HOME=%q TERM=xterm-256color GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null PS1='$ ' %q ui --cwd %q -- bash --norc --noprofile; echo EXIT=$?; sleep 30", os.Getenv("PATH"), home, home, bin, home))
	t.Cleanup(func() { run("kill-server") })
	wait := func(want string) string {
		t.Helper()
		var screen string
		for range 400 {
			if screen = run("capture-pane", "-p", "-t", "rapt"); strings.Contains(screen, want) {
				return screen
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("tmux never showed %q:\n%s", want, screen)
		return ""
	}
	wait("$ ")
	t.Logf("rapt ui:\n%s", wait("! core-api · Refun"))
	run("send-keys", "-t", "rapt", "C-p", "i")
	run("send-keys", "-t", "rapt", "Enter")
	t.Logf("reading screen:\n%s", wait("── Your document, not sent yet"))
	run("send-keys", "-t", "rapt", "m")
	t.Logf("menu:\n%s", wait("│ Approve │"))
	run("send-keys", "-t", "rapt", "Down", "Enter")
	t.Logf("approve screen:\n%s", wait("Send this to Bora (core-api)?"))
	run("send-keys", "-t", "rapt", "End") // read on the reading screen already, or not: Yes follows
	t.Logf("dialog:\n%s", wait(yesNo))
	shown := wait(yesNo)
	time.Sleep(time.Second) // Yes counts once its own query is answered, a double click's interval after it showed
	clickAt(t, run, shown, "[ Yes ]")
	t.Logf("sent:\n%s", wait("· Sent"))
	run("send-keys", "-t", "rapt", "C-p", "q")
	wait("quit and stop 1")
	run("send-keys", "-t", "rapt", "y")
	wait("EXIT=0")
	if !strings.Contains(hubFiles(t, r.tm), thread+"/001-document.v1.md") {
		t.Errorf("the hub lacks the document:\n%s", hubFiles(t, r.tm))
	}
}

// TestReview20SmallWindowSeen (review of PR #20): on a 20×5 window the
// approve screen's box is 18×1 inside, too small for its text, size and
// SHA-256. It says so and takes no key but Esc: End marks nothing read, a
// opens no prompt. Back at full size, a still wants the last line read.
func TestReview20SmallWindowSeen(t *testing.T) {
	r := newReview(t)
	r.ask(strings.Replace(reqBody, "One section per question.\n", "One section per question.\n"+strings.Repeat("More.\n", 60)+"LAST-LINE.\n", 1))
	u := newUI(t, r.tm, "ada", "cat")
	u.until("! core-api · Refun")
	u.keys("ctrl+p", "i", "m", "down", "enter")
	u.until("more below: pgdn, end")
	u.deliver(tea.WindowSizeMsg{Width: 20, Height: 5})
	u.keys("end", "a", "a")
	if v := u.box.View().Content; !strings.Contains(v, "window too small for this screen") {
		t.Fatalf("the screen at 20×5:\n%s", v)
	}
	u.deliver(tea.WindowSizeMsg{Width: 120, Height: 40})
	if v := u.view(); strings.Contains(v, yesNo) || strings.Contains(v, "LAST-LINE") {
		t.Fatalf("keys at 20×5 scrolled or prompted:\n%s", v)
	}
	u.keys("a")
	u.until("Read to the end first: ")
}

// TestReview20OpenAfterEsc (review of PR #20): Ada chooses Approve on her
// draft, then presses Esc while it opens, and types to the pane. The screen never takes
// over, its approve lock is released, and what she types reaches the pane.
func TestReview20OpenAfterEsc(t *testing.T) {
	r := newReview(t)
	thread := r.ask(reqBody)
	u := newUI(t, r.tm, "ada", "cat")
	u.until("! core-api · Refun")
	u.keys("ctrl+p", "i", "m", "down", "enter", "esc") // back to the pane before the screen opens
	u.settle(3 * time.Second)
	u.typed("ok")
	u.keys("enter")
	u.settle(time.Second)
	if v := u.view(); !strings.Contains(v, "│ok") || u.box.Gated() {
		t.Errorf("after Esc, a screen that finished opening took the keys typed for the pane (gated %v):\n%s", u.box.Gated(), v)
	}
	r.tm.run("ada", "no\n", exitError, "", `you typed "no"`, "approve", thread)
}

// TestUIThreadPanel: Enter on a thread opens its reading screen in a panel
// beside the pane, which stays in view and, after a click, takes keys again with the
// panel open; Esc in the inbox closes the panel, and a second Esc goes back
// to the pane.
func TestUIThreadPanel(t *testing.T) {
	r := newReview(t)
	r.send(reqBody)
	u := newUI(t, r.tm, "ada", "cat")
	u.until("· Bora")
	u.keys("ctrl+p", "i", "enter")
	if v := u.until("── Ada · request · "); !u.box.Wide() || !strings.Contains(v, "╮╭─ cat") {
		t.Fatalf("the thread is not beside the pane (wide %v):\n%s", u.box.Wide(), v)
	}
	u.deliver(tea.MouseClickMsg{X: 100, Y: 10, Button: tea.MouseLeft})
	u.typed("hi")
	u.keys("enter")
	if v := u.until("│hi"); !strings.Contains(v, "── Ada · request · ") {
		t.Fatalf("typing in the pane closed the panel:\n%s", v)
	}
	u.keys("ctrl+p", "i", "esc")
	if v := u.view(); u.box.Wide() || strings.Contains(v, "── Ada · request · ") {
		t.Fatalf("esc in the inbox left the panel open:\n%s", v)
	}
	u.keys("esc")
	u.typed("ok")
	u.keys("enter")
	u.until("│ok")
}
