package inbox

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// TestBarAt (review of #29): a click presses a button only inside the bar
// and only on a button wholly on screen; a bar wider than its box is cut to
// w-1 columns and "…".
func TestBarAt(t *testing.T) {
	b := bar{{"[ Send ]", "a"}, {" ", ""}, {"[ Back ]", "q"}, {" a approve", ""}} // 27 columns
	for _, c := range []struct {
		x, w int
		want string
	}{
		{-1, 80, ""}, // left of the box: never the first button
		{0, 80, "a"}, {7, 80, "a"}, {8, 80, ""}, {9, 80, "q"}, {16, 80, "q"}, {17, 80, ""}, {26, 80, ""},
		{80, 80, ""},
		{9, 18, "q"}, // cut to "[ Send ] [ Back ]…": Back still whole
		{9, 17, ""},  // cut to "[ Send ] [ Back …": Back cut
		{16, 17, ""}, // on the "…"
		{3, 8, ""},   // Send cut too
		{3, 9, "a"},
	} {
		if got := b.at(c.x, c.w); got != c.want {
			t.Errorf("at(%d) in %d columns = %q, want %q", c.x, c.w, got, c.want)
		}
	}
}

// TestConfirmBar (review of #29): deliver's confirm line asks, in plain
// words, "y / n", and has [ Yes ] and [ No ] once the terminal answered
// its query, and only if both fit; else it has no buttons, and the keys
// still work. Approve's last line, under its dialog, has no button at all.
func TestConfirmBar(t *testing.T) {
	keys := func(b bar, w int) (out string) {
		for x := -2; x < w+2; x++ {
			out += b.at(x, w)
		}
		return out
	}
	for _, g := range []struct {
		g   *gate
		ask string
	}{
		{&gate{deliver: true, mode: confirming, to: "Bora", ans: flow.Msg{Msg: message.Message{Thread: "T-7f3k9q", Seq: 2, From: "bora"}}}, "Deliver this answer from Bora to your Claude? y / n"},
	} {
		ask := g.ask
		for _, c := range []struct {
			answered bool
			w        int
			line     string
			keys     string // the keys of every column, in order
		}{
			{false, 120, ask + " …", ""},
			{true, 120, ask + "  [ Yes ] [ No ]", "yyyyyyynnnnnn"},
			{true, len(ask) + 16, ask + "  [ Yes ] [ No ]", "yyyyyyynnnnnn"},
			{true, len(ask) + 15, ask, ""},
			{true, len(ask), ask, ""},
		} {
			b := g.g.bar(c.answered, c.w)
			if b.String() != c.line || keys(b, c.w) != c.keys {
				t.Errorf("answered %v, %d columns: %q with keys %q, want %q with %q", c.answered, c.w, b.String(), keys(b, c.w), c.line, c.keys)
			}
			if shown := ansi.Truncate(b.String(), c.w, "…"); c.keys != "" && !strings.HasSuffix(shown, "[ No ]") {
				t.Errorf("%d columns show %q: a button with a key is cut", c.w, shown)
			}
		}
	}
	for _, answered := range []bool{false, true} {
		for _, w := range []int{120, 71, 30} {
			if b := (&gate{mode: confirming, to: "Bora (core-api)"}).bar(answered, w); keys(b, w) != "" {
				t.Errorf("approve's last line, answered %v, %d columns, has buttons: %q", answered, w, b.String())
			}
		}
	}
}

// TestGateBarNeverSends: no button on a gate screen's bar sends or
// delivers while it reads: Approve and Deliver are in the actions menu,
// then [ Yes ] on the confirm line.
func TestGateBarNeverSends(t *testing.T) {
	for _, g := range []*gate{{}, {full: true}, {deliver: true}, {deliver: true, full: true}} {
		for x := range 120 {
			if k := g.bar(true, 120).at(x, 120); k == "a" || k == "d" || k == "y" {
				t.Errorf("gate %+v: column %d presses %s: %q", *g, x, k, g.bar(true, 120).String())
			}
		}
	}
}

// TestOwners: the confirm line names everyone a message reaches: one
// owner, two, or the first and how many others.
func TestOwners(t *testing.T) {
	name := func(h string) string { return strings.ToUpper(h[:1]) + h[1:] }
	for _, c := range []struct {
		handles []string
		want    string
	}{
		{[]string{"bora"}, "Bora"},
		{[]string{"bora", "cem"}, "Bora and Cem"},
		{[]string{"bora", "cem", "dan"}, "Bora and 2 others"},
	} {
		if got := owners(c.handles, name); got != c.want {
			t.Errorf("%v: %q, want %q", c.handles, got, c.want)
		}
	}
}

// TestRecipients: the confirm line names who receives my draft: the
// project's owners, all of them, for the thread's opener, whether it opens
// the thread or replies in it; the opener for an owner's reply or answer,
// with the project the opener wrote from, if its message names one.
func TestRecipients(t *testing.T) {
	name := func(h string) string { return strings.ToUpper(h[:1]) + h[1:] }
	to := message.To{Project: "core-api", Owners: []string{"bora", "cem"}}
	open := message.Message{Kind: message.KindDocument, Seq: 1, From: "ada", To: to}
	fromWeb := open
	fromWeb.Ref = message.Ref{Project: "checkout-web", Commit: "abc"}
	for _, c := range []struct {
		name string
		m    message.Message
		req  message.Message
		want string
	}{
		{"the opener's new thread", open, message.Message{}, "Bora and Cem (core-api)"},
		{"the opener's new thread, read back", open, open, "Bora and Cem (core-api)"},
		{"an owner's reply", message.Message{Kind: message.KindDocument, Seq: 2, From: "bora", To: to}, fromWeb, "Ada (checkout-web)"},
		{"an owner's reply, the opener in no repo", message.Message{Kind: message.KindDocument, Seq: 2, From: "bora", To: to}, open, "Ada"},
		{"the opener's reply", message.Message{Kind: message.KindDocument, Seq: 3, From: "ada", To: to}, open, "Bora and Cem (core-api)"},
		{"an owner's answer", message.Message{Kind: message.KindAnswer, Seq: 2, From: "cem", To: to}, message.Message{Kind: message.KindRequest, From: "ada", To: to}, "Ada"},
		{"no owners", message.Message{Kind: message.KindNote, Seq: 2, From: "ada", To: message.To{Project: "core-api"}}, message.Message{From: "ada"}, "core-api"},
	} {
		if got := recipients(c.m, c.req, name); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// TestGateBarWant: while Approve or Deliver waits for the text to be read
// (want), no menu opens, and the gate's last line names none: it says to
// read to the end; otherwise it says how to open the menu.
func TestGateBarWant(t *testing.T) {
	for _, c := range []struct {
		g    *gate
		want string
	}{
		{&gate{}, "  right-click or m: approve, edit, delete"},
		{&gate{deliver: true}, "  right-click or m: deliver"},
		{&gate{want: true}, "  read to the end to go on"},
		{&gate{deliver: true, want: true}, "  read to the end to go on"},
	} {
		l := c.g.bar(true, 160).String()
		if !strings.HasSuffix(l, c.want) || c.g.want && strings.Contains(l, "right-click") {
			t.Errorf("deliver %v, want %v: %q", c.g.deliver, c.g.want, l)
		}
	}
}
