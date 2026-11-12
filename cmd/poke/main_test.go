package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestIsTerminal: /dev/null, a pipe, a file and a character device that is
// not this process's terminal (here /dev/zero) don't count as a terminal.
func TestIsTerminal(t *testing.T) {
	open := func(name string) *os.File {
		f, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	defer r.Close()
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]*os.File{os.DevNull: open(os.DevNull), "a pipe": r, "a file": open(file)} {
		if isTerminal(f) {
			t.Errorf("isTerminal(%s) = true", name)
		}
	}
	if isTerminal(open("/dev/zero")) {
		t.Error("isTerminal(/dev/zero) = true: a character device that is not this process's terminal counts")
	}
}
