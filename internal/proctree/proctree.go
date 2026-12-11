// Package proctree starts a command so that stopping it stops what it
// started too, such as the rg a claude runs or the ssh a git runs. On Linux
// and macOS a command may get a process group of its own, which signals
// reach as a whole. Windows has no process groups and no SIGTERM: there
// every command goes into a job object of its own, and ending the job, or
// rapt exiting, ends the whole tree (docs/design.md §2.2, §3.2).
package proctree

import (
	"os/exec"
	"time"
)

// Options say how cancelling a command's context stops it.
type Options struct {
	// Group gives the command a process group of its own on Linux and
	// macOS, which SIGTERM and SIGKILL then go to. Without it the command
	// alone gets SIGTERM, and stays in the terminal's group, where ssh can
	// still ask for a passphrase. Windows always uses a job.
	Group bool
	// Grace is how long a cancelled command gets to stop on its own: after
	// SIGTERM on Linux and macOS, before it is killed. Windows has no
	// signal that asks a process to stop (Ctrl+C reaches it through the
	// console, not from rapt), so there the job is ended after Grace.
	Grace time.Duration
}

// stop is how an OS stops a tree: term asks it to, at once (nil where
// there is no way to ask); kill ends it (nil where exec's own kill of the
// command is all there is).
type stop struct {
	term func() error
	kill func()
}

// arm makes cancelling cmd's context call s.term at once and s.kill after
// grace. exec kills cmd itself after grace too (WaitDelay), and then stops
// waiting for output a process cmd left behind still holds open.
func arm(cmd *exec.Cmd, s stop, grace time.Duration) {
	cmd.Cancel = func() error {
		if s.kill != nil {
			time.AfterFunc(grace, s.kill)
		}
		if s.term == nil {
			return nil
		}
		return s.term()
	}
	cmd.WaitDelay = grace
}
