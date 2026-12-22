// Package cli is rapt's command tree.
//
// Each command is a *command built by its own constructor (versionCmd,
// pathsCmd, …). A command with subcommands and no run func is a group, such
// as the root; `rapt hub init` will be a group "hub" holding a command
// "init". A command with both runs itself unless its first argument names a
// subcommand, as `rapt audit` and `rapt audit verify` do. Flags use the
// standard library flag package, so -h, -help and --help work everywhere.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	raptmcp "github.com/kubilaygulacdi/rapt/internal/mcp"
)

// Env is what a command may use of the outside world. Tests pass buffers and
// a fake getenv instead of the real process state.
type Env struct {
	Stdout io.Writer
	Stderr io.Writer
	Getenv func(string) string
	// Environ is the environment child processes such as git get:
	// os.Environ in production.
	Environ func() []string
	// Stdin is the process's standard input: 'rapt mcp' reads the protocol
	// from it, and a typed confirmation is read from it only if IsTerminal
	// (nil: never) reports that it is a terminal. main takes a character
	// device other than /dev/null for one (the standard library has no
	// isatty; a pipe or file never counts).
	Stdin      io.Reader
	IsTerminal func() bool
	// OutIsTerminal reports whether Stdout is a terminal too (nil: never).
	// 'rapt' alone opens the workspace only when both are, so 'rapt | less'
	// still prints the usage.
	OutIsTerminal func() bool
	// ErrIsTerminal reports whether Stderr is a terminal (nil: never), so a
	// person reads it.
	ErrIsTerminal func() bool
	// TTY opens the terminal approve shows a draft on and reads its typed
	// confirmation from: main opens /dev/tty, and only if this process is
	// its foreground job. nil, or an error, means there is none.
	TTY func() (io.ReadWriteCloser, error)
	// Getwd is the working directory: os.Getwd in production. Commands
	// that work on "the repo you are in" use it.
	Getwd func() (string, error)
}

// Exit codes.
const (
	exitOK    = 0
	exitError = 1 // the command ran and failed
	exitUsage = 2 // the command was called wrongly
)

type command struct {
	name  string
	args  string // positional args in the usage line, e.g. "<handle>"
	short string // one line, shown in the parent's command list
	long  string // shown by `rapt help <command>`; defaults to short
	// hidden leaves the command out of its parent's command list: one
	// that rapt itself runs, such as rapt ui's hook 'rapt wake'.
	hidden bool

	// flags, if set, defines the command's flags on fs. Constructors bind
	// them to variables that run reads.
	flags func(fs *flag.FlagSet)
	run   func(ctx context.Context, env Env, args []string) error

	parent *command
	subs   []*command
}

// usageError reports a command called with wrong arguments. It exits with
// status 2 and points at the command's help.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// exitWith ends a command with that status, having printed what it had to
// say itself: Claude Code's hooks read stderr and exit 2.
type exitWith int

func (e exitWith) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func (c *command) add(subs ...*command) {
	for _, s := range subs {
		s.parent = c
		c.subs = append(c.subs, s)
	}
}

func (c *command) lookup(name string) *command {
	for _, s := range c.subs {
		if s.name == name {
			return s
		}
	}
	return nil
}

// path is the full command name, e.g. "rapt hub init".
func (c *command) path() string {
	if c.parent == nil {
		return c.name
	}
	return c.parent.path() + " " + c.name
}

// helpPath is how to ask for this command's help, e.g. "rapt help hub init".
func (c *command) helpPath() string {
	if c.parent == nil {
		return c.name + " help"
	}
	return c.parent.helpPath() + " " + c.name
}

func (c *command) flagSet() *flag.FlagSet {
	fs := flag.NewFlagSet(c.path(), flag.ContinueOnError)
	fs.SetOutput(io.Discard) // errors and help are printed by exec
	if c.flags != nil {
		c.flags(fs)
	}
	return fs
}

