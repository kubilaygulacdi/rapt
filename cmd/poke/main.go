// Command poke is an agent-to-agent channel for integrations between teammates.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/kubilaygulacdi/poke/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Run(ctx, os.Args[1:], cli.Env{
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
		Getenv:  os.Getenv,
		Environ: os.Environ,

		Stdin:      os.Stdin,
		IsTerminal: func() bool { return isTerminal(os.Stdin) },
		Getwd:      os.Getwd,
	})
	stop()
	os.Exit(code)
}

// isTerminal reports whether f is a character device other than /dev/null:
// the closest the standard library comes to isatty. A pipe or file never
// counts.
func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	null, nerr := os.Stat(os.DevNull)
	return err == nil && st.Mode()&os.ModeCharDevice != 0 && (nerr != nil || !os.SameFile(st, null))
}
