package wizard

import (
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/flow"
)

// Choice is one question on a screen of its own, in the wizard's frames,
// as 'rapt ui' asks whether to update before it opens: Head, Text below
// it, and Items to pick from. Esc picks the last one, which changes
// nothing; ctrl+c quits. Its keys are ↑, ↓, enter and esc alone: any other
// is typing meant for something else (stray), and so is ↑ on the first
// item, a shell's key for an earlier command, with each ↑ right after it.
// The list doesn't wrap. In a window too small to show all of it, only the
// last item can be picked (small).
type Choice struct {
	Title, Head string
	Text, Items []string

	m      Model // its frames, list and keys
	from   time.Time
	picked int // Items' index + 1
	quit   bool
	recall bool // ↑ was pressed on the first item, and only ↑ since
}

// choiceFence is how long a Choice drops keys once it shows, and again
// after each key it drops and each stray one: an Enter typed for something
// else, or a run of them, picks nothing.
var choiceFence = 500 * time.Millisecond

// Picked is the item picked, -1 if the person quit.
func (c *Choice) Picked() int { return c.picked - 1 }

// Init starts the fence.
func (c *Choice) Init() tea.Cmd {
	c.m.width, c.from = max(c.m.width, 20), time.Now().Add(choiceFence)
	return nil
}

// stray is input that is not this question's: keys count again only after
// choiceFence, and the choice is the last item, so the Enter that ends a
// line typed for something else, however slowly, changes nothing.
func (c *Choice) stray() {
	c.from, c.m.on = time.Now().Add(choiceFence), len(c.Items)-1
}

// Update handles a message.
func (c *Choice) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		c.m.width, c.m.height = max(msg.Width, 20), max(msg.Height, 0)
		if c.small() {
			c.m.on = len(c.Items) - 1
		}
	case tea.PasteMsg:
		c.stray()
	case tea.KeyPressMsg:
		key, now := msg.String(), time.Now()
		if key == "ctrl+c" {
			c.quit = true
			return c, tea.Quit
		}
		if !slices.Contains([]string{"up", "down", "enter", "esc"}, key) {
			c.stray()
			return c, nil
		}
		if now.Before(c.from) {
			c.from = now.Add(choiceFence)
			return c, nil
		}
		if key == "esc" || c.small() {
			c.m.on = len(c.Items) - 1
			if key != "esc" && key != "enter" {
				return c, nil
			}
			key = "enter"
		}
		switch {
		case key == "up" && (c.recall || c.m.on == 0):
			c.recall = true
			c.stray()
			return c, nil
		case key == "down" && (c.recall || c.m.on == len(c.Items)-1):
			c.recall = false
			return c, nil
		}
		return c, c.m.list(key, len(c.Items), func(i int) tea.Cmd {
			c.picked, c.quit = i+1, true
			return tea.Quit
		})
	}
	return c, nil
}

// View draws the question; once answered, nothing.
func (c *Choice) View() tea.View {
	if c.quit {
		return tea.NewView("")
	}
	return tea.NewView(c.Screen())
}

// Screen is the question, keys at the bottom.
func (c *Choice) Screen() string {
	if c.small() {
		return c.tooSmall()
	}
	return c.whole(c.m.height)
}

// small reports whether the window can't show the whole question, so what
// its first item does may be out of sight. A height not known is none.
func (c *Choice) small() bool {
	return len(c.Items) > 1 && c.m.height > 0 && strings.Count(c.whole(0), "\n") >= c.m.height
}

// tooSmall is what a small window shows instead: the last item alone, and
// that a larger one shows the question.
func (c *Choice) tooSmall() string {
	last := len(c.Items) - 1
	rows := append(wrapAt(flow.Printable(c.Head)+". Make this window larger to choose.", c.m.width),
		strings.TrimPrefix(c.m.item(last, c.Items[last]), mark))
	if h := c.m.height; len(rows) > h {
		rows = rows[len(rows)-h:]
	}
	return strings.Join(rows, "\n")
}

// whole is the question cut to height rows, 0 for all of it.
func (c *Choice) whole(height int) string {
	b := []string{bold.Styled(flow.Printable(c.Head))}
	for _, l := range c.Text {
		b = append(b, flow.Printable(l))
	}
	b = append(b, "")
	for i, it := range c.Items {
		b = append(b, c.m.item(i, it))
	}
	keys := "enter select"
	if len(c.Items) > 1 {
		keys = "↑↓ choose · enter select · esc " + strings.ToLower(c.Items[len(c.Items)-1])
	}
	m := c.m
	m.height = height
	return m.layout(box(c.Title, b, m.frameW(), 0), keys)
}
