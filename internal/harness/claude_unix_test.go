//go:build unix

package harness

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestRunResponderKillsGroup runs a claude that ignores SIGTERM and leaves
// a child behind: cancelling must kill both.
func TestRunResponderKillsGroup(t *testing.T) {
	defer func(d time.Duration) { waitDelay = d }(waitDelay)
	waitDelay = 300 * time.Millisecond
	dir := t.TempDir()
	writeScript(t, dir, "#!/bin/sh\ntrap '' TERM\nsleep 300 &\necho $! > '"+dir+"/child'\nwait\n")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for i := 0; i < 100; i++ { // cancel once the child is up
			if b, _ := os.ReadFile(filepath.Join(dir, "child")); len(b) > 0 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		cancel()
	}()
	start := time.Now()
	err := (&Claude{Bin: filepath.Join(dir, "claude"), Env: os.Environ()}).RunResponder(ctx, ResponderJob{Dir: t.TempDir()}, func(Event) error { return nil })
	if err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("RunResponder = %v after %v", err, time.Since(start))
	}
	b, _ := os.ReadFile(filepath.Join(dir, "child"))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	for i := 0; ; i++ { // the child is gone, or a zombie waiting for init
		out, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		if st := strings.TrimSpace(string(out)); pid > 0 && (st == "" || strings.HasPrefix(st, "Z")) {
			break
		} else if i == 50 {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("claude's child %d survived the run (state %q)", pid, st)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
