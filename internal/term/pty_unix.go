//go:build unix

package term

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/creack/pty"
)

// unixPTY is a child process on a Unix PTY.
type unixPTY struct {
	cmd  *exec.Cmd
	ptmx *os.File
}

func startPTY(argv []string, dir string, env []string, cols, rows int) (ptyChild, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	ptmx, err := pty.StartWithSize(cmd, winsize(cols, rows))
	if err != nil {
		return nil, err
	}
	return &unixPTY{cmd: cmd, ptmx: ptmx}, nil
}

func winsize(cols, rows int) *pty.Winsize {
	return &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)} //nolint:gosec // sizes come from a terminal
}

func (p *unixPTY) Read(b []byte) (int, error)  { return p.ptmx.Read(b) }
func (p *unixPTY) Write(b []byte) (int, error) { return p.ptmx.Write(b) }
func (p *unixPTY) Resize(cols, rows int) error { return pty.Setsize(p.ptmx, winsize(cols, rows)) }
func (p *unixPTY) Wait() error                 { return p.cmd.Wait() }
func (p *unixPTY) Kill()                       { _ = p.cmd.Process.Kill() }
func (p *unixPTY) Close()                      {}

// Hangup closes the PTY and sends the child SIGHUP.
func (p *unixPTY) Hangup() {
	_ = p.ptmx.Close()
	_ = p.cmd.Process.Signal(syscall.SIGHUP)
}

// Size is the size of the terminal f is on, 80 × 24 if unknown.
func Size(f *os.File) (cols, rows int) {
	rows, cols, err := pty.Getsize(f)
	if err != nil {
		return 80, 24
	}
	return cols, rows
}
