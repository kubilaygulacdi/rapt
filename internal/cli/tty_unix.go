//go:build unix

package cli

import (
	"context"
	"io"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// defaultEditor is the editor without $EDITOR: none, so --edit asks for it.
const defaultEditor = ""

// program runs prog, the value of $EDITOR or $PAGER, as a sh script, with
// file as "$1" if set.
func program(ctx context.Context, prog string, file ...string) (*exec.Cmd, error) {
	if len(file) > 0 {
		prog += ` "$1"`
	}
	return exec.CommandContext(ctx, "sh", append([]string{"-c", prog, "sh"}, file...)...), nil
}

// runInstead runs exe with args in this process's place: the same process,
// still its terminal's foreground job. It returns only an error.
func runInstead(env Env, exe string, args []string) error {
	return syscall.Exec(exe, append([]string{exe}, args...), env.Environ())
}

// awaitLine waits until a read of a line from term would not block, and
// reports false once ctx ends first: a read under way can't be taken back,
// and would take the keys meant for the next screen. select, since macOS's
// poll knows no /dev/tty.
func awaitLine(ctx context.Context, term io.Reader) bool {
	f, _ := ttyFiles(term)
	for f != nil && ctx.Err() == nil {
		var fds unix.FdSet
		fd := int(f.Fd())
		fds.Set(fd)
		n, err := unix.Select(fd+1, &fds, nil, nil, &unix.Timeval{Usec: 100_000})
		if n > 0 || err != nil && err != unix.EINTR {
			break
		}
	}
	return ctx.Err() == nil
}

// width is the terminal's width in columns (TIOCGWINSZ), 80 if unknown.
func width(term io.Writer) int {
	var ws struct{ Row, Col, X, Y uint16 }
	if _, f := ttyFiles(term); f != nil {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws))); e == 0 && ws.Col > 0 {
			return int(ws.Col)
		}
	}
	return 80
}

// fallbackEditors are the editors the inbox's Edit looks for, in order,
// without $VISUAL and $EDITOR.
var fallbackEditors = []string{"nano", "vi"}
