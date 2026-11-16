package safefs

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestLock takes a lock on one open of a file and tries another on a second
// open: a refusal with LockNB is syscall.EWOULDBLOCK, and closing an open
// releases its lock.
func TestLock(t *testing.T) {
	tests := []struct {
		name       string
		held, take int
		blocked    bool
	}{
		{"shared, then shared", LockSh, LockSh, false},
		{"shared, then exclusive", LockSh, LockEx, true},
		{"exclusive, then shared", LockEx, LockSh, true},
		{"exclusive, then exclusive", LockEx, LockEx, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "lock")
			open := func() *os.File {
				f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { f.Close() })
				return f
			}
			held := open()
			if err := Lock(held, tt.held); err != nil {
				t.Fatalf("Lock: %v", err)
			}
			second := open()
			err := Lock(second, tt.take|LockNB)
			if tt.blocked && !errors.Is(err, syscall.EWOULDBLOCK) || !tt.blocked && err != nil {
				t.Errorf("second Lock = %v, want blocked %v", err, tt.blocked)
			}
			held.Close()
			second.Close()
			if err := Lock(open(), LockEx|LockNB); err != nil {
				t.Errorf("Lock after the holder closed = %v, want nil", err)
			}
		})
	}
}
