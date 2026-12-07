package pane

import (
	"fmt"
	"image/color"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/term"
	"github.com/kubilaygulacdi/rapt/internal/testhome"
)

// With RAPT_TEST_HEXECHO set, the test binary is the child: it prints the
// variable's value (mode switches, then "ready"), then every byte it reads
// as hex.
func TestMain(m *testing.M) {
	if setup, ok := os.LookupEnv("RAPT_TEST_HEXECHO"); ok {
		fmt.Print(setup)
		buf := make([]byte, 1024)
		for {
			n, err := os.Stdin.Read(buf)
			for _, b := range buf[:n] {
				fmt.Printf("%02x ", b)
			}
			if err != nil {
				return
			}
		}
	}
	os.Exit(testhome.Run(m)) // never the real home
}

func hexEcho(t *testing.T, setup string, cols, rows int) (*Model, *term.Session) {
	t.Helper()
	s, err := term.Start(term.Config{
		Argv: []string{"sh", "-c", `stty raw -echo && exec "$0"`, os.Args[0]},
		Env:  append(os.Environ(), "RAPT_TEST_HEXECHO="+setup+"ready\r\n"),
		Cols: cols, Rows: rows,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	m := New(s)
	waitFor(t, func() bool { return strings.Contains(text(m), "ready") }, "ready")
	return m, s
}

// text is the pane's view without styles.
func text(m *Model) string { return ansi.Strip(m.View().Content) }

// received is what the hex-echo child has read so far, as hex bytes.
func received(m *Model) string {
	all := strings.ReplaceAll(text(m), "\n", "")
	return strings.Join(strings.Fields(all[strings.Index(all, "ready")+len("ready"):]), " ")
}

func waitFor(t *testing.T, ok func() bool, what string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("never got %s", what)
		}
	}
}

func TestInputPassthrough(t *testing.T) {
	mouse := "\x1b[?1000h\x1b[?1006h"
	tests := []struct {
		name  string
		setup string
		msg   tea.Msg
		want  string
	}{
		{"ctrl+up", "", tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModCtrl}, "1b 5b 31 3b 35 41"},
		{"shift+enter", "", tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift}, "1b 0d"},
		{"esc", "", tea.KeyPressMsg{Code: tea.KeyEscape}, "1b"},
		{"up, app cursor", "\x1b[?1h", tea.KeyPressMsg{Code: tea.KeyUp}, "1b 4f 41"},
		{"paste, bracketed", "\x1b[?2004h", tea.PasteMsg{Content: "a\nb"}, "1b 5b 32 30 30 7e 61 0d 62 1b 5b 32 30 31 7e"},
		{"paste, plain", "", tea.PasteMsg{Content: "a\nb"}, "61 0d 62"},
		{"wheel, child has the mouse", mouse, tea.MouseWheelMsg{X: 2, Y: 1, Button: tea.MouseWheelUp}, "1b 5b 3c 36 34 3b 33 3b 32 4d"},
		{"click, child has the mouse", mouse, tea.MouseClickMsg{Button: tea.MouseLeft}, "1b 5b 3c 30 3b 31 3b 31 4d"},
		{"click, child has no mouse", "", tea.MouseClickMsg{Button: tea.MouseLeft}, ""},
		{"wheel on the alt screen sends arrows", "\x1b[?1049h", tea.MouseWheelMsg{Button: tea.MouseWheelDown}, "1b 5b 42 1b 5b 42 1b 5b 42"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, _ := hexEcho(t, tt.setup, 30, 10)
			m.Update(tt.msg)
			m.Update(tea.KeyPressMsg{Code: 'z', Text: "z"}) // a marker: everything before it has arrived
			want := strings.TrimSpace(tt.want + " 7a")
			waitFor(t, func() bool { return strings.HasSuffix(received(m), "7a") }, "the marker")
			if got := received(m); got != want {
				t.Errorf("child read %q, want %q", got, want)
			}
		})
	}
}

func TestBlurredPaneSendsNothing(t *testing.T) {
	m, _ := hexEcho(t, "", 30, 10)
	m.Blur()
	m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if m.View().Cursor != nil {
		t.Error("a blurred pane shows a cursor")
	}
	m.Focus()
	m.Update(tea.KeyPressMsg{Code: 'z', Text: "z"})
	waitFor(t, func() bool { return strings.HasSuffix(received(m), "7a") }, "the marker")
	if got := received(m); got != "7a" {
		t.Errorf("child read %q, want only the marker", got)
	}
}

