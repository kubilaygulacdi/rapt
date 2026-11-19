//go:build unix

package term

import (
	"syscall"
	"time"
	"unsafe"
)

// Created is, on Windows only, when process pid was created: Unix tells
// an orphan by its new parent instead. Here ok is always false.
func Created(pid int) (t time.Time, ok bool) { return time.Time{}, false }

// Foreground is each process in the foreground process group of the
// session's terminal: the job the person runs there now, or the shell
// itself while it waits at its prompt. nil once the session is closed or
// when the system can't tell. It reads the process table, so call it off
// the UI goroutine.
func (s *Session) Foreground() []Proc {
	u, ok := s.p.(*unixPTY)
	if !ok {
		return nil
	}
	rc, err := u.ptmx.SyscallConn() // not Fd, which makes the PTY blocking
	if err != nil {
		return nil
	}
	var pgid int32
	if rc.Control(func(fd uintptr) {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCGPGRP, uintptr(unsafe.Pointer(&pgid))); e != 0 {
			pgid = 0
		}
	}) != nil || pgid <= 0 {
		return nil
	}
	var out []Proc
	for _, pid := range members(int(pgid)) {
		if p := proc(pid); len(p.Argv) > 0 {
			out = append(out, p)
		}
	}
	return out
}
