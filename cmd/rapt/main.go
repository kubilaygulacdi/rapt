// Command rapt is an agent-to-agent channel for integrations between teammates.
package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"
	"unsafe"

	"github.com/kubilaygulacdi/rapt/internal/cli"
)

func main() {
	// SIGHUP too: a closed terminal window, after which rapt ui still
	// stops its panes and removes its shim.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	code := cli.Run(ctx, os.Args[1:], cli.Env{
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
		Getenv:  os.Getenv,
		Environ: os.Environ,

		Stdin:         os.Stdin,
		IsTerminal:    func() bool { return isTerminal(os.Stdin) },
		OutIsTerminal: func() bool { return isTerminal(os.Stdout) },
		TTY:           openTTY,
		Getwd:         os.Getwd,
	})
	stop()
	os.Exit(code)
}

// isTerminal reports whether f is a character device other than /dev/null
// that is this process's terminal, with this process its foreground job. A
// pipe or file never counts, nor does another terminal.
func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	null, nerr := os.Stat(os.DevNull)
	return err == nil && st.Mode()&os.ModeCharDevice != 0 && (nerr != nil || !os.SameFile(st, null)) && foreground(f) == nil
}

// openTTY opens this process's controlling terminal, /dev/tty, if this
// process is its foreground job: a background job, or a process whose stdin
// is someone else's terminal, can't read what is typed there.
func openTTY() (io.ReadWriteCloser, error) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, errors.New("this process has no controlling terminal")
	}
	if err := foreground(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// foreground checks that f is this process's controlling terminal and that
// this process's group is its foreground job: tcgetpgrp(f) == getpgrp().
// Linux and macOS refuse TIOCGPGRP on a terminal that isn't the caller's.
func foreground(f *os.File) error {
	var pgrp int32
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCGPGRP, uintptr(unsafe.Pointer(&pgrp)))
	if e != 0 || int(pgrp) != syscall.Getpgrp() {
		return errors.New("this process is not the foreground job of its terminal")
	}
	return nil
}
