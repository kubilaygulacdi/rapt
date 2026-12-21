package term

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/envvar"
)

// Config is what a Session runs.
type Config struct {
	Argv []string
	Dir  string
	// Env is the child's environment. Start sets TERM and COLORTERM to
	// what the emulator speaks.
	Env        []string
	Cols, Rows int
}

// ptyChild is a child process on a pseudo-terminal: creack/pty on Unix
// (pty_unix.go), ConPTY on Windows (pty_windows.go). Session is the same on
// both; its tests drive a fake.
type ptyChild interface {
	io.Reader // the child's output, until the terminal is gone
	io.Writer // the child's input
	Resize(cols, rows int) error
	// Wait blocks until the child exits and returns how: nil for status 0.
	// Session calls it once.
	Wait() error
	// Hangup closes the terminal, which asks the child to stop.
	Hangup()
	// Kill stops the child now: on Windows with all it started.
	Kill()
	// Close releases what is left once the child has exited: on Windows it
	// ends the processes the child left behind.
	Close()
}

// hangupGrace is how long Close waits after the hangup before it kills.
var hangupGrace = 2 * time.Second

// Session is a child process on a PTY whose output feeds an Emulator.
type Session struct {
	p       ptyChild
	in      chan []byte
	updates chan struct{}
	done    chan struct{} // closed when the child has exited
	closed  chan struct{} // closed by Close
	once    sync.Once

	mu         sync.Mutex
	emu        Emulator
	cols, rows int
	exit       error
}

// Start runs c.Argv on a new PTY of c.Cols × c.Rows (80 × 24 if unset).
func Start(c Config) (*Session, error) {
	if len(c.Argv) == 0 {
		return nil, errors.New("no command to run")
	}
	if c.Cols < 1 || c.Rows < 1 {
		c.Cols, c.Rows = 80, 24
	}
	env := envvar.Host.Set(envvar.Host.Set(c.Env, "TERM", "xterm-256color"), "COLORTERM", "truecolor")
	p, err := startPTY(c.Argv, c.Dir, env, c.Cols, c.Rows)
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", c.Argv[0], err)
	}
	return newSession(p, c.Cols, c.Rows), nil
}

func newSession(p ptyChild, cols, rows int) *Session {
	s := &Session{
		p: p, cols: cols, rows: rows,
		in:      make(chan []byte, 256),
		updates: make(chan struct{}, 1),
		done:    make(chan struct{}),
		closed:  make(chan struct{}),
	}
	s.emu = NewVT(cols, rows, s)
	go s.readLoop()
	go s.writeLoop()
	go func() {
		err := p.Wait()
		s.mu.Lock()
		s.exit = err
		s.mu.Unlock()
		close(s.done)
	}()
	return s
}

// readLoop pumps the child's output into the emulator until the PTY closes.
// It keeps reading after an emulator panic, so the child never blocks on a
// full PTY.
func (s *Session) readLoop() {
	buf := make([]byte, 64<<10)
	for {
		n, err := s.p.Read(buf)
		if n > 0 {
			_, _ = s.Emulator().Write(buf[:n])
			select {
			case s.updates <- struct{}{}:
			default:
			}
		}
		if err != nil {
			return
		}
	}
}

// writeLoop writes queued input to the child, so a child that is slow to
// read its input never blocks the UI or the emulator.
func (s *Session) writeLoop() {
	for {
		select {
		case p := <-s.in:
			_, _ = s.p.Write(p) // after the child exits there is no one to tell
		case <-s.closed:
			return
		}
	}
}

// Write queues p as input for the child. The emulator's replies come
// through here too, in order with the keys.
func (s *Session) Write(p []byte) (int, error) {
	select {
	case <-s.closed:
		return 0, os.ErrClosed
	default:
	}
	select {
	case s.in <- bytes.Clone(p):
		return len(p), nil
	case <-s.closed:
		return 0, os.ErrClosed
	}
}

// ErrInputFull is TryWrite's error when the child has stopped reading its
// input and the queue is full: the input was dropped.
var ErrInputFull = errors.New("input dropped: the command is not reading its input")

// TryWrite queues p like Write but never blocks, so a UI can call it: when
// the queue is full it drops p and returns ErrInputFull.
func (s *Session) TryWrite(p []byte) error {
	select {
	case <-s.closed:
		return os.ErrClosed
	default:
	}
	select {
	case s.in <- bytes.Clone(p):
		return nil
	default:
		return ErrInputFull
	}
}

// Emulator returns the session's current emulator.
func (s *Session) Emulator() Emulator {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.emu
}

// Resize resizes the emulator, then the PTY, which signals the child.
func (s *Session) Resize(cols, rows int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cols < 1 || rows < 1 || cols == s.cols && rows == s.rows {
		return
	}
	s.cols, s.rows = cols, rows
	s.emu.Resize(cols, rows)
	_ = s.p.Resize(cols, rows)
}

// Restart replaces the emulator with a fresh one, e.g. after it panicked,
// and makes the child redraw. The child keeps running.
func (s *Session) Restart() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.emu.Close()
	s.emu = NewVT(s.cols, s.rows, s)
	// The same size again tells the child nothing: wiggle the height.
	_ = s.p.Resize(s.cols, s.rows+1)
	_ = s.p.Resize(s.cols, s.rows)
}

// Updates receives after new output reached the emulator. Updates coalesce.
func (s *Session) Updates() <-chan struct{} { return s.updates }

// Done is closed when the child has exited; Exit then reports how.
func (s *Session) Done() <-chan struct{} { return s.done }

// Exit is the child's exit error (nil for status 0), once Done is closed.
func (s *Session) Exit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exit
}

// Proc is a process in a terminal's foreground job.
type Proc struct {
	Argv []string // as the process shows it now: a program may rewrite it; nil if unreadable
	Exe  string   // its executable, symlinks resolved; "" if unknown
	Env  []string // the environment it started with; nil if unreadable
	// PID is set everywhere. Parent (its parent's PID) and Started (when it
	// was created) are set on Windows only, which can't read another
	// process's environment: there a process is told by who started it.
	// Zero elsewhere (Created tells when a process was created).
	PID, Parent int
	Started     time.Time
}

// Close stops the input, hangs up the PTY and stops the child: on Unix
// SIGHUP, then SIGKILL after two seconds; on Windows the pseudo-console's
// close, then the end of the pane's job, which takes all the child started.
// The read loop keeps draining meanwhile: a pseudo-console may not close
// before its last output is read.
func (s *Session) Close() {
	s.once.Do(func() {
		close(s.closed)
		s.p.Hangup()
		select {
		case <-s.done:
		case <-time.After(hangupGrace):
			s.p.Kill()
			<-s.done
		}
		s.p.Close()
		_ = s.Emulator().Close()
	})
}
