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
		"enter":             {[]rune{tea.KeyEnter}, 0, true},
		"down, down, enter": {[]rune{tea.KeyDown, tea.KeyDown, tea.KeyEnter}, 1, true},
		"down, enter":       {[]rune{tea.KeyDown, tea.KeyEnter}, 1, true},
		"esc":               {[]rune{tea.KeyEscape}, 1, true},
		"ctrl+c":            {[]rune{'c'}, -1, true},
		"nothing":           {nil, -1, false},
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

// offer is the update question in a window w by h, its fence over.
func offer(w, h int) *Choice {
	c := &Choice{Title: "Update rapt", Head: "rapt v0.8.0 is out (you have v0.7.0)", Text: []string{"text", "It comes from http://127.0.0.1:9"}, Items: []string{"Update now", "Later"}}
	c.Init()
	c.Update(tea.WindowSizeMsg{Width: w, Height: h})
	c.from = time.Time{}
	return c
}

// TestChoiceStray: a line typed or pasted for something else, however
// slowly, ends on Later; the question first shows with Update now picked.
func TestChoiceStray(t *testing.T) {
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	up, down := tea.KeyPressMsg{Code: tea.KeyUp}, tea.KeyPressMsg{Code: tea.KeyDown}
	for name, msgs := range map[string][]tea.Msg{
		"a word": {tea.KeyPressMsg{Code: 'n', Text: "n"}, tea.KeyPressMsg{Code: 'p', Text: "p"}},
		"k":      {tea.KeyPressMsg{Code: 'k', Text: "k"}},
		"j, j":   {tea.KeyPressMsg{Code: 'j', Text: "j"}, tea.KeyPressMsg{Code: 'j', Text: "j"}},
		"tab":    {tea.KeyPressMsg{Code: 'c', Text: "c"}, tea.KeyPressMsg{Code: tea.KeyTab}},
		// A shell's keys for an earlier command, however far back.
		"↑":       {up},
		"↑ ↑":     {up, up},
		"↑ ↑ ↑":   {up, up, up},
		"↓ ↑ ↑ ↑": {down, up, up, up},
		"paste":   {tea.PasteMsg{Content: "npm test\n"}},
	} {
		c := offer(80, 24)
		if s := ansi.Strip(c.Screen()); !strings.Contains(s, "❯ Update now") {
			t.Fatalf("first screen:\n%s", s)
		}
		for _, m := range msgs {
			c.from = time.Time{} // each after a long pause
			c.Update(m)
		}
		if _, cmd := c.Update(enter); cmd != nil {
			t.Errorf("%s: an Enter right after picks %d", name, c.Picked())
		}
		c.from = time.Time{}
		if _, cmd := c.Update(enter); cmd == nil || c.Picked() != 1 {
			t.Errorf("%s: a later Enter picks %d, want Later", name, c.Picked())
		}
	}
}

// TestChoiceBack: from Later, ↑ goes back to Update now, after an ↑ meant
// for a shell once ↓ came in between.
func TestChoiceBack(t *testing.T) {
	for name, keys := range map[string][]rune{"↓ ↑": {tea.KeyDown, tea.KeyUp}, "↑ ↓ ↑": {tea.KeyUp, tea.KeyDown, tea.KeyUp}} {
		c := offer(80, 24)
		for _, k := range append(keys, tea.KeyEnter) {
			c.from = time.Time{}
			c.Update(tea.KeyPressMsg{Code: k})
		}
		if c.Picked() != 0 {
			t.Errorf("%s: picked %d, want Update now", name, c.Picked())
		}
	}
}

// TestChoiceSmall: a window that can't show the whole question offers only
// Later, whatever is pressed, and shows it.
func TestChoiceSmall(t *testing.T) {
	for _, size := range [][2]int{{80, 6}, {80, 3}, {40, 4}, {40, 9}, {20, 1}} {
		c := offer(size[0], size[1])
		s := ansi.Strip(c.Screen())
		if n := strings.Count(s, "\n") + 1; n > size[1] || !strings.Contains(s, "❯ Later") || strings.Contains(s, "Update now") {
			t.Errorf("%v: %d rows:\n%s", size, n, s)
		}
		c.Update(tea.KeyPressMsg{Code: tea.KeyUp})
		c.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if c.Picked() != 1 {
			t.Errorf("%v: picked %d, want Later", size, c.Picked())
		}
	}
	if s := ansi.Strip(offer(80, 10).Screen()); !strings.Contains(s, "❯ Update now") || !strings.Contains(s, "It comes from") {
		t.Errorf("80x10 fits:\n%s", s)
	}
}