func TestScrollback(t *testing.T) {
	var lines strings.Builder
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&lines, "l%d\r\n", i)
	}
	m, _ := hexEcho(t, lines.String(), 30, 5)
	firstRow := func() string { return strings.TrimSpace(strings.SplitN(text(m), "\n", 2)[0]) }
	live := firstRow()
	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	if got := firstRow(); got == live || m.View().Cursor != nil {
		t.Fatalf("after the wheel the top row is %q (live %q), cursor %v", got, live, m.View().Cursor)
	}
	for range 20 {
		m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp, Mod: tea.ModShift})
	}
	if got := firstRow(); got != "l1" {
		t.Errorf("scrolled to the top, the top row is %q, want l1", got)
	}
	m.Update(tea.KeyPressMsg{Code: 'z', Text: "z"}) // typing returns to the live screen
	if got := firstRow(); got != live {
		t.Errorf("after typing the top row is %q, want the live %q", got, live)
	}
	if m.View().Cursor == nil {
		t.Error("the live screen has no cursor")
	}
}

func TestResizeFollowsBox(t *testing.T) {
	m, s := hexEcho(t, "", 30, 10)
	m.SetSize(50, 12)
	if c, r := s.Emulator().Size(); c != 50 || r != 12 {
		t.Errorf("emulator is %dx%d, want 50x12", c, r)
	}
	lines := strings.Split(text(m), "\n")
	if len(lines) != 12 || len(lines[0]) != 50 {
		t.Errorf("view is %d lines of %d columns, want 12 of 50", len(lines), len(lines[0]))
	}
}

func TestViewMouseMode(t *testing.T) {
	m, _ := hexEcho(t, "\x1b[?1003h", 30, 10)
	if got := m.View().MouseMode; got != tea.MouseModeAllMotion {
		t.Errorf("MouseMode = %v with a child in any-motion mode", got)
	}
}

func TestWriteLine(t *testing.T) {
	red := ansi.BasicColor(1)
	cells := []term.Cell{
		{Content: "r", Width: 1, Fg: red}, {Content: "e", Width: 1, Fg: red},
		{Content: " ", Width: 1}, {Content: "漢", Width: 2}, {Content: "", Width: 0},
		{Content: "x", Width: 1, Attrs: term.Bold | term.Underline, Bg: color.RGBA{1, 2, 3, 255}},
	}
	tests := []struct {
		w    int
		want string
	}{
		{8, "\x1b[m\x1b[31mre\x1b[m 漢\x1b[m\x1b[1;4;48;2;1;2;3mx\x1b[m  "},
		{3, "\x1b[m\x1b[31mre\x1b[m "}, // the wide rune does not fit
		{0, ""},
	}
	for _, tt := range tests {
		var b strings.Builder
		writeLine(&b, cells, tt.w)
		if got := b.String(); got != tt.want {
			t.Errorf("writeLine(w=%d) = %q, want %q", tt.w, got, tt.want)
		}
	}
}

// BenchmarkRender measures one full frame of a busy 120×40 pane, which
// Bubble Tea draws at most 60 times a second.
func BenchmarkRender(b *testing.B) {
	e := term.NewVT(120, 40, io.Discard)
	defer e.Close()
	for i := range 200 {
		fmt.Fprintf(e, "\x1b[3%dm%04d\x1b[m \x1b[1mbold\x1b[22m %s \x1b[38;2;200;100;0m漢字\x1b[m\r\n", i%8, i, strings.Repeat("text ", 18))
	}
	for b.Loop() {
		var s strings.Builder
		for y := range 40 {
			writeLine(&s, e.Line(y), 120)
		}
	}
	b.ReportMetric(60*b.Elapsed().Seconds()/float64(b.N)*100, "%core-at-60fps")
}

func TestInputDropped(t *testing.T) {
	// The child stops reading: keys fill its PTY, then the input queue.
	s, err := term.Start(term.Config{Argv: []string{"sh", "-c", "stty raw -echo; exec sleep 60"}, Env: os.Environ()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	m := New(s)
	paste := tea.PasteMsg{Content: strings.Repeat("x", 4096)}
	got := make(chan tea.Msg, 1)
	go func() {
		for range 10000 {
			if cmd := m.Update(paste); cmd != nil {
				got <- cmd()
				return
			}
		}
		got <- nil
	}()
	select {
	case msg := <-got:
		if d, ok := msg.(DroppedMsg); !ok || d.Session != s {
			t.Fatalf("Update returned %#v, want a DroppedMsg", msg)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Update blocked on a child that does not read")
	}
}
