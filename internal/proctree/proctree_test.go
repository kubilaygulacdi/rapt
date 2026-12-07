package proctree

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/testhome"
)

// TestMain lets the test binary stand in for the commands the tests start:
// with PROCTREE_TEST=sleep it sleeps; with spawn it starts a sleeping child
// of its own, writes the child's PID to $PROCTREE_PID, then sleeps, or
// exits at once with PROCTREE_EXIT set.
func TestMain(m *testing.M) {
	switch os.Getenv("PROCTREE_TEST") {
	case "sleep":
		time.Sleep(2 * time.Minute)
		os.Exit(0)
	case "spawn":
		child := helper(context.Background(), "sleep")
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		if err := os.WriteFile(os.Getenv("PROCTREE_PID"), []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			os.Exit(4)
		}
		if os.Getenv("PROCTREE_EXIT") == "" {
			time.Sleep(2 * time.Minute)
		}
		os.Exit(0)
	}
	os.Exit(testhome.Run(m)) // never the real home
}

// helper is the test binary run as mode, with env added.
func helper(ctx context.Context, mode string, env ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0])
	cmd.Env = append(append(os.Environ(), "PROCTREE_TEST="+mode), env...)
	return cmd
}

// TestArm checks when a cancelled command is asked to stop and when it is
// killed, for each OS's way to stop it: SIGTERM at once on Linux and macOS
// (term), nothing to ask with on Windows, where the job is ended after the
// grace (kill only).
func TestArm(t *testing.T) {
	const grace = 300 * time.Millisecond
	for _, tt := range []struct {
		name string
		term bool
	}{{"linux and macOS", true}, {"windows", false}} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cmd := helper(ctx, "sleep")
			var start time.Time
			termed, killed := make(chan time.Duration, 1), make(chan time.Duration, 1)
			s := stop{kill: func() { killed <- time.Since(start); cmd.Process.Kill() }}
			if tt.term {
				s.term = func() error { termed <- time.Since(start); return nil } // a command that ignores SIGTERM
			}
			arm(cmd, s, grace)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			start = time.Now()
			cancel()
			if err := cmd.Wait(); err == nil {
				t.Error("Wait = nil for a killed command")
			}
			if took := time.Since(start); took < grace || took > grace+5*time.Second {
				t.Errorf("Wait returned after %v, want just after the grace %v", took, grace)
			}
			select {
			case d := <-killed:
				if d < grace {
					t.Errorf("killed after %v, before the grace %v", d, grace)
				}
			case <-time.After(5 * time.Second): // exec's own kill may come first
				t.Error("kill was not called")
			}
			select {
			case d := <-termed:
				if !tt.term || d >= grace {
					t.Errorf("asked to stop after %v; want at once, and only where the OS can ask", d)
				}
			default:
				if tt.term {
					t.Error("not asked to stop")
				}
			}
		})
	}
}
