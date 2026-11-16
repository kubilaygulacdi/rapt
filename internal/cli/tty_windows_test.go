package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/sys/windows"
)

var kernel32 = windows.NewLazySystemDLL("kernel32.dll")

// privateConsole gives the test process a console of its own and returns
// it as a terminal of two files, CONIN$ and CONOUT$: the test binaries of
// packages run in parallel would share one. Run in a terminal, with stdout
// on the console, it uses that one. Without a console it fails, not skips:
// CI runs without -v, where a skip would go unseen.
func privateConsole(t *testing.T) split {
	t.Helper()
	var mode uint32
	if windows.GetConsoleMode(windows.Handle(os.Stdout.Fd()), &mode) != nil {
		kernel32.NewProc("FreeConsole").Call()
		if r, _, err := kernel32.NewProc("AllocConsole").Call(); r == 0 {
			t.Fatal("make a console:", err)
		}
	}
	open := func(name string) *os.File {
		f, err := os.OpenFile(name, os.O_RDWR, 0)
		if err != nil {
			t.Fatal("open the console:", err)
		}
		return f
	}
	return split{open("CONIN$"), open("CONOUT$")}
}

// typeKeys types s on the console as key presses (WriteConsoleInput).
func typeKeys(t *testing.T, in *os.File, s string) {
	t.Helper()
	type keyEvent struct { // INPUT_RECORD with a KEY_EVENT_RECORD
		typ                    uint16
		_                      uint16
		down                   int32
		repeat, vk, scan, char uint16
		state                  uint32
	}
	var evs []keyEvent
	for _, c := range utf16.Encode([]rune(s)) {
		vk := map[uint16]uint16{'\r': 0x0d, '-': 0xbd}[c]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			vk = uint16(strings.ToUpper(string(rune(c)))[0])
		}
		evs = append(evs, keyEvent{typ: 1, down: 1, repeat: 1, vk: vk, char: c})
	}
	var n uint32
	if r, _, err := kernel32.NewProc("WriteConsoleInputW").Call(in.Fd(), uintptr(unsafe.Pointer(&evs[0])), uintptr(len(evs)), uintptr(unsafe.Pointer(&n))); r == 0 {
		t.Fatal("type on the console:", err)
	}
}

// oneKey quits on the first key press, which it sends.
type oneKey chan string

func (k oneKey) Init() tea.Cmd  { return nil }
func (k oneKey) View() tea.View { return tea.NewView("press y") }
func (k oneKey) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m, ok := msg.(tea.KeyPressMsg); ok {
		select { // a y typed before the console was raw comes too
		case k <- m.String():
		default:
		}
		return k, tea.Quit
	}
	return k, nil
}

// TestConsoleGate, on a real console as the Windows gate opens it: lines
// are laid out to the console's width; drain discards a line typed ahead, so only what is typed after it is read,
// with line input; and the inbox's Bubble Tea, on the console's files, gets
// a one-key y without Enter (raw mode).
func TestConsoleGate(t *testing.T) {
	term := privateConsole(t)
	if err := windows.SetConsoleMode(windows.Handle(term.in.Fd()), windows.ENABLE_LINE_INPUT|windows.ENABLE_ECHO_INPUT|windows.ENABLE_PROCESSED_INPUT); err != nil {
		t.Fatal(err)
	}
	within := func(what string, c <-chan string) string {
		t.Helper()
		select {
		case s := <-c:
			return s
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: timed out", what)
		}
		return ""
	}

	var info windows.ConsoleScreenBufferInfo
	if err := windows.GetConsoleScreenBufferInfo(windows.Handle(term.out.Fd()), &info); err != nil {
		t.Fatal(err)
	}
	if got, want := width(term), int(info.Window.Right-info.Window.Left)+1; got != want {
		t.Errorf("width = %d, want the console's %d", got, want)
	}

	typeKeys(t, term.in, "T-early\r")
	in := bufio.NewReader(term)
	if err := drain(term, in); err != nil {
		t.Fatal(err)
	}
	typeKeys(t, term.in, "T-late\r")
	lines := make(chan string, 1)
	go func() { l, _ := in.ReadString('\n'); lines <- l }()
	if line := within("read a line", lines); strings.TrimSpace(line) != "T-late" {
		t.Errorf("after drain, the console read %q, want the line typed after it", line)
	}

	keys := make(oneKey, 1)
	done := make(chan string, 1)
	go func() {
		_, err := tea.NewProgram(keys, append(teaIO(term), tea.WithContext(context.Background()))...).Run()
		done <- fmt.Sprint(err)
	}()
	tick := time.NewTicker(100 * time.Millisecond) // until Bubble Tea has made the console raw
	defer tick.Stop()
	got := ""
	for deadline := time.After(10 * time.Second); got == ""; {
		select {
		case got = <-keys:
		case <-tick.C:
			typeKeys(t, term.in, "y")
		case <-deadline:
			t.Fatal("Bubble Tea got no key: the console is not raw")
		}
	}
	if got != "y" {
		t.Errorf("Bubble Tea got %q, want y", got)
	}
	if err := within("quit", done); err != "<nil>" {
		t.Errorf("Bubble Tea: %s", err)
	}
}
