//go:build unix

package identity

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestLoadRefusesFIFO(t *testing.T) {
	dir := newDir(t)
	mustCreate(t, dir)
	for _, name := range []string{keyFile, infoFile} {
		path := filepath.Join(dir, name)
		data := readFile(t, path)
		os.Remove(path)
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := Load(dir); done <- err }()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "not a regular file") {
				t.Errorf("%s as a FIFO: Load() error %v, want a refusal", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s as a FIFO: Load() hung", name)
		}
		os.Remove(path)
		writeFile(t, path, data)
	}
}
