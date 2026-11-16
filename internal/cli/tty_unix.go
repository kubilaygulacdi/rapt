//go:build unix

package cli

import (
	"io"
	"os"
	"syscall"
	"unsafe"
)

// width is the terminal's width in columns (TIOCGWINSZ), 80 if unknown.
func width(term io.Writer) int {
	var ws struct{ Row, Col, X, Y uint16 }
	if f, ok := term.(*os.File); ok {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws))); e == 0 && ws.Col > 0 {
			return int(ws.Col)
		}
	}
	return 80
}
