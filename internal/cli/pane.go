package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	tea "charm.land/bubbletea/v2"
	"github.com/creack/pty"

	"github.com/kubilaygulacdi/rapt/internal/term"
	"github.com/kubilaygulacdi/rapt/internal/tui/pane"
)

func paneCmd() *command {
	var cwd string
	return &command{
		name:  "pane",
		args:  "-- <cmd> [args...]",
		short: "Run a command in a full-window pane (workspace preview)",
		long: `Run a command in one full-window pane, e.g. rapt pane -- claude. This is a
preview of the pane engine under the coming workspace (splits, tabs, agent
badges). Every key goes to the command except the prefix ctrl+p:

  ctrl+p q       quit and stop the command
  ctrl+p r       restart a crashed view (the command keeps running)
  ctrl+p ctrl+p  send ctrl+p

shift+pgup/pgdown scroll back, and so does the wheel unless the command
uses the mouse. Hold shift to select text with the mouse.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&cwd, "cwd", "", "run the command in `dir` (default: the current directory)")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) == 0 {
				return usageError{"no command given, e.g. rapt pane -- bash"}
			}
			in, ok := env.Stdin.(*os.File)
			if !ok || env.IsTerminal == nil || !env.IsTerminal() {
				return errors.New("needs an interactive terminal")
			}
			if cwd == "" {
				var err error
				if cwd, err = env.Getwd(); err != nil {
					return fmt.Errorf("get working directory: %w", err)
				}
			}
			rows, cols, err := pty.Getsize(in)
			if err != nil {
				cols, rows = 80, 24
			}
			s, err := term.Start(term.Config{Argv: args, Dir: cwd, Env: env.Environ(), Cols: cols, Rows: rows})
			if err != nil {
				return err
			}
			defer s.Close()
			app := &paneApp{s: s, p: pane.New(s)}
			if _, err := tea.NewProgram(app, tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(env.Stdout)).Run(); err != nil {
				return fmt.Errorf("run pane: %w", err)
			}
			if app.exited {
				if err := s.Exit(); err != nil {
					return fmt.Errorf("%s: %w", args[0], err)
				}
			}
			return nil
		},
	}
}

// paneApp is rapt pane's whole UI: one pane and the prefix key.
type paneApp struct {
	s      *term.Session
	p      *pane.Model
	prefix bool // ctrl+p was pressed; the next key is a rapt command
	exited bool
}

func (a *paneApp) Init() tea.Cmd { return a.p.Init() }

func (a *paneApp) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		a.p.SetSize(msg.Width, msg.Height)
		return a, nil
	case pane.ExitMsg:
		a.exited = true
		return a, tea.Quit
	case tea.KeyPressMsg:
		key := msg.String()
		if !a.prefix && key == "ctrl+p" {
			a.prefix = true
			return a, nil
		}
		if a.prefix {
			a.prefix = false
			switch key {
			case "q":
				return a, tea.Quit
			case "r":
				a.s.Restart()
				return a, nil
			case "ctrl+p": // sent on below
			default:
				return a, nil
			}
		}
	}
	return a, a.p.Update(msg)
}

func (a *paneApp) View() tea.View {
	v := a.p.View()
	v.AltScreen = true
	return v
}
