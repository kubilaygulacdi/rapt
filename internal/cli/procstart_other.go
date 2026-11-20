//go:build !linux && !darwin

package cli

// procStart is, where rapt can't tell when a process started, never known:
// the claude-gate experiment then has no gate.
func procStart(pid int) (string, bool) { return "", false }
