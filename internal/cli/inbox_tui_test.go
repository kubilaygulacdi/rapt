package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/poke/internal/flow"
	"github.com/kubilaygulacdi/poke/internal/message"
	"github.com/kubilaygulacdi/poke/internal/tui/inbox"
)

// tui is a person's inbox model with the deps 'poke inbox --tui' gives it,
// driven as Bubble Tea drives it but one message at a time. Its clock is
// fake and never ticks by itself; opens counts the syncs.
type tui struct {
	t     *testing.T
	m     *inbox.Model
	now   time.Time
	opens int
}

var clock = time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)

func newTUI(t *testing.T, tm *team, name string) *tui {
	t.Helper()
	home := tm.homes[name]
	env := Env{
		Stdout: io.Discard, Stderr: io.Discard,
		Getenv: func(k string) string { return map[string]string{"POKE_HOME": home}[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		},
	}
	u := &tui{t: t}
	d := tuiDeps(env, fakeTTY{strings.NewReader(""), io.Discard})
	open := d.Open
	d.Open = func(ctx context.Context) (*flow.Flow, error) { u.opens++; return open(ctx) }
	d.Tick = func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil }
	u.now, d.Now = clock, func() time.Time { return u.now }
	u.m = inbox.New(context.Background(), d)
	u.m.SetSize(160, 400)
	u.send(u.m.Init()())
	return u
}

// send gives the model msgs, and what the commands it returns produce.
func (u *tui) send(msgs ...tea.Msg) {
	for len(msgs) > 0 {
		msg := msgs[0]
		msgs = msgs[1:]
		if b, ok := msg.(tea.BatchMsg); ok {
			for _, c := range b {
				msgs = append(msgs, c())
			}
		} else if msg != nil {
			if _, cmd := u.m.Update(msg); cmd != nil {
				msgs = append(msgs, cmd())
			}
		}
	}
}

// keys presses each key: a named one ("enter", "space", "down") or a rune.
func (u *tui) keys(keys ...string) {
	named := map[string]rune{"enter": tea.KeyEnter, "esc": tea.KeyEscape, "tab": tea.KeyTab, "space": tea.KeySpace, "down": tea.KeyDown, "up": tea.KeyUp, "pgdown": tea.KeyPgDown}
	for _, k := range keys {
		if c, ok := named[k]; ok {
			u.send(tea.KeyPressMsg{Code: c})
		} else {
			u.send(tea.KeyPressMsg{Code: []rune(k)[0], Text: k})
		}
	}
}

// typed types s, a key press per rune.
func (u *tui) typed(s string) {
	for _, r := range s {
		u.keys(string(r))
	}
}

func (u *tui) view() string { return ansi.Strip(u.m.View().Content) }

// pick selects the first sidebar row holding label.
func (u *tui) pick(label string) {
	u.t.Helper()
	u.keys(strings.Split(strings.Repeat("up ", 50), " ")[:50]...)
	for range 50 {
		for l := range strings.Lines(u.m.View().Content) {
			if strings.HasPrefix(l, "\x1b[7m") && strings.Contains(ansi.Strip(l), label) {
				return
			}
		}
		u.keys("down")
	}
	u.t.Fatalf("no row holds %q:\n%s", label, u.view())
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
// note. Each sidebar lists what the flow verified, with counts; the thread
// pane shows each message checked and each question's status; a tick, or
// g, syncs again and shows the time.
func TestTUISidebar(t *testing.T) {
	tm, thread, _, _ := reviewThread(t)
	note := filepath.Join(t.TempDir(), "note.md")
	if err := os.WriteFile(note, []byte("Thanks.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tm.run("ada", "", exitOK, "at seq 3", "", "note", "--file", note, thread)
	ada := newTUI(t, tm, "ada")
	ada.want("NEEDS ME (2)", "approve "+thread+" note 3 → core-api", "deliver "+thread+" answer 2 from bora", "INBOX (0)",
		"OUTBOX (1)", thread+" partly_answered → core-api", "synced 12:00:00")
	ada.pick(thread + " partly_answered")
	ada.want(thread+"  partly_answered  ada asked core-api", "  Q1  answered", "  Q2  not_found", "valid, signed by ada: request 1",
		"valid, signed by bora: answer 2", flow.Gutter+"**A1.** [answered] In advance(), src/refunds/job.go:40.")
	bora := newTUI(t, tm, "bora")
	bora.want("NEEDS ME (0)", "INBOX (1)", thread+" request from ada → core-api", "OUTBOX (0)")
	opens := ada.opens
	ada.now = clock.Add(time.Hour)
	ada.send(inbox.TickMsg(ada.now))
	ada.want("synced 13:00:00")
	ada.keys("g")
	if ada.opens != opens+2 {
		t.Errorf("a tick and g synced %d times, want 2", ada.opens-opens)
	}
}

// TestTUIInvalid: an answer Carol, not an owner, signed is listed under
// Invalid with its reason, and no key acts on it.
func TestTUIInvalid(t *testing.T) {
	r := newReview(t)
	_, req, _ := r.send(reqBody)
	ref := message.Ref{Project: "core-api", Commit: "0123456789abcdef0123456789abcdef01234567"}
	answerBy(t, r.tm, "carol", gitIn(t, r.tm.remote, "cat-file", "blob", "main:"+req), 2, ref, ansBody)
	u := newTUI(t, r.tm, "ada")
	u.want("Invalid (1), never acted on ▸ i")
	u.not("002-answer.v1.md: carol")
	u.keys("i")
	u.pick("/002-answer.v1.md: carol")
	u.want("/002-answer.v1.md: carol is not an owner of core-api")
	opens, before := u.opens, u.view()
	u.keys("enter", "a", "d")
	if v := u.view(); v != before || u.opens != opens {
		t.Fatalf("a key acted on an invalid message:\n%s", v)
	}
}

// TestTUISmoke runs 'poke inbox --tui' in tmux: Ada's draft is listed,
// and q quits.
func TestTUISmoke(t *testing.T) {
	tmux, err := exec.LookPath("tmux")
	if err != nil || testing.Short() {
		t.Skip("needs tmux, and not -short")
	}
	bin := filepath.Join(t.TempDir(), "poke")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/poke").CombinedOutput(); err != nil {
		t.Fatalf("build poke: %v\n%s", err, out)
	}
	r := newReview(t)
	thread := r.ask(reqBody)
	sock := filepath.Join(t.TempDir(), "s")
	run := func(args ...string) string {
		out, _ := exec.Command(tmux, append([]string{"-S", sock}, args...)...).CombinedOutput()
		return string(out)
	}
	home := r.tm.homes["ada"]
	run("new-session", "-d", "-x", "120", "-y", "40", "-s", "poke", fmt.Sprintf("env -i PATH=%q HOME=%q POKE_HOME=%q TERM=xterm-256color GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null %q inbox --tui; echo EXIT=$?; sleep 30", os.Getenv("PATH"), home, home, bin))
	t.Cleanup(func() { run("kill-server") })
	wait := func(want string) string {
		t.Helper()
		var screen string
		for range 300 {
			if screen = run("capture-pane", "-p", "-t", "poke"); strings.Contains(screen, want) {
				return screen
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("tmux never showed %q:\n%s", want, screen)
		return ""
	}
	t.Logf("sidebar:\n%s", wait("approve "+thread+" request 1 → core-api"))
	run("send-keys", "-t", "poke", "q")
	wait("EXIT=0")
}
