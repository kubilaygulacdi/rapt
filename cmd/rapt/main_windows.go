package main

import (
	"errors"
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

// openTTY would open this process's console for the approval gate.
func openTTY() (io.ReadWriteCloser, error) {
	return nil, errors.New("opening the controlling terminal is not supported on Windows yet")
}
