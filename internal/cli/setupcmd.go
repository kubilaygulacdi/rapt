package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/harness"
	"github.com/kubilaygulacdi/rapt/internal/setup"
	"github.com/kubilaygulacdi/rapt/internal/tui/wizard"
)

// setupCmd is 'rapt setup': in a terminal, every step setup still needs,
// on rapt's own screens (runWizard). With no terminal to open, as through
// an agent, it registers rapt's MCP server and the /rapt skill for every
// Claude Code session on this machine, and nothing else; /rapt walks the
// rest there.
func setupCmd() *command {
	return &command{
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

With no terminal (as through an agent), it registers rapt's MCP server and
the skill behind /rapt for every Claude Code session on this machine (claude
mcp add --scope user, ~/.claude/skills/rapt) and changes nothing else; /rapt,
in a new Claude session, walks the rest. 'rapt integration uninstall claude
--scope user' takes it all out again. By hand: 'rapt help register' and
'rapt help hub'.`,
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 0 {
				return usageError{"setup takes no arguments"}
			}
			if env.Getenv("RAPT_SHIM") != "" { // its claude is rapt ui's shim
				return errors.New("this is a rapt ui pane: run 'rapt setup' in a normal terminal")
			}
			if env.TTY != nil {
				if term, err := env.TTY(); err == nil {
					defer term.Close()
					return runWizard(ctx, env, term)
				}
			}
			bin, err := exec.LookPath("claude")
			if err != nil {
				return errors.New("Claude Code (claude) is not on your PATH: install it, then run 'rapt setup' again; without it, set rapt up by hand ('rapt help register')")
			}
			if err := harness.CheckBin(runtime.GOOS, bin); err != nil {
				return err
			}
			c, err := claudeAt(ctx, env, "user", "")
			if err != nil {
				return err
			}
			c.Bare = true
			p, err := c.Install()
			if err == nil && !p.Empty() {
				err = p.Apply(ctx)
			}
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(env.Stdout, "rapt is in Claude Code: its MCP server and /rapt, for every session on this machine.\nStart a new Claude session and type /rapt.")
			return err
		},
	}
}

// runWizard is 'rapt setup' on term, the terminal it runs in the
// foreground of (/dev/tty, so it works under 'curl … | sh' too): every
// step setup still needs, on rapt's own screens (wizard), as the steps
// rapt_setup walks in Claude Code. What it set up stays in the terminal
// when it ends.
func runWizard(ctx context.Context, env Env, term io.ReadWriter) error {
	steps := &setupSteps{env: env, term: true, since: time.Now()}
	s := &setup.Setup{Next: steps.Next, Lock: steps.lock}
	m := wizard.New(ctx, wizard.Deps{
		Next: func(ctx context.Context) (*setup.Step, setup.Done, error) { return steps.Next(ctx, true) },
		Run: func(ctx context.Context, step string, in map[string]any) (string, error) {
			return s.Run(ctx, true, step, in)
		},
		JoinLine: func(line string) (string, error) {
			fp, _, err := joinLine(line)
			return fp, err
		},
		Rename: steps.rename,
		Copy:   clipboard(env),
		Status: steps.status,
		Act:    steps.act,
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
