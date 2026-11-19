package flow

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// Item is what a delivered answer says to one question, as rapt_known and
// 'rapt known' show it: copied from the messages, never summarised.
type Item struct {
	Q        int
	Question string // the **Q<n>.** line's text; "" if no valid message of the thread asks it
	Status   string // answered, not_found, by_human or needs_human, as the **A<n>.** line says
	// Answer is the **A<n>.** line's text after its status, then the lines
	// under it as written (indented text, a Sources or a Detail block), up
	// to the next **A<n>.** line or "## " section.
	Answer string
}

// Items is what answer, a valid answer, says to each question, in its
// order, each question's text from asked, the thread's valid messages.
func Items(answer message.Message, asked []message.Message) []Item {
	qs := map[int]string{}
	for _, m := range asked {
		if m.Kind != message.KindRequest && m.Kind != message.KindFollowup {
			continue
		}
		for l := range strings.Lines(m.Body) {
			if q := qText.FindStringSubmatch(strings.TrimSuffix(l, "\n")); q != nil {
				n, _ := strconv.Atoi(q[1])
				qs[n] = q[2]
			}
		}
	}
	var out []Item
	in := false
	for l := range strings.Lines(answer.Body) {
		l = strings.TrimSuffix(l, "\n")
		if a := aText.FindStringSubmatch(l); a != nil {
			n, _ := strconv.Atoi(a[1])
			out, in = append(out, Item{Q: n, Question: qs[n], Status: a[2], Answer: strings.TrimRight(a[3], " \t")}), true
		} else if strings.HasPrefix(l, "## ") {
			in = false
		} else if in {
			out[len(out)-1].Answer += "\n" + l
		}
	}
	for i := range out {
		out[i].Answer = strings.TrimRight(out[i].Answer, " \t\n")
	}
	return out
}

// Has reports whether the item's question or answer holds word, case aside.
func (it Item) Has(word string) bool {
	w := strings.ToLower(word)
	return strings.Contains(strings.ToLower(it.Question), w) || strings.Contains(strings.ToLower(it.Answer), w)
}

// Word is the item's status in plain words, "" for answered; from names
// who answered a by_human one.
func (it Item) Word(from string) string {
	w := status[it.Status]
	if it.Status == "by_human" {
		w += from
	}
	return w
}

// Line is the item on one line for a person: the thread's title, the
// answer's age, then Short.
func (it Item) Line(title, age, from string) string {
	return fmt.Sprintf("%s · %s · %s", short(title, 30), age, it.Short(from))
}

// Short is the item's question in short and its answer's first sentence.
func (it Item) Short(from string) string {
	var first string
	for _, l := range strings.Split(it.Answer, "\n") {
		if first = strings.TrimSpace(l); first != "" {
			break
		}
	}
	first, _ = sentence(first)
	a := short(first, shortA/2)
	if w := it.Word(from); w != "" {
		a = strings.TrimSuffix(w+": "+a, ": ")
	}
	q, _ := sentence(it.Question)
	return fmt.Sprintf("Q%d %s → %s", it.Q, short(q, shortQ), a)
}

// Title is the "# " line a valid message's body starts with, without "# ".
func Title(m message.Message) string { return title(m) }

// Age is d, how long ago something happened, short: "5m ago", "3h ago", "4d ago".
func Age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd ago", int(d/(24*time.Hour)))
}
