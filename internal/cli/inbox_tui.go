package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
)

// runTUI runs 'rapt inbox --tui', the inbox model alone and full screen,
// on the terminal this process is the foreground job of, as approve
// shows a draft: it reads keys only there, never from stdin.
func runTUI(ctx context.Context, env Env) error {
	term, err := terminal(env, "inbox", "your drafts and answers", "--tui", "Nothing was sent")
	if err != nil {
		return err
	}
	defer term.Close()
	m := inbox.New(ctx, tuiDeps(env, term))
	defer m.Close()
	_, err = tea.NewProgram(fullScreen{m}, append(teaIO(term), tea.WithContext(ctx))...).Run()
	return err
}

// teaIO has Bubble Tea read keys from term and draw on it: through its
// files if it has them, which Bubble Tea makes raw for the one-key keys.
func teaIO(term io.ReadWriter) []tea.ProgramOption {
	if in, out := ttyFiles(term); in != nil {
		return []tea.ProgramOption{tea.WithInput(in), tea.WithOutput(out)}
	}
	return []tea.ProgramOption{tea.WithInput(term), tea.WithOutput(term)}
}

// tuiDeps are what the inbox uses on term: approve's terminal check, run
// again before each send or delivery, its drain of what was typed ahead,
// and the editor of its Edit (draftEditor).
func tuiDeps(env Env, term io.ReadWriter) inbox.Deps {
	joined := func(err error) error {
		if errors.Is(err, hub.ErrNotJoined) {
			return errors.New("join a hub: rapt hub join <url>, or start one: rapt hub init <url>")
		}
		return err
	}
	seen, opened := dataFile(env, "seen.json"), dataFile(env, "opened.json")
	return inbox.Deps{
		Seen:       func() (map[string]int, bool) { return loadSeen(seen) },
		Saw:        func(got map[string]int) { saveSeen(seen, got) },
		Opened:     func() (map[string]string, bool) { return loadOpened(opened) },
		KeepOpened: func(got map[string]string) { saveOpened(opened, got) },
		Open: func(ctx context.Context) (*flow.Flow, error) {
			f, err := openFlow(ctx, env)
			return f, joined(err)
		},
		// The hub's main on its remote, and the audit log's size: every
		// draft saved or deleted, approval and delivery appends to it; and
		// the local dismissals', read receipts' and read traces' directories.
		Peek: func(ctx context.Context) (string, error) {
			g, err := openHub(env)
			if err != nil {
				return "", joined(err)
			}
			tip, err := g.Remote(ctx)
			var size, dismissed, read int64
			if p, perr := config.Resolve(env.Getenv); perr == nil {
				if st, serr := os.Stat(audit.Path(p)); serr == nil {
					size = st.Size()
				}
				// A local deletion in another workspace changes neither the hub nor the audit log.
				if st, err := os.Lstat(flow.DismissalsDir(p.Data)); err == nil && st.IsDir() {
					dismissed = st.ModTime().UnixNano()
				}
				// rapt_read's receipt, or trace, lands after its audit entry: a sync
				// between them would miss it, until its directory moves too.
				for _, dir := range []string{delivery.ReceiptDir(p.Data), delivery.ReadsDir(p.Data)} {
					if st, err := os.Lstat(dir); err == nil && st.IsDir() {
						read += st.ModTime().UnixNano()
					}
				}
			}
			return fmt.Sprintf("%s %d %d %d", tip, size, dismissed, read), err
		},
		Check: func() error {
			t, err := terminal(env, "inbox", "your drafts and answers", "--tui", "Nothing was sent")
			if err == nil {
				t.Close()
			}
			return err
		},
		Drain:  func() error { return drain(term, nil) },
		Editor: func(file string) ([]string, error) { return draftEditor(env, file) },
		Now:    now,
	}
}

// draftEditor is the command of the inbox's Edit on file: $VISUAL, else
// $EDITOR, else this system's (nano or vi on Unix, notepad on Windows),
// run as $EDITOR runs (program).
func draftEditor(env Env, file string) ([]string, error) {
	prog := cmp.Or(env.Getenv("VISUAL"), env.Getenv("EDITOR"))
	for _, e := range fallbackEditors {
		if prog != "" {
			break
		}
		if _, err := exec.LookPath(e); err == nil {
			prog = e
		}
	}
	if prog == "" {
		return nil, errors.New("no editor found: set $EDITOR, as in EDITOR=nano rapt ui")
	}
	cmd, err := program(context.Background(), prog, file)
	if err != nil {
		return nil, err
	}
	return cmd.Args, nil
}

// fullScreen is the inbox on the whole terminal, with the mouse: ctrl+c
// quits, and so does q unless a gate screen is open. My editor (an app.Runner, as the inbox's Edit asks for)
// runs on the terminal, the inbox suspended meanwhile.
type fullScreen struct{ *inbox.Model }

// runner is app.Runner: the workspace's, which this runs on the terminal.
type runner interface {
	Run() (argv []string, dir, name string)
	Done(err error) tea.Msg
}

func (s fullScreen) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if k, ok := msg.(tea.KeyPressMsg); ok && (k.String() == "ctrl+c" || k.String() == "q" && !s.Gated()) {
		return s, tea.Quit
	}
	if r, ok := msg.(runner); ok {
		argv, dir, _ := r.Run()
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = dir
		return s, tea.ExecProcess(cmd, func(err error) tea.Msg { return r.Done(err) })
	}
	_, cmd := s.Model.Update(msg)
	return s, cmd
}

func (s fullScreen) View() tea.View {
	v := s.Model.View()
	v.AltScreen = true
	if v.MouseMode != tea.MouseModeAllMotion { // all motion while the actions menu is open, for its hover
		v.MouseMode = tea.MouseModeCellMotion
	}
	return v
}
