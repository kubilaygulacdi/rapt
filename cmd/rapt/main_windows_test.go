package main

import (
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// privateConsole gives the test process a console of its own, as in
// internal/cli's tests, and returns its CONIN$ and CONOUT$.
func privateConsole(t *testing.T) (in, out *os.File) {
	t.Helper()
	if !isTerminal(os.Stdout) {
		k := windows.NewLazySystemDLL("kernel32.dll")
		k.NewProc("FreeConsole").Call()
		if r, _, err := k.NewProc("AllocConsole").Call(); r == 0 {
			t.Fatal("make a console:", err)
		}
	}
	open := func(name string) *os.File {
		f, err := os.OpenFile(name, os.O_RDWR, 0)
		if err != nil {
			t.Fatal("open the console:", err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	return open("CONIN$"), open("CONOUT$")
}

// TestOpenConsole: the gate's console reads stdin if stdin is the console,
// else CONIN$; it writes to CONOUT$; it sets line input with echo, and
// Close restores the mode and leaves stdin open. A process whose standard
// files are all pipes has no console anyone sees, and is refused.
func TestOpenConsole(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if _, err := openConsole(r, w, w); err == nil || !strings.Contains(err.Error(), "winpty") {
		t.Fatalf("with pipes for stdin, stdout and stderr: %v", err)
	}
	conin, conout := privateConsole(t)
	h := windows.Handle(conin.Fd())
	for _, tt := range []struct {
		name          string
		stdin, stdout *os.File
		conin         bool
	}{
		{"stdin is the console", conin, w, false},
		{"stdout is the console", r, conout, true},
	} {
		var before, mode uint32
		if err := windows.SetConsoleMode(h, windows.ENABLE_PROCESSED_INPUT); err != nil {
			t.Fatal(err)
		}
		windows.GetConsoleMode(h, &before)
		tty, err := openConsole(tt.stdin, tt.stdout, w)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		in, out := tty.(*console).Files()
		windows.GetConsoleMode(h, &mode)
		if (in != conin) != tt.conin || !isTerminal(in) || !isTerminal(out) || out == tt.stdout {
			t.Errorf("%s: the console reads %s and writes %s", tt.name, in.Name(), out.Name())
		}
		if want := uint32(windows.ENABLE_LINE_INPUT | windows.ENABLE_ECHO_INPUT); mode&want != want {
			t.Errorf("%s: console mode %#x, without line input and echo", tt.name, mode)
		}
		if err := tty.Close(); err != nil {
			t.Error(err)
		}
		if windows.GetConsoleMode(h, &mode); mode != before || !isTerminal(conin) {
			t.Errorf("%s: after Close, the mode is %#x, want %#x, and stdin is open: %v", tt.name, mode, before, isTerminal(conin))
		}
	}
}
