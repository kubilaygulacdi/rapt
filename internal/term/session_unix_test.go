//go:build unix

package term

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/kubilaygulacdi/rapt/internal/testhome"
)

// TestMain: run under the name claude, the test binary is the program
// TestForeground runs in the terminal, which waits there until it is
// killed. A renamed system tool may not run under another name: a multicall
// coreutils picks the tool by argv[0].
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "claude" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(testhome.Run(m)) // never the real home
}

func sh(script string) []string { return []string{"sh", "-c", script} }

func TestSessionRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := start(t, Config{
		Argv: sh(`printf 'ready %s %s %s %s\n' "$TERM" "$COLORTERM" "$FOO" "$(basename "$(pwd)")"; read line; printf 'got:%s\n' "$line"; exit 3`),
		Dir:  dir,
		Env:  []string{"TERM=dumb", "FOO=bar", "PATH=" + os.Getenv("PATH")},
	})
	waitScreen(t, s, "ready xterm-256color truecolor bar "+filepath.Base(dir))
	if _, err := s.Write([]byte("hello\r")); err != nil {
		t.Fatal(err)
	}
	waitScreen(t, s, "got:hello")
	waitDone(t, s)
	var exit *exec.ExitError
	if err := s.Exit(); !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Errorf("Exit() = %v, want exit status 3", err)
	}
}

func TestSessionResize(t *testing.T) {
	s := start(t, Config{Argv: sh(`stty size; read x; stty size; read x`), Env: os.Environ(), Cols: 80, Rows: 24})
	waitScreen(t, s, "24 80")
	s.Resize(100, 30)
	if c, r := s.Emulator().Size(); c != 100 || r != 30 {
		t.Errorf("emulator is %dx%d after Resize(100, 30)", c, r)
	}
	_, _ = s.Write([]byte("\r"))
	waitScreen(t, s, "30 100")
}

// TestSessionReplies checks that the emulator's answer to a cursor position
// query reaches the child, and that a query does not block the output pump.
func TestSessionReplies(t *testing.T) {
	s := start(t, Config{Argv: sh(`stty raw -echo; printf '\033[6n'; dd bs=1 count=6 >/dev/null 2>&1; printf ok`), Env: os.Environ()})
	waitScreen(t, s, "ok")
}

func TestSessionSurvivesEmulatorPanic(t *testing.T) {
	s := start(t, Config{
		Argv: sh(`read a; printf '` + crash + `'; read b; printf 'b:%s\n' "$b"; read c; printf 'c:%s\n' "$c"; read d`),
		Env:  os.Environ(),
	})
	_, _ = s.Write([]byte("go\r"))
	deadline := time.Now().Add(10 * time.Second)
	for s.Emulator().Err() == nil {
		if time.Now().After(deadline) {
			t.Fatal("the emulator never broke on the x/vt#974 sequence")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The broken emulator drops this answer, but the child must get to
	// print it: the PTY is still drained.
	_, _ = s.Write([]byte("lost\r"))
	time.Sleep(100 * time.Millisecond)
	s.Restart()
	if err := s.Emulator().Err(); err != nil {
		t.Fatalf("after Restart: %v", err)
	}
	_, _ = s.Write([]byte("seen\r"))
	waitScreen(t, s, "c:seen")
	if strings.Contains(screen(s.Emulator()), "b:lost") {
		t.Error("the restarted view shows output from while it was broken")
	}
}

// TestSessionConcurrency is for the race detector: the pump writes while
// the UI side reads, resizes and sends.
func TestSessionConcurrency(t *testing.T) {
	s := start(t, Config{
		Argv: sh(`i=0; while [ $i -lt 2000 ]; do printf '\033[3%dmline %d\033[m\n' $((i % 8)) $i; i=$((i+1)); done`),
		Env:  os.Environ(),
	})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-s.Done():
				return
			default:
			}
			s.Resize(40+i%40, 10+i%10)
			e := s.Emulator()
			_, rows := e.Size()
			for y := -1; y < rows; y++ {
				_ = e.Line(y)
			}
			_, _, _ = e.Cursor(), e.Modes(), e.ScrollbackLen()
			_, _ = s.Write([]byte("x"))
		}
	}()
	waitDone(t, s)
	wg.Wait()
	if err := s.Emulator().Err(); err != nil {
		t.Fatalf("emulator broke during a resize storm: %v", err)
	}
}

