// Command rapt is an agent-to-agent channel for integrations between teammates.
package main

import (
	"context"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/kubilaygulacdi/rapt/internal/cli"
	"github.com/kubilaygulacdi/rapt/internal/update"
)

func main() {
	// On Windows this binary is also each rapt ui workspace's claude.exe.
	if code, ok := cli.Shim(os.Args[1:]); ok {
		os.Exit(code)
	}
	if runtime.GOOS == "windows" {
		update.Cleanup() // the rapt.exe.old an update left, once it no longer runs
	}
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
		ErrIsTerminal: func() bool { return isTerminal(os.Stderr) },
		TTY:           openTTY,
		Getwd:         os.Getwd,
	})
	stop()
	os.Exit(code)
}
