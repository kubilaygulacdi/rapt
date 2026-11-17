package term

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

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

func TestStartErrors(t *testing.T) {
	if _, err := Start(Config{}); err == nil {
		t.Error("Start with no command succeeded")
	}
	if _, err := Start(Config{Argv: []string{"rapt-no-such-command"}, Env: os.Environ()}); err == nil {
		t.Error("Start of a missing command succeeded")
	}
}

// fakePTY is a child that records what Session does with it. The test
// writes the child's output to outW and sends its exit on exit.
type fakePTY struct {
	out          *io.PipeReader
	outW         *io.PipeWriter
	exit         chan error
	stopOnHangup bool // the child exits when it is hung up

	mu    sync.Mutex
	calls []string
	input []byte
}

var (
	errHungUp = errors.New("hung up")
	errKilled = errors.New("killed")
)

func newFake(stopOnHangup bool) *fakePTY {
	r, w := io.Pipe()
	return &fakePTY{out: r, outW: w, exit: make(chan error, 1), stopOnHangup: stopOnHangup}
}

func (f *fakePTY) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakePTY) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakePTY) Input() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return string(f.input)
}

func (f *fakePTY) exited(err error) {
	select {
	case f.exit <- err:
	default:
	}
}

func (f *fakePTY) Read(b []byte) (int, error) { return f.out.Read(b) }
func (f *fakePTY) Wait() error                { return <-f.exit }
func (f *fakePTY) Kill()                      { f.record("kill"); f.exited(errKilled) }
func (f *fakePTY) Close()                     { f.record("close"); _ = f.outW.Close() }

func (f *fakePTY) Write(b []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.input = append(f.input, b...)
	return len(b), nil
}

func (f *fakePTY) Resize(cols, rows int) error {
	f.record(fmt.Sprintf("resize %dx%d", cols, rows))
	return nil
}

func (f *fakePTY) Hangup() {
	f.record("hangup")
	if f.stopOnHangup {
		f.exited(errHungUp)
	}
}

// TestSessionPlumbing: output reaches the emulator, input reaches the
// child, and the child's exit reaches Exit once Done is closed.
func TestSessionPlumbing(t *testing.T) {
	f := newFake(true)
	s := newSession(f, 80, 24)
	t.Cleanup(s.Close)
	if _, err := f.outW.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	waitScreen(t, s, "hello")
	if _, err := s.Write([]byte("typed")); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); f.Input() != "typed"; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the child got %q, want %q", f.Input(), "typed")
		}
	}
	exit := errors.New("exit status 3")
	f.exited(exit)
	waitDone(t, s)
	if err := s.Exit(); err != exit {
		t.Errorf("Exit() = %v, want %v", err, exit)
	}
}

// TestSessionCloseOrder: Close stops the input, hangs up, kills only a
// child that outlives the grace, and releases the rest last.
func TestSessionCloseOrder(t *testing.T) {
	defer func(g time.Duration) { hangupGrace = g }(hangupGrace)
	hangupGrace = 20 * time.Millisecond
	for _, tc := range []struct {
		name         string
		stopOnHangup bool
		calls        []string
		exit         error
	}{
		{"stops on hangup", true, []string{"hangup", "close"}, errHungUp},
		{"ignores hangup", false, []string{"hangup", "kill", "close"}, errKilled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(tc.stopOnHangup)
			s := newSession(f, 80, 24)
			closed := make(chan struct{})
			go func() { s.Close(); close(closed) }()
			select {
			case <-closed:
			case <-time.After(10 * time.Second):
				t.Fatal("Close never returned")
			}
			if got := f.Calls(); !slices.Equal(got, tc.calls) {
				t.Errorf("calls %q, want %q", got, tc.calls)
			}
			select {
			case <-s.Done():
			default:
				t.Error("Close returned before the child exited")
			}
			if err := s.Exit(); err != tc.exit {
				t.Errorf("Exit() = %v, want %v", err, tc.exit)
			}
			if _, err := s.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
				t.Errorf("Write after Close = %v, want os.ErrClosed", err)
			}
			s.Close() // twice is fine
			if got := f.Calls(); len(got) != len(tc.calls) {
				t.Errorf("a second Close called %q", got[len(tc.calls):])
			}
		})
	}
}

// TestSessionResizePlumbing: Resize resizes the emulator and the PTY, only
// on a real change; Restart wiggles the PTY's height so the child redraws.
func TestSessionResizePlumbing(t *testing.T) {
	f := newFake(true)
	s := newSession(f, 80, 24)
	t.Cleanup(s.Close)
	for _, st := range []struct {
		do    func()
		calls []string
		cols  int
		rows  int
	}{
		{func() { s.Resize(100, 30) }, []string{"resize 100x30"}, 100, 30},
		{func() { s.Resize(100, 30) }, nil, 100, 30},
		{func() { s.Resize(0, 30) }, nil, 100, 30},
		{func() { s.Resize(100, -1) }, nil, 100, 30},
		{s.Restart, []string{"resize 100x31", "resize 100x30"}, 100, 30},
	} {
		before := len(f.Calls())
		st.do()
		if got := f.Calls()[before:]; !slices.Equal(got, st.calls) {
			t.Errorf("calls %q, want %q", got, st.calls)
		}
		if c, r := s.Emulator().Size(); c != st.cols || r != st.rows {
			t.Errorf("emulator is %dx%d, want %dx%d", c, r, st.cols, st.rows)
		}
	}
}
