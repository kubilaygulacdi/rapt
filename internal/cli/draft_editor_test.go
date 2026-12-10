package cli

import (
	"context"
	"os/exec"
	"slices"
	"testing"
)

// TestDraftEditor: the inbox's Edit runs $VISUAL, else $EDITOR, else this
// system's editor (nano or vi on Unix, notepad on Windows), on the file,
// as $EDITOR runs everywhere else (program).
func TestDraftEditor(t *testing.T) {
	var found string
	for _, e := range fallbackEditors {
		if _, err := exec.LookPath(e); err == nil {
			found = e
			break
		}
	}
	for _, c := range []struct {
		name string
		env  map[string]string
		want string // the editor run; "" none
	}{
		{"visual first", map[string]string{"VISUAL": "code --wait", "EDITOR": "vim"}, "code --wait"},
		{"editor", map[string]string{"EDITOR": "vim"}, "vim"},
		{"this system's", map[string]string{}, found},
	} {
		env := Env{Getenv: func(k string) string { return c.env[k] }}
		argv, err := draftEditor(env, "/data/.edit-T-1-1.md")
		if c.want == "" {
			if err == nil {
				t.Errorf("%s: %v, want an error: no editor", c.name, argv)
			}
			continue
		}
		want, perr := program(context.Background(), c.want, "/data/.edit-T-1-1.md")
		if err != nil || perr != nil || !slices.Equal(argv, want.Args) {
			t.Errorf("%s: %q (%v), want %q", c.name, argv, err, want.Args)
		}
	}
}
