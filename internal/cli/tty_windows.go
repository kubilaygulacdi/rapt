package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"golang.org/x/sys/windows"
)

// defaultEditor is the editor without $EDITOR.
const defaultEditor = "notepad"

// program runs prog, the value of $EDITOR or $PAGER, with no shell: split
// by Windows command-line rules (quote a path with spaces), with file as
// its last argument if set.
func program(ctx context.Context, prog string, file ...string) (*exec.Cmd, error) {
	argv, err := windows.DecomposeCommandLine(strings.TrimSpace(prog))
	if err == nil && len(argv) == 0 {
		err = errors.New("it is empty")
	}
	if err != nil {
		return nil, fmt.Errorf("split the command %q: %w", prog, err)
	}
	return exec.CommandContext(ctx, argv[0], append(argv[1:], file...)...), nil
}

// flushInput discards the console's pending input.
func flushInput(fd uintptr) error {
	return windows.FlushConsoleInputBuffer(windows.Handle(fd))
}

// width is the console window's width in columns, 80 if unknown.
func width(term io.Writer) int {
	var info windows.ConsoleScreenBufferInfo
	if _, f := ttyFiles(term); f != nil && windows.GetConsoleScreenBufferInfo(windows.Handle(f.Fd()), &info) == nil {
		if w := int(info.Window.Right-info.Window.Left) + 1; w > 0 {
			return w
		}
	}
	return 80
}

// fallbackEditors are the editors the inbox's Edit looks for, in order,
// without $VISUAL and $EDITOR.
var fallbackEditors = []string{"notepad"}
