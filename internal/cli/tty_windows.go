package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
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

// runInstead runs exe with args on this console and waits for it: Windows
// can't put a program in a running one's place. Its exit code is this
// process's (exitWith); any other error says it did not start.
func runInstead(env Env, exe string, args []string) error {
	ints := make(chan os.Signal, 1) // Ctrl+C reaches it on the console, and must not end this process first
	signal.Notify(ints, os.Interrupt)
	defer signal.Stop(ints)
	cmd := exec.Command(exe, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.Env = env.Stdin, env.Stdout, env.Stderr, env.Environ()
	err := cmd.Run()
	if x, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitWith(x.ExitCode())
	}
	return err
}

// awaitLine reports whether ctx still runs. It waits for nothing: Ctrl+C
// ends a console's read of a line itself.
func awaitLine(ctx context.Context, _ io.Reader) bool { return ctx.Err() == nil }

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
