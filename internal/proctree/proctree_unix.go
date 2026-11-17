//go:build unix

package proctree

import (
	"os/exec"
	"syscall"
)

// Tree is a started command and, with Options.Group, its process group.
type Tree struct {
	cmd   *exec.Cmd
	group bool
}

// Start starts cmd. With o.Group cmd gets a process group of its own, and
// cancelling cmd's context sends the group SIGTERM, then SIGKILL after
// o.Grace, so nothing cmd started outlives it, even if cmd ignores SIGTERM.
// Without, cmd alone gets SIGTERM, and exec kills it after o.Grace.
func Start(cmd *exec.Cmd, o Options) (*Tree, error) {
	s := stop{term: func() error { return cmd.Process.Signal(syscall.SIGTERM) }}
	if o.Group {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		s = stop{
			term: func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) },
			kill: func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) },
		}
	}
	arm(cmd, s, o.Grace)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &Tree{cmd: cmd, group: o.Group}, nil
}

// Close kills what is left of the tree's process group, after cmd's Wait:
// anything cmd left running. Without a group it does nothing.
func (t *Tree) Close() {
	if t.group {
		syscall.Kill(-t.cmd.Process.Pid, syscall.SIGKILL)
	}
}
