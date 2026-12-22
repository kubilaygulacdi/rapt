package wizard

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestChoice(t *testing.T) {
	old := choiceFence
	t.Cleanup(func() { choiceFence = old })
	ask := func(fence time.Duration) *Choice {
		choiceFence = fence
		c := &Choice{Title: "T", Head: "Head?", Text: []string{"text\x1b[31m"}, Items: []string{"Do it", "Later"}}
		c.Init()
		c.Update(tea.WindowSizeMsg{Width: 40, Height: 24})
		return c
	}
	press := func(c *Choice, keys ...rune) (quit bool) {
		for _, k := range keys {
			mod := tea.KeyMod(0)
			if k == 'c' {
				mod = tea.ModCtrl
			}
			_, cmd := c.Update(tea.KeyPressMsg{Code: k, Mod: mod})
			quit = cmd != nil
		}
		return quit
	}
	for name, tt := range map[string]struct {
		keys []rune
		want int
		quit bool
	}{
		"enter":       {[]rune{tea.KeyEnter}, 0, true},
		"down, enter": {[]rune{tea.KeyDown, tea.KeyEnter}, 1, true},
		"esc":         {[]rune{tea.KeyEscape}, 1, true},
		"ctrl+c":      {[]rune{'c'}, -1, true},
		"nothing":     {nil, -1, false},
	} {
		c := ask(0)
		if quit := press(c, tt.keys...); quit != tt.quit || c.Picked() != tt.want {
			t.Errorf("%s: picked %d, quit %v; want %d, %v", name, c.Picked(), quit, tt.want, tt.quit)
		}
	}

	// Keys within the fence pick nothing, and each starts it again; ctrl+c
	// always quits.
	c := ask(time.Hour)
	c.from = time.Now().Add(time.Millisecond)
	if press(c, tea.KeyEnter, tea.KeyEnter, tea.KeyEscape) || c.Picked() != -1 || time.Until(c.from) < 50*time.Minute {
		t.Errorf("keys within the fence: picked %d, fence ends in %v", c.Picked(), time.Until(c.from))
	}
	s := ansi.Strip(c.Screen())
	for _, want := range []string{"─ T ─", "│ Head?", "│ text<U+001B>[31m", "│ ❯ Do it", "│   Later", "esc later", "ctrl+c quit"} {
		if !strings.Contains(s, want) {
			t.Errorf("the screen has no %q:\n%s", want, s)
		}
	}
	if !press(c, 'c') || c.View().Content != "" {
		t.Error("ctrl+c within the fence doesn't quit, or leaves the screen")
	}
}