func TestSessionClose(t *testing.T) {
	s, err := Start(Config{Argv: []string{"sleep", "30"}, Env: os.Environ()})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	select {
	case <-s.Done():
	default:
		t.Fatal("Close returned before the child exited")
	}
	if _, err := s.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Errorf("Write after Close = %v, want os.ErrClosed", err)
	}
	s.Close() // twice is fine
}

func TestTryWriteNeverBlocks(t *testing.T) {
	// The child stops reading: its PTY fills, then the input queue.
	s := start(t, Config{Argv: sh("stty raw -echo; echo ready; exec sleep 60"), Env: os.Environ()})
	waitScreen(t, s, "ready")
	chunk := make([]byte, 4096)
	done := make(chan error, 1)
	go func() {
		for range 10000 {
			if err := s.TryWrite(chunk); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrInputFull) {
			t.Fatalf("TryWrite to a child that does not read = %v, want ErrInputFull", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("TryWrite blocked")
	}
	s.Close()
	if err := s.TryWrite([]byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Errorf("TryWrite after Close = %v, want os.ErrClosed", err)
	}
}

// TestForeground: the processes that run in the terminal's foreground,
// with argv, resolved executable and environment: the shell at its prompt,
// every process of the job it starts, the shell again after it, and
// nothing once the session is closed.
func TestForeground(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	claude := filepath.Join(dir, "claude") // a program named claude: this test binary, see TestMain
	if err := os.Symlink(self, claude); err != nil {
		t.Fatal(err)
	}
	exe, err := filepath.EvalSymlinks(self)
	if err != nil {
		t.Fatal(err)
	}
	s := start(t, Config{Argv: []string{"bash", "--norc", "--noprofile", "-i"}, Env: []string{"PATH=/usr/bin:/bin", "PS1=ready$ ", "HOME=" + dir}})
	waitScreen(t, s, "ready$")
	var fg []Proc
	wait := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if fg = s.Foreground(); ok() {
				return
			}
		}
		t.Fatalf("never saw %s: %+v", what, fg)
	}
	find := func(argv ...string) *Proc {
		for i := range fg {
			if slices.Equal(fg[i].Argv, argv) {
				return &fg[i]
			}
		}
		return nil
	}
	shell := func() bool { return len(fg) == 1 && filepath.Base(fg[0].Argv[0]) == "bash" }
	wait("the shell", shell)
	if _, err := s.Write([]byte("MARK=job " + claude + " 30 | cat\r")); err != nil {
		t.Fatal(err)
	}
	wait("the job", func() bool { return len(fg) == 2 && find(claude, "30") != nil && find("cat") != nil })
	if p := find(claude, "30"); p.Exe != exe || !slices.Contains(p.Env, "MARK=job") || slices.Contains(find("cat").Env, "MARK=job") {
		t.Errorf("claude's exe %q (want %q), env %q; cat's env %q", p.Exe, exe, p.Env, find("cat").Env)
	}
	if _, err := s.Write([]byte{3}); err != nil { // ctrl+c
		t.Fatal(err)
	}
	wait("the shell again", shell)
	s.Close()
	if fg := s.Foreground(); fg != nil {
		t.Errorf("a closed session's foreground: %+v", fg)
	}
}

func TestSize(t *testing.T) {
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer ptmx.Close()
	defer tty.Close()
	if err := pty.Setsize(ptmx, &pty.Winsize{Cols: 100, Rows: 30}); err != nil {
		t.Fatal(err)
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	for _, tc := range []struct {
		name       string
		f          *os.File
		cols, rows int
	}{
		{"a terminal", tty, 100, 30},
		{"not a terminal", null, 80, 24},
	} {
		if c, r := Size(tc.f); c != tc.cols || r != tc.rows {
			t.Errorf("%s: Size() = %dx%d, want %dx%d", tc.name, c, r, tc.cols, tc.rows)
		}
	}
}
