package cli

// Regression tests from the independent review of PR #28 (one-key confirm
// on the inbox gate): each states a property the gate claims.

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
)

// TestReview28StrayAnswer: a DA1 answer no confirm line asked for (from an
// $EDITOR run with e, or a background job on the terminal) counts for
// nothing: the next line still waits for its own query's answer, so a y
// read before that sends nothing. A late answer to a line that was stopped
// counts for that line, not the next. A gate opened again after an answer
// was lost is not stuck.
func TestReview28StrayAnswer(t *testing.T) {
	r := newReview(t)
	thread := r.ask(reqBody)
	ask := "Send " + thread + " to core-api? "
	answer := uv.PrimaryDeviceAttributesEvent{62, 22}
	u := newTUI(t, r.tm, "ada")
	// line presses a and shows the confirm line; its query is sent, and not
	// answered yet.
	line := func() {
		t.Helper()
		_, drain := u.m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
		_, after := u.m.Update(drain())
		_, query := u.m.Update(after())
		if q, ok := query().(tea.RawMsg); !ok || q.Msg != ansi.RequestPrimaryDeviceAttributes {
			t.Fatalf("no query after the confirm line: %v", q)
		}
		u.want(ask + "…")
	}
	sent := func() bool { return strings.Contains(hubFiles(t, r.tm), "threads/") }
	u.pick("approve " + thread)
	u.keys("enter")

	u.send(answer) // stray
	line()
	u.keys("y")
	if u.want(ask+"…", "Nothing was sent: that y came before this question showed"); sent() {
		t.Fatal("a stray answer let a y sent before this line's answer send")
	}

	u.keys("esc") // stopped before its answer
	line()
	u.send(answer) // the stopped line's, late
	if u.keys("y"); sent() {
		t.Fatal("a late answer to a stopped line let the next one send")
	}
	u.want(ask + "…")
	u.send(answer)
	u.want(ask + "y / n")

	u.keys("n")
	line()
	u.keys("esc", "q") // its answer is lost
	u.pick("approve " + thread)
	u.keys("enter")
	line()
	u.send(answer)
	u.want(ask + "y / n")
	if u.keys("y"); !sent() {
		t.Fatalf("a gate opened again stays without its answer:\n%s", u.view())
	}
}

// TestReview28QueryAfterLine: 'rapt inbox --tui' as Bubble Tea runs it.
// The confirm line's DA1 query reaches the terminal after the line does,
// so the terminal's answer comes after it has the line.
func TestReview28QueryAfterLine(t *testing.T) {
	r := newReview(t)
	thread := r.ask(reqBody)
	home := r.tm.homes["ada"]
	env := Env{
		Stdout: io.Discard, Stderr: io.Discard,
		Getenv: func(k string) string { return map[string]string{"RAPT_HOME": home}[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		},
		TTY: func() (io.ReadWriteCloser, error) { return fakeTTY{strings.NewReader(""), io.Discard}, nil },
	}
	m := inbox.New(context.Background(), tuiDeps(env, fakeTTY{strings.NewReader(""), io.Discard}))
	defer m.Close()
	in, keys := io.Pipe()
	out := &syncBuf{}
	ctx, cancel := context.WithCancel(context.Background())
	p := tea.NewProgram(fullScreen{m}, tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(out), tea.WithWindowSize(120, 80))
	done := make(chan struct{})
	go func() { _, _ = p.Run(); close(done) }()
	defer func() { cancel(); keys.Close(); <-done }()
	wait := func(want string) {
		t.Helper()
		for range 400 {
			if strings.Contains(out.String(), want) {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("never wrote %q:\n%s", want, ansi.Strip(out.String()))
	}
	wait("approve " + thread)
	_, _ = keys.Write([]byte("\r"))
	wait("rapt will sign")
	mark := len(out.String())
	_, _ = keys.Write([]byte("a"))
	wait(ansi.RequestPrimaryDeviceAttributes)
	tail := out.String()[mark:]
	q, l := strings.Index(tail, ansi.RequestPrimaryDeviceAttributes), strings.Index(tail, "core-api? …")
	if l < 0 || q < l {
		t.Errorf("the query went out at byte %d, the confirm line at byte %d", q, l)
	}
}