// exec parses c's flags, then runs c or hands the rest to a subcommand.
func (c *command) exec(ctx context.Context, env Env, args []string) int {
	fs := c.flagSet()
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			c.printHelp(env.Stdout)
			return exitOK
		}
		return c.fail(env, usageError{err.Error()})
	}
	args = fs.Args()

	if len(args) > 0 && c.run != nil {
		if sub := c.lookup(args[0]); sub != nil {
			var set []string // c's own flags would be silently dropped
			fs.Visit(func(f *flag.Flag) { set = append(set, f.Name) })
			if len(set) > 0 {
				return c.fail(env, usageError{fmt.Sprintf("flag -%s of %q cannot be used with %q", set[0], c.path(), sub.name)})
			}
			return sub.exec(ctx, env, args[1:])
		}
	}
	if c.run != nil {
		if err := c.run(ctx, env, args); err != nil {
			return c.fail(env, err)
		}
		return exitOK
	}

	if len(args) == 0 {
		c.printHelp(env.Stderr)
		return exitUsage
	}
	sub := c.lookup(args[0])
	if sub == nil {
		return c.fail(env, usageError{fmt.Sprintf("unknown command %q", args[0])})
	}
	return sub.exec(ctx, env, args[1:])
}

func (c *command) fail(env Env, err error) int {
	if x, ok := errors.AsType[exitWith](err); ok {
		return int(x)
	}
	// An error can quote what a remote or the hub holds: shown printable,
	// so no escape sequence in it reaches the terminal. One of reading the
	// hub (fromHub), to output that is not a terminal (an agent's shell),
	// is framed as data as rapt mcp frames it (FrameHubError): a path a
	// pusher chose never passes for rapt's words there.
	if toAgent(env) && errors.As(err, new(hubError)) {
		err = raptmcp.FrameHubError(err)
	}
	fmt.Fprintf(env.Stderr, "%s: %s\n", c.path(), flow.Printable(err.Error()))
	if errors.As(err, new(usageError)) {
		fmt.Fprintf(env.Stderr, "Run '%s' for usage.\n", c.helpPath())
		return exitUsage
	}
	return exitError
}

func (c *command) printHelp(w io.Writer) {
	usage := c.path()
	fs := c.flagSet()
	hasFlags := false
	fs.VisitAll(func(*flag.Flag) { hasFlags = true })
	if hasFlags {
		usage += " [flags]"
	}
	switch {
	case c.run == nil:
		usage += " <command>"
	case c.args != "":
		usage += " " + c.args
	}

	text := c.long
	if text == "" {
		text = c.short
	}
	fmt.Fprintf(w, "Usage: %s\n\n%s\n", usage, text)

	if len(c.subs) > 0 {
		fmt.Fprintf(w, "\nCommands:\n")
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, s := range c.subs {
			if s.hidden {
				continue
			}
			fmt.Fprintf(tw, "  %s\t%s\n", s.name, s.short)
		}
		tw.Flush()
		fmt.Fprintf(w, "\nRun '%s <command>' for more about a command.\n", c.helpPath())
	}
	if hasFlags {
		fmt.Fprintf(w, "\nFlags:\n")
		fs.SetOutput(w)
		fs.PrintDefaults()
	}
}

// noArgs rejects positional arguments, for commands that take none.
func noArgs(args []string) error {
	if len(args) > 0 {
		return usageError{fmt.Sprintf("unexpected argument %q", args[0])}
	}
	return nil
}

// hubError is an error of reading the hub: a sync's, a load's or a read's,
// which can quote what anyone who can push to the hub, or who runs its git
// server, wrote (hub paths, the server's remote: lines).
type hubError struct{ err error }

func (e hubError) Error() string { return e.err.Error() }
func (e hubError) Unwrap() error { return e.err }

// fromHub marks err, nil for nil, as the hub's (hubError).
func fromHub(err error) error {
	if err == nil || errors.As(err, new(hubError)) {
		return err
	}
	return hubError{err}
}
