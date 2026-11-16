package term

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/creack/pty"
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

// Session is a child process on a PTY whose output feeds an Emulator.
type Session struct {
	cmd     *exec.Cmd
	ptmx    *os.File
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
	cmd := exec.Command(c.Argv[0], c.Argv[1:]...)
	cmd.Dir = c.Dir
	for _, kv := range c.Env {
		if !strings.HasPrefix(kv, "TERM=") && !strings.HasPrefix(kv, "COLORTERM=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "TERM=xterm-256color", "COLORTERM=truecolor")
	ptmx, err := pty.StartWithSize(cmd, winsize(c.Cols, c.Rows))
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", c.Argv[0], err)
	}
	s := &Session{
		cmd: cmd, ptmx: ptmx, cols: c.Cols, rows: c.Rows,
		in:      make(chan []byte, 256),
		updates: make(chan struct{}, 1),
		done:    make(chan struct{}),
		closed:  make(chan struct{}),
	}
	s.emu = NewVT(c.Cols, c.Rows, s)
	go s.readLoop()
	go s.writeLoop()
	go func() {
		err := cmd.Wait()
		s.mu.Lock()
		s.exit = err
		s.mu.Unlock()
		close(s.done)
	}()
	return s, nil
}

func winsize(cols, rows int) *pty.Winsize {
	return &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)} //nolint:gosec // sizes come from a terminal
}

// readLoop pumps the child's output into the emulator until the PTY closes.
// It keeps reading after an emulator panic, so the child never blocks on a
// full PTY.
func (s *Session) readLoop() {
	buf := make([]byte, 64<<10)
	for {
		n, err := s.ptmx.Read(buf)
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
			_, _ = s.ptmx.Write(p) // after the child exits there is no one to tell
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
	_ = pty.Setsize(s.ptmx, winsize(cols, rows))
}

// Restart replaces the emulator with a fresh one, e.g. after it panicked,
// and makes the child redraw. The child keeps running.
func (s *Session) Restart() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.emu.Close()
	s.emu = NewVT(s.cols, s.rows, s)
	// The same size again sends no SIGWINCH: wiggle the height.
	_ = pty.Setsize(s.ptmx, winsize(s.cols, s.rows+1))
	_ = pty.Setsize(s.ptmx, winsize(s.cols, s.rows))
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
	Argv []string // as the process shows it now: a program may rewrite it
	Exe  string   // its executable, symlinks resolved; "" if unknown
	Env  []string // the environment it started with; nil if unreadable
}

// Foreground is each process in the foreground process group of the
// session's terminal: the job the person runs there now, or the shell
// itself while it waits at its prompt. nil once the session is closed or
// when the system can't tell. It reads the process table, so call it off
// the UI goroutine.
func (s *Session) Foreground() []Proc {
	rc, err := s.ptmx.SyscallConn() // not Fd, which makes the PTY blocking
	if err != nil {
		return nil
	}
	var pgid int32
	if rc.Control(func(fd uintptr) {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCGPGRP, uintptr(unsafe.Pointer(&pgid))); e != 0 {
			pgid = 0
		}
	}) != nil || pgid <= 0 {
		return nil
	}
	var out []Proc
	for _, pid := range members(int(pgid)) {
		if p := proc(pid); len(p.Argv) > 0 {
			out = append(out, p)
		}
	}
	return out
}

// Close hangs up the PTY and stops the child: SIGHUP, then SIGKILL after
// two seconds.
func (s *Session) Close() {
	s.once.Do(func() {
		close(s.closed)
		_ = s.ptmx.Close()
		_ = s.cmd.Process.Signal(syscall.SIGHUP)
		select {
		case <-s.done:
		case <-time.After(2 * time.Second):
			_ = s.cmd.Process.Kill()
			<-s.done
		}
		_ = s.Emulator().Close()
	})
}
