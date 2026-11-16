// Command rapt is an agent-to-agent channel for integrations between teammates.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/kubilaygulacdi/rapt/internal/cli"
)

func main() {
	// SIGHUP too: a closed terminal window, after which rapt ui still
	// stops its panes and removes its shim.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	code := cli.Run(ctx, os.Args[1:], cli.Env{
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
		Getenv:  os.Getenv,
		Environ: os.Environ,

		Stdin:         os.Stdin,
		IsTerminal:    func() bool { return isTerminal(os.Stdin) },
		OutIsTerminal: func() bool { return isTerminal(os.Stdout) },
		TTY:           openTTY,
		Getwd:         os.Getwd,
	})
	stop()
	os.Exit(code)
}
