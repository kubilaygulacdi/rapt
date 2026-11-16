package main

import (
	"fmt"
	"os"
	"syscall"
	"testing"
	"unsafe"
)

// TestForeignTerminal (review of PR #10): an agent can open the person's own
// terminal (/dev/pts/N is theirs, mode 620) as the stdin of a background
// approve, which would then read the line typed for the person's own
// approve. A terminal counts only if it is this process's controlling
// terminal with this process its foreground job; here it is a fresh pts this
// process doesn't control.
func TestForeignTerminal(t *testing.T) {
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip(err)
	}
	defer ptmx.Close()
	var n, unlock uint32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, ptmx.Fd(), syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); e != 0 {
		t.Skip(e)
	}
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, ptmx.Fd(), syscall.TIOCGPTN, uintptr(unsafe.Pointer(&n))); e != 0 {
		t.Skip(e)
	}
	pts, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip(err)
	}
	defer pts.Close()
	if err := foreground(pts); err == nil || err.Error() != "this process is not the foreground job of its terminal" {
		t.Errorf("foreground(/dev/pts/%d) = %v, want the refusal", n, err)
	}
	if isTerminal(pts) {
		t.Errorf("isTerminal accepts /dev/pts/%d, a terminal this process is not the foreground job of", n)
	}
}
