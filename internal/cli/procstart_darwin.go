package cli

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// procStart is when process pid started, as a string to compare: its
// kern.proc start time. A process that took a gone one's PID later has
// another. ok is false if pid is gone.
func procStart(pid int) (string, bool) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || kp.Proc.P_pid != int32(pid) {
		return "", false
	}
	t := kp.Proc.P_starttime
	return fmt.Sprintf("%d.%06d", t.Sec, t.Usec), true
}
