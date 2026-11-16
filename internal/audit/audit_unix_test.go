//go:build unix

package audit

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestRefusesUnsafeFiles(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, path string)
		want  string // in Append's error, and Read's if read is set
		read  bool
	}{
		{"symlinked log", func(t *testing.T, path string) {
			real := filepath.Join(filepath.Dir(path), "real.jsonl")
			fill(t, New(real), 1)
			if err := os.Symlink(real, path); err != nil {
				t.Fatal(err)
			}
		}, syscall.ELOOP.Error(), true},
		{"FIFO", func(t *testing.T, path string) {
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
		}, "not a regular file", true},
		{"log others can read", func(t *testing.T, path string) {
			write(t, path, nil)
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
		}, "too open", false},
		{"directory others can write", func(t *testing.T, path string) {
			write(t, path, nil)
			if err := os.Chmod(filepath.Dir(path), 0o777); err != nil {
				t.Fatal(err)
			}
		}, "too open", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, path := newLog(t)
			if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			tt.setup(t, path)
			if _, err := l.Append(Entry{Event: DraftCreated}); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Append: %v, want an error with %q", err, tt.want)
			}
			if _, err := l.Read(); tt.read && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("Read: %v, want an error with %q", err, tt.want)
			}
		})
	}
}
