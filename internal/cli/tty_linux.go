package cli

import (
	"runtime"
	"syscall"
)

// flushInput discards the terminal's pending input, as tcflush(fd,
// TCIFLUSH) does: the TCFLSH ioctl, whose number differs on mips and
// powerpc.
func flushInput(fd uintptr) error {
	req := uintptr(0x540b)
	switch runtime.GOARCH {
	case "mips", "mipsle", "mips64", "mips64le":
		req = 0x5407
	case "ppc64", "ppc64le":
		req = 0x2000741f
	}
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, syscall.TCIFLUSH); e != 0 {
		return e
	}
	return nil
}
