package cli

import (
	"io"
	"os"

	"golang.org/x/sys/windows"
)

// flushInput discards the console's pending input.
func flushInput(fd uintptr) error {
	return windows.FlushConsoleInputBuffer(windows.Handle(fd))
}

// width is the console window's width in columns, 80 if unknown.
func width(term io.Writer) int {
	var info windows.ConsoleScreenBufferInfo
	if f, ok := term.(*os.File); ok && windows.GetConsoleScreenBufferInfo(windows.Handle(f.Fd()), &info) == nil {
		if w := int(info.Window.Right-info.Window.Left) + 1; w > 0 {
			return w
		}
	}
	return 80
}
