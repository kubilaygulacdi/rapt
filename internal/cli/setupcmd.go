package cli

import (
	"context"
	"errors"
	"fmt"
	"io"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/setup"
	"github.com/kubilaygulacdi/rapt/internal/tui/wizard"
)

// setupCmd is 'rapt setup': every step setup still needs, on rapt's own
// screens in the terminal it runs in the foreground of (runWizard), or,
// set up, the management screen. Setting rapt up is the person's own, so
// with no terminal (as through an agent) it refuses.
func setupCmd() *command {
	c := &command{
		name:  "setup",
		short: "Set rapt up, one screen per step: Claude Code, you, your team's hub, this repo",
		long: `Set rapt up, one screen per step, in this terminal: connect rapt to Claude
Code (if it is installed), your name and the nick rapt makes of it, your
team's hub (start one, or paste the join line your admin sent you), and the
repo you run it in. A step already done is skipped; Ctrl+C stops, and
'rapt setup' goes on from there. The installer runs it at its end.

Run again once set up, it shows who you are, your hub (with the line
teammates join with, for its admin) and your repos, and lets you add a
repo or change your name; the hub's admin approves teammates and their
projects there, after checking each fingerprint in person or on a call.

It needs a terminal: setting rapt up is meant for you, not your agent. In
Claude Code, /rapt says what is set up, and your agent can add a repo, on
your Accept in rapt's form.
'rapt integration uninstall claude --scope user' takes rapt out of Claude
Code again. By hand: 'rapt help register' and 'rapt help hub'.`,
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 0 {
				return usageError{"setup takes no arguments"}
			}
			if env.Getenv("RAPT_SHIM") != "" { // its claude is rapt ui's shim
				return errors.New("this is a rapt ui pane: run 'rapt setup' in a normal terminal")
			}
			if env.Getwd != nil {
				if _, err := env.Getwd(); err != nil {
					return fmt.Errorf("the folder this terminal is in can't be read (%v), as when it was deleted: cd to a folder that exists, then run 'rapt setup' again. Nothing was changed", err)
				}
			}
			var term io.ReadWriteCloser
			err := errors.New("there is none")
			if env.TTY != nil {
				term, err = env.TTY()
			}
			if err != nil {
				return fmt.Errorf("rapt setup shows its screens only on the terminal it runs in the foreground of, and %v: run 'rapt setup' yourself in a terminal, not through an agent or a '!' shell. Nothing was changed", err)
			}
			defer term.Close()
			return runWizard(ctx, env, term)
		},
	}
	c.add(setupClaudeCmd())
	return c
}

// runWizard is 'rapt setup' on term, the terminal it runs in the
// foreground of (/dev/tty, so it works under 'curl … | sh' too): every
// step setup still needs, on rapt's own screens (wizard), as the steps
// rapt_setup walks in Claude Code. What it set up stays in the terminal
// when it ends.
func runWizard(ctx context.Context, env Env, term io.ReadWriter) error {
	steps := &setupSteps{env: env}
	s := &setup.Setup{Next: func(ctx context.Context, _ setup.Args) (*setup.Step, setup.Done, error) { return steps.Next(ctx, true) }, Lock: steps.lock}
	m := wizard.New(ctx, wizard.Deps{
		Next: func(ctx context.Context) (*setup.Step, setup.Done, error) { return steps.Next(ctx, true) },
		Run: func(ctx context.Context, step string, in map[string]any) (string, error) {
			return s.Run(ctx, setup.Args{}, step, in)
		},
		JoinLine: func(line string) (string, error) {
			fp, _, err := joinLine(line)
			return fp, err
		},
		Rename: steps.rename,
		Copy:   clipboard(env),
		Status: steps.status,
		Act:    steps.act,
		Notice: updateNotice(env),
	})
	_, err := tea.NewProgram(m, append(teaIO(term), tea.WithContext(ctx))...).Run()
	out := io.Writer(term)
	if _, o := ttyFiles(term); o != nil {
		out = o
	}
	fmt.Fprint(out, m.Final())
	switch {
	case err != nil && !errors.Is(err, tea.ErrProgramKilled) && !errors.Is(err, context.Canceled):
		return err
	case !m.Done():
		return exitWith(exitError) // it said why itself
	}
	return nil
}
