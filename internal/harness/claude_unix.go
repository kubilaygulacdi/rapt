//go:build unix

package harness

import (
	"os/exec"
	"syscall"
	"time"
)

// killGroup starts cmd in a process group of its own and makes cancelling
// it stop the whole group: SIGTERM, then SIGKILL after waitDelay. So nothing
// claude starts outlives the run, even if claude ignores SIGTERM.
func killGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		pgid := cmd.Process.Pid
		time.AfterFunc(waitDelay, func() { syscall.Kill(-pgid, syscall.SIGKILL) })
		return syscall.Kill(-pgid, syscall.SIGTERM)
	}
	cmd.WaitDelay = waitDelay
}

// killLeft kills what is left of cmd's process group.
func killLeft(cmd *exec.Cmd) {
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
