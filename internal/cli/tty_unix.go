//go:build unix

package cli

import (
	"context"
	"io"
	"os/exec"
	"syscall"
	"unsafe"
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
