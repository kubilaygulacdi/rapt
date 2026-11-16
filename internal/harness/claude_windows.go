package harness

import "os/exec"

// killGroup makes cancelling cmd kill claude, then stop waiting for its
// output after waitDelay. Windows has no process groups, so what claude
// started is not stopped with it.
// TODO(windows): a job object, so nothing claude starts outlives the run.
func killGroup(cmd *exec.Cmd) {
	cmd.Cancel = func() error { return cmd.Process.Kill() }
	cmd.WaitDelay = waitDelay
}

// killLeft does nothing on Windows: there is no process group to kill.
func killLeft(*exec.Cmd) {}
