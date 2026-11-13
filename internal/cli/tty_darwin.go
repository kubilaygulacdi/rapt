package cli

import (
	"syscall"
	"unsafe"
)

// flushInput discards the terminal's pending input, as tcflush(fd,
// TCIFLUSH) does: the TIOCFLUSH ioctl with FREAD.
func flushInput(fd uintptr) error {
	what := int32(1) // FREAD
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCFLUSH, uintptr(unsafe.Pointer(&what))); e != 0 {
		return e
	}
	return nil
}
