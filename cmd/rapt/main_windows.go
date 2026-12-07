package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/windows"
)

// isTerminal reports whether f is a console. A pipe, a file or NUL never
// counts.
// TODO(windows-security): Windows has no foreground job, so unlike Unix
// this doesn't check that this process is the one the console serves.
func isTerminal(f *os.File) bool {
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(f.Fd()), &mode) == nil
}

// openTTY opens this process's console for the approval gate.
func openTTY() (io.ReadWriteCloser, error) {
	return openConsole(os.Stdin, os.Stdout, os.Stderr)
}

// openConsole opens the console of a process with these standard files:
// its input, to read what is typed, and its screen, CONOUT$, to show the
// bytes. The input is stdin if stdin is the console, since Bubble Tea
// reads the console's key and resize events only from stdin, else CONIN$.
// One of the standard files must be the console: a process whose are all
// pipes, as when an agent's shell tool or Git Bash's own window (mintty)
// runs it, has a console no one sees.
//
// TODO(windows-security): Windows has no foreground job. Every process on
// this console, such as a coding agent in the same window, can read what is
// typed and type into it (WriteConsoleInput); a same-user process can
// AttachConsole and do the same; and a process can start rapt on a console
// it made (winpty, a pseudo console) and type the confirmation there. Unix
// refuses all three. Candidate: refuse when GetConsoleProcessList shows a
// Claude Code process on the console.
func openConsole(stdin, stdout, stderr *os.File) (io.ReadWriteCloser, error) {
	if !isTerminal(stdin) && !isTerminal(stdout) && !isTerminal(stderr) {
		return nil, errors.New("this process runs in no console window, its input and output are pipes (in Git Bash's own window, start it with winpty)")
	}
	c := &console{in: stdin}
	var err error
	if !isTerminal(stdin) {
		if c.in, err = os.OpenFile("CONIN$", os.O_RDWR, 0); err != nil {
			return nil, fmt.Errorf("open the console's input: %w", err)
		}
		c.ownIn = true
	}
	c.out, err = os.OpenFile("CONOUT$", os.O_RDWR, 0)
	// Line input with echo, as a shell leaves it, for typed lines; Bubble
	// Tea makes it raw for its one-key keys. Close restores the mode.
	h := windows.Handle(c.in.Fd())
	if err == nil {
		err = windows.GetConsoleMode(h, &c.mode)
	}
	if err == nil {
		err = windows.SetConsoleMode(h, c.mode|windows.ENABLE_LINE_INPUT|windows.ENABLE_ECHO_INPUT|windows.ENABLE_PROCESSED_INPUT)
	}
	if err != nil {
		if c.ownIn {
			c.in.Close()
		}
		if c.out != nil {
			c.out.Close()
		}
		return nil, fmt.Errorf("open the console: %w", err)
	}
	return c, nil
}

// console is a Windows console as one terminal: it reads its input and
// writes to its screen.
type console struct {
	in, out *os.File
	ownIn   bool // in is CONIN$, opened here, not stdin
	mode    uint32
}

func (c *console) Read(p []byte) (int, error)  { return c.in.Read(p) }
func (c *console) Write(p []byte) (int, error) { return c.out.Write(p) }

// Files are the console's input and screen, for the gate's flush of what
// was typed ahead, its width, $EDITOR and Bubble Tea.
func (c *console) Files() (in, out *os.File) { return c.in, c.out }

// Close restores the input mode, and closes what openConsole opened. Go's
// Close of CONIN$ waits for a read in progress, as Bubble Tea leaves one on
// a console input other than stdin when it quits, so it doesn't wait.
func (c *console) Close() error {
	err := windows.SetConsoleMode(windows.Handle(c.in.Fd()), c.mode)
	if c.ownIn {
		go c.in.Close()
	}
	return errors.Join(err, c.out.Close())
}
