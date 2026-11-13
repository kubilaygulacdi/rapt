package cli

import (
	"os"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/poke/internal/term"
	"github.com/kubilaygulacdi/poke/internal/tui/pane"
)

func TestPaneArgs(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{"no command", []string{"pane"}, exitUsage, "", "no command given"},
		{"no terminal", []string{"pane", "--", "true"}, exitError, "", "needs an interactive terminal"},
		{"help", []string{"help", "pane"}, exitOK, "preview of the pane engine", ""},
		{"help keys", []string{"help", "pane"}, exitOK, "ctrl+p q", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := run(t, nil, tt.args...)
			if code != tt.wantCode || !strings.Contains(stdout, tt.wantStdout) || !strings.Contains(stderr, tt.wantStderr) {
				t.Errorf("poke %v: code %d, stdout %q, stderr %q", tt.args, code, stdout, stderr)
			}
		})
	}
}

func TestPanePrefixKey(t *testing.T) {
	s, err := term.Start(term.Config{Argv: []string{"sh", "-c", "read x"}, Env: os.Environ()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	app := &paneApp{s: s, p: pane.New(s)}
	quits := func(cmd tea.Cmd) bool {
		if cmd == nil {
			return false
		}
		_, ok := cmd().(tea.QuitMsg)
		return ok
	}
	ctrlP := tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl}
	q := tea.KeyPressMsg{Code: 'q', Text: "q"}

	if _, cmd := app.Update(q); quits(cmd) {
		t.Error("q alone quit")
	}
	if _, cmd := app.Update(ctrlP); cmd != nil || !app.prefix {
		t.Error("ctrl+p did not start the prefix")
	}
	if _, cmd := app.Update(tea.KeyPressMsg{Code: 'x', Text: "x"}); cmd != nil || app.prefix {
		t.Error("an unbound key after ctrl+p did not cancel the prefix")
	}
	app.Update(ctrlP)
	if _, cmd := app.Update(q); !quits(cmd) {
		t.Error("ctrl+p q did not quit")
	}
	if _, cmd := app.Update(pane.ExitMsg{Session: s}); !quits(cmd) || !app.exited {
		t.Error("the child's exit did not quit")
	}
	if v := app.View(); !v.AltScreen {
		t.Error("poke pane does not use the alt screen")
	}
}
