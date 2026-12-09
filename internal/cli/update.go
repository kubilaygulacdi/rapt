package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/setup"
	"github.com/kubilaygulacdi/rapt/internal/tui/wizard"
	"github.com/kubilaygulacdi/rapt/internal/update"
	"github.com/kubilaygulacdi/rapt/internal/version"
)

// What 'rapt update' uses of the outside world; tests replace them.
var (
	updateClient = &http.Client{Timeout: 5 * time.Minute}
	updateExe    = update.Executable
	updateOS     = runtime.GOOS
	updateArch   = update.Arch(runtime.GOARCH)
	// updateClaude runs the new rapt at exe's Claude Code update step
	// ('rapt setup claude') in this terminal.
	updateClaude = func(ctx context.Context, env Env, exe string) error {
		c := exec.CommandContext(ctx, exe, "setup", "claude")
		c.Stdin, c.Stdout, c.Stderr, c.Env = env.Stdin, env.Stdout, env.Stderr, env.Environ()
		return c.Run()
	}
)

func updateCmd() *command {
	var check, force bool
	return &command{
		name:  "update",
		short: "Update rapt to its latest release",
		long: `Update rapt to its latest release, from where the installer takes it
(GitHub Releases, or RAPT_DOWNLOAD_BASE): it checks the download against
the release's checksums.txt and puts the new rapt in place of this one.
Then, in a terminal, it asks whether to update rapt in Claude Code, if
the new release changes it there.

It refuses, with the command to use instead, when this rapt is a dev
build, sits where a package manager keeps its files, or is in a folder
you can't write to; rapt never uses sudo. --force replaces a dev build
or a package manager's rapt anyway. With RAPT_DOWNLOAD_BASE set it runs
only in your own terminal, not through an agent.

'rapt ui' and 'rapt setup' say when a newer release is out, checking at
most once a day; RAPT_NO_UPDATE_CHECK=1 turns that off.`,
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&check, "check", false, "only say whether a newer release is out")
			fs.BoolVar(&force, "force", false, "replace a dev build, or a package manager's rapt, anyway")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			return runUpdate(ctx, env, check, force)
		},
	}
}

func runUpdate(ctx context.Context, env Env, check, force bool) error {
	cur := version.Version
	base, err := update.Base(env.Getenv)
	if err != nil {
		return err
	}
	install := update.Install(updateOS)
	if check {
		latest, err := update.Latest(ctx, updateClient, base)
		if err != nil {
			return err
		}
		switch {
		case !update.IsRelease(cur):
			fmt.Fprintf(env.Stdout, "This rapt is a dev build (%s); the latest release is %s.\n", cur, latest)
		case update.Newer(latest, cur):
			fmt.Fprintf(env.Stdout, "rapt %s is out (this is %s): run 'rapt update'.\n", latest, cur)
		default:
			fmt.Fprintf(env.Stdout, "rapt %s is up to date.\n", cur)
		}
		return nil
	}

	exe, err := updateExe()
	if err != nil {
		return err
	}
	if !update.IsRelease(cur) && !force {
		return fmt.Errorf("this rapt is a dev build (%s), built from source: build it again to update it, or replace it with the latest release: rapt update --force. Nothing was changed", cur)
	}
	if who, cmd := update.Managed(exe); who != "" && !force {
		how := "update rapt with it"
		if cmd != "" {
			how += ": " + cmd
		}
		return fmt.Errorf("%s is where %s keeps its files: %s, or install rapt for you alone, in ~/.local/bin: %s. Nothing was changed", exe, who, how, install)
	}
	if err := update.Writable(exe); errors.Is(err, update.ErrNotWritable) {
		return fmt.Errorf("rapt can't write to %s, and never uses sudo: install rapt for you alone, in ~/.local/bin, with %s. Nothing was changed", filepath.Dir(exe), install)
	} else if err != nil {
		return err
	}
	latest, err := update.Latest(ctx, updateClient, base)
	if err != nil {
		return err
	}
	if update.IsRelease(cur) && !update.Newer(latest, cur) {
		if cur == latest {
			fmt.Fprintf(env.Stdout, "rapt %s is up to date.\n", cur)
		} else {
			fmt.Fprintf(env.Stdout, "rapt %s is newer than the latest release, %s; nothing was changed.\n", cur, latest)
		}
		return nil
	}
	// Another server's release replaces the rapt that holds your key only
	// on your own word: an agent, or a folder's .envrc, could name a
	// server of its own.
	if env.Getenv("RAPT_DOWNLOAD_BASE") != "" {
		if err := confirmBase(env, base, latest); err != nil {
			return err
		}
	}
	fmt.Fprintf(env.Stdout, "Downloading rapt %s…\n", latest)
	bin, err := update.Fetch(ctx, updateClient, base, latest, updateOS, updateArch)
	if err != nil {
		return err
	}
	if err := update.Replace(exe, bin, updateOS); err != nil {
		if errors.Is(err, update.ErrNotWritable) {
			return fmt.Errorf("rapt can't write to %s, and never uses sudo: install rapt for you alone, in ~/.local/bin, with %s. Nothing was changed", filepath.Dir(exe), install)
		}
		return err
	}
	fmt.Fprintf(env.Stdout, "Updated rapt %s → %s.\n", cur, latest)

	// The new rapt says itself whether Claude Code needs an update.
	if !interactive(env) || env.Getenv("RAPT_SHIM") != "" {
		fmt.Fprintln(env.Stdout, "Run 'rapt setup' in a terminal: it updates rapt in Claude Code if this release changes it there.")
		return nil
	}
	if err := updateClaude(ctx, env, exe); err != nil {
		// Exit 1: it said why itself; rapt is updated all the same.
		if x := (*exec.ExitError)(nil); !errors.As(err, &x) || x.ExitCode() != exitError {
			fmt.Fprintln(env.Stdout, "Run 'rapt setup' in a terminal: it updates rapt in Claude Code if this release changes it there.")
		}
	}
	return nil
}

