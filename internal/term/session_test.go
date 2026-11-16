package term

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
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
	os.Exit(m.Run())
}

// crash is x/vt#974: a scroll region past the bottom of the screen, then a
// reverse index at its top, panics inside the emulator.
const crash = "\x1b[1;29r\x1b[H\x1bM"

func start(t *testing.T, c Config) *Session {
	t.Helper()
	s, err := Start(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func sh(script string) []string { return []string{"sh", "-c", script} }

// screen is the emulator's screen as text, rows right-trimmed.
func screen(e Emulator) string {
	_, rows := e.Size()
	var lines []string
	for y := range rows {
		var b strings.Builder
		for _, c := range e.Line(y) {
			if c.Width > 0 {
				b.WriteString(c.Content)
			}
		}
		lines = append(lines, strings.TrimRight(b.String(), " "))
	}
	return strings.Join(lines, "\n")
}

func waitScreen(t *testing.T, s *Session, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(screen(s.Emulator()), want) {
		if time.Now().After(deadline) {
			t.Fatalf("screen never showed %q:\n%s", want, screen(s.Emulator()))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitDone(t *testing.T, s *Session) {
	t.Helper()
	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the child never exited")
	}
}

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

func TestEmulatorPanicIsContained(t *testing.T) {
	e := NewVT(80, 24, io.Discard)
	defer e.Close()
	if _, err := e.Write([]byte(crash)); err != nil {
		t.Fatal(err)
	}
	if e.Err() == nil {
		t.Fatal("x/vt#974 no longer panics: drop the crash sequence from this test and the PR notes")
	}
	_, _ = e.Write([]byte("more"))
	if l := e.Line(0); l != nil {
		t.Errorf("a broken emulator returned a line: %v", l)
	}
	if c, r := e.Size(); c != 80 || r != 24 {
		t.Errorf("Size() = %d,%d after a panic", c, r)
	}
}

func TestScrollback(t *testing.T) {
	e := NewVT(10, 3, io.Discard)
	defer e.Close()
	_, _ = e.Write([]byte("1\r\n2\r\n3\r\n4\r\n5"))
	if got := screen(e); got != "3\n4\n5" {
		t.Errorf("screen %q", got)
	}
	if n := e.ScrollbackLen(); n != 2 {
		t.Fatalf("ScrollbackLen() = %d, want 2", n)
	}
	for y, want := range map[int]string{-1: "2", -2: "1"} {
		if l := e.Line(y); len(l) == 0 || l[0].Content != want {
			t.Errorf("Line(%d) = %v, want %q first", y, l, want)
		}
	}
	if l := e.Line(-3); l != nil {
		t.Errorf("Line(-3) = %v past the scrollback", l)
	}
	_, _ = e.Write([]byte("\x1b[?1049h"))
	if n := e.ScrollbackLen(); n != 0 {
		t.Errorf("ScrollbackLen() = %d on the alt screen", n)
	}
}

func TestModes(t *testing.T) {
	e := NewVT(10, 3, io.Discard)
	defer e.Close()
	steps := []struct {
		data string
		want Modes
	}{
		{"", Modes{}},
		{"\x1b[?1h\x1b[?2004h\x1b[?1000h\x1b[?1002h\x1b[?1006h", Modes{AppCursorKeys: true, BracketedPaste: true, Mouse: MouseButton, MouseSGR: true}},
		{"\x1b[?1003h\x1b[?1049h", Modes{AltScreen: true, AppCursorKeys: true, BracketedPaste: true, Mouse: MouseAny, MouseSGR: true}},
		{"\x1b[?1003l\x1b[?1002l", Modes{AltScreen: true, AppCursorKeys: true, BracketedPaste: true, Mouse: MouseNormal, MouseSGR: true}},
		{"\x1bc", Modes{}}, // RIS
		{"\x1b[?9h", Modes{Mouse: MouseX10}},
	}
	for i, st := range steps {
		_, _ = e.Write([]byte(st.data))
		if got := e.Modes(); got != st.want {
			t.Errorf("step %d: Modes() = %+v, want %+v", i, got, st.want)
		}
	}
	_, _ = e.Write([]byte("\x1b[2;3H\x1b[?25l"))
	if got := e.Cursor(); got != (Cursor{X: 2, Y: 1}) {
		t.Errorf("Cursor() = %+v, want 2,1 hidden", got)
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

func TestStartErrors(t *testing.T) {
	if _, err := Start(Config{}); err == nil {
		t.Error("Start with no command succeeded")
	}
	if _, err := Start(Config{Argv: []string{"rapt-no-such-command"}, Env: os.Environ()}); err == nil {
		t.Error("Start of a missing command succeeded")
	}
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
