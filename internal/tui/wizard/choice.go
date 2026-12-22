package wizard

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/flow"
)

// Choice is one question on a screen of its own, in the wizard's frames,
// as 'rapt ui' asks whether to update before it opens: Head, Text below
// it, and Items to pick from. Esc picks the last one, which changes
// nothing; ctrl+c quits.
type Choice struct {
	Title, Head string
	Text, Items []string

	m      Model // its frames, list and keys
	from   time.Time
	picked int // Items' index + 1
	quit   bool
}

// choiceFence is how long a Choice drops keys once it shows, and again
// after each key it drops: an Enter typed for something else, or a run of
// them, picks nothing.
var choiceFence = 500 * time.Millisecond

// Picked is the item picked, -1 if the person quit.
func (c *Choice) Picked() int { return c.picked - 1 }

// Init starts the fence.
func (c *Choice) Init() tea.Cmd {
	c.m.width, c.from = max(c.m.width, 20), time.Now().Add(choiceFence)
	return nil
}

// Update handles a message.
func (c *Choice) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		c.m.width, c.m.height = max(msg.Width, 20), max(msg.Height, 0)
	case tea.KeyPressMsg:
		key, now := msg.String(), time.Now()
		if key == "ctrl+c" {
			c.quit = true
			return c, tea.Quit
		}
		if now.Before(c.from) {
			c.from = now.Add(choiceFence)
			return c, nil
		}
		if key == "esc" {
			key, c.m.on = "enter", len(c.Items)-1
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
	return c.m.layout(box(c.Title, b, c.m.frameW(), 0), keys)
}
