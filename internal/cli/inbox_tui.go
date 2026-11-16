package cli

import (
	"context"
	"errors"
	"io"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/message"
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
	_, err = tea.NewProgram(fullScreen{m}, tea.WithContext(ctx), tea.WithInput(term), tea.WithOutput(term)).Run()
	return err
}

// tuiDeps are what the inbox uses on term: approve's terminal check, run
// again before each send or delivery, its drain of what was typed ahead,
// and its $EDITOR.
func tuiDeps(env Env, term io.ReadWriter) inbox.Deps {
	return inbox.Deps{
		Open: func(ctx context.Context) (*flow.Flow, error) {
			f, err := openFlow(ctx, env)
			if errors.Is(err, hub.ErrNotJoined) {
				err = errors.New("join a hub: rapt hub join <url>, or start one: rapt hub init <url>")
			}
			return f, err
		},
		Check: func() error {
			t, err := terminal(env, "inbox", "your drafts and answers", "--tui", "Nothing was sent")
			if err == nil {
				t.Close()
			}
			return err
		},
		Drain: func() error { return drain(term, nil) },
		Edit: func(ctx context.Context, f *flow.Flow, m message.Message) (message.Message, error) {
			return editDraft(ctx, env, term, f, m)
		},
		Now: now,
	}
}

// fullScreen is the inbox on the whole terminal, with the mouse: ctrl+c
// quits, and so does q unless a gate screen is open.
type fullScreen struct{ *inbox.Model }

func (s fullScreen) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if k, ok := msg.(tea.KeyPressMsg); ok && (k.String() == "ctrl+c" || k.String() == "q" && !s.Gated()) {
		return s, tea.Quit
	}
	_, cmd := s.Model.Update(msg)
	return s, cmd
}

func (s fullScreen) View() tea.View {
	v := s.Model.View()
	v.AltScreen, v.MouseMode = true, tea.MouseModeCellMotion
	return v
}