// confirmBase asks the person, on the terminal this rapt runs in the
// foreground of, to type yes before latest from base, RAPT_DOWNLOAD_BASE,
// replaces this rapt; a test mirror on this machine needs only the
// terminal.
func confirmBase(env Env, base, latest string) error {
	err := errors.New("there is none")
	var term io.ReadWriteCloser
	if env.TTY != nil {
		term, err = env.TTY()
	}
	if err != nil {
		return fmt.Errorf("RAPT_DOWNLOAD_BASE is set, so rapt update runs only in your own terminal, and %v: run it yourself, not through an agent. Nothing was changed", err)
	}
	defer term.Close()
	if update.Local(base) {
		return nil
	}
	fmt.Fprintf(term, "RAPT_DOWNLOAD_BASE is set: rapt %s comes from %s, not from rapt's releases on GitHub.\nType yes to replace this rapt with it, anything else to stop: ", latest, base)
	in := bufio.NewReader(term)
	if err := drain(term, in); err != nil {
		return err
	}
	if line, _ := in.ReadString('\n'); strings.TrimSpace(line) != "yes" {
		return errors.New("you did not type yes: nothing was changed")
	}
	return nil
}

// setupClaudeCmd is 'rapt setup claude', which 'rapt update' runs with
// the new rapt: Claude Code's update step alone, on 'rapt setup”s
// screen, if one is due, and nothing else.
func setupClaudeCmd() *command {
	return &command{
		name:   "claude",
		short:  "Update rapt in Claude Code, if this rapt changes it there",
		hidden: true,
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			if env.Getenv("RAPT_SHIM") != "" {
				return errors.New("this is a rapt ui pane: run 'rapt setup' in a normal terminal")
			}
			// Nothing due: no screen at all.
			if st, _, err := (&setupSteps{env: env}).updateNext(ctx); err != nil || st == nil {
				return err
			}
			var term io.ReadWriteCloser
			err := errors.New("there is none")
			if env.TTY != nil {
				term, err = env.TTY()
			}
			if err != nil {
				return fmt.Errorf("rapt setup shows its screens only on the terminal it runs in the foreground of, and %v: run 'rapt setup' yourself in a terminal", err)
			}
			defer term.Close()
			return runClaudeUpdate(ctx, env, term)
		},
	}
}

// runClaudeUpdate is 'rapt setup claude' on term.
func runClaudeUpdate(ctx context.Context, env Env, term io.ReadWriter) error {
	steps := &setupSteps{env: env}
	next := func(ctx context.Context) (*setup.Step, setup.Done, error) { return steps.updateNext(ctx) }
	s := &setup.Setup{Next: func(ctx context.Context, _ setup.Args) (*setup.Step, setup.Done, error) { return next(ctx) }, Lock: steps.lock}
	m := wizard.New(ctx, wizard.Deps{
		Next: next,
		Run: func(ctx context.Context, step string, in map[string]any) (string, error) {
			return s.Run(ctx, setup.Args{}, step, in)
		},
		Once: true,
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

// updateNext is Claude Code's update step, if one is due: rapt is in
// Claude Code (integration.Claude.Installed) and this rapt has more to
// add there; nil otherwise, connecting it included, which is 'rapt
// setup”s.
func (s *setupSteps) updateNext(ctx context.Context) (*setup.Step, setup.Done, error) {
	s.mu.Lock()
	no := s.noClaude
	s.mu.Unlock()
	if no {
		return nil, setup.Done{}, nil
	}
	if _, err := exec.LookPath("claude"); err != nil {
		return nil, setup.Done{}, nil
	}
	c, _, done, err := isConnected(ctx, s.env)
	if err != nil || done || !c.Installed() {
		return nil, setup.Done{}, err
	}
	return s.connectStep(c)
}

// updateNotice is the line 'rapt ui' and 'rapt setup' show when a newer
// rapt is out (update.Check), nil if there is no check to make.
func updateNotice(env Env) func(ctx context.Context) string {
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return nil
	}
	c := update.NewCheck(env.Getenv, p.Data, version.Version)
	if c == nil {
		return nil
	}
	return c.Notice
}

// uiNotice is updateNotice for 'rapt ui', nil if there is no check to
// make.
func uiNotice(ctx context.Context, env Env) func() string {
	f := updateNotice(env)
	if f == nil {
		return nil
	}
	return func() string { return f(ctx) }
}
