package cli

import (
	"github.com/kubilaygulacdi/rapt/internal/message"

	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// split is a terminal of two files, as rapt's Windows console is: its
// input and its screen.
type split struct{ in, out *os.File }

func (s split) Read(p []byte) (int, error)  { return s.in.Read(p) }
func (s split) Write(p []byte) (int, error) { return s.out.Write(p) }
func (s split) Close() error                { return nil }
func (s split) Files() (in, out *os.File)   { return s.in, s.out }

// TestReadDraft: a --file saved with CRLF line ends, as by a Windows editor
// or PowerShell, becomes LF before the gate shows it; a lone CR stays, for
// the body check to refuse.
func TestReadDraft(t *testing.T) {
	for _, tt := range []struct{ file, want string }{
		{"# Hi\r\n\r\nText.\r\n", "# Hi\n\nText.\n"},
		{"# Hi\r\nText.", "# Hi\nText.\n"},
		{"# Hi\n\n", "# Hi\n\n"},
		{"# Hi\rText.\n", "# Hi\rText.\n"},
	} {
		p := filepath.Join(t.TempDir(), "draft.md")
		if err := os.WriteFile(p, []byte(tt.file), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := readDraft(p); got != tt.want || err != nil {
			t.Errorf("readDraft(%q) = %q, %v; want %q", tt.file, got, err, tt.want)
		}
	}
}

// TestProgram: $EDITOR and $PAGER run with sh on Unix, as before, and on
// Windows, which has no sh, split by its command-line rules and run
// directly; the file goes last. Without $EDITOR, Windows uses notepad.
func TestProgram(t *testing.T) {
	win := runtime.GOOS == "windows"
	for _, tt := range []struct {
		prog          string
		file          []string
		unix, windows []string
	}{
		{"vi", []string{"/d/x.md"}, []string{"sh", "-c", `vi "$1"`, "sh", "/d/x.md"}, []string{"vi", "/d/x.md"}},
		{"less -R", nil, []string{"sh", "-c", "less -R", "sh"}, []string{"less", "-R"}},
		{`"C:\Program Files\Ed\ed.exe" --wait`, []string{`C:\d\x.md`},
			[]string{"sh", "-c", `"C:\Program Files\Ed\ed.exe" --wait "$1"`, "sh", `C:\d\x.md`},
			[]string{`C:\Program Files\Ed\ed.exe`, "--wait", `C:\d\x.md`}},
	} {
		want := tt.unix
		if win {
			want = tt.windows
		}
		if cmd, err := program(context.Background(), tt.prog, tt.file...); err != nil || !slices.Equal(cmd.Args, want) {
			t.Errorf("program(%q, %q): %v; want %q", tt.prog, tt.file, err, want)
		}
	}
	if _, err := program(context.Background(), "  "); win && err == nil {
		t.Error("a blank command ran")
	}
	if got, want := editor(Env{Getenv: func(string) string { return "" }}), map[bool]string{true: "notepad"}[win]; got != want {
		t.Errorf("without $EDITOR, the editor is %q, want %q", got, want)
	}
}

// TestEditorAndPager runs this test binary as $EDITOR and as $PAGER (see
// TestHelperProcess), with sh on Unix and without it on Windows: the
// editor's CRLF file comes back LF, the pager reads what show shows, and
// on a terminal of two files the editor reads the input one.
func TestEditorAndPager(t *testing.T) {
	self := `"` + os.Args[0] + `" -test.run=TestHelperProcess --`
	env := func(role string) Env {
		return Env{
			Stderr:  io.Discard,
			Getenv:  func(k string) string { return map[string]string{"EDITOR": self, "PAGER": self}[k] },
			Environ: func() []string { return append(os.Environ(), "RAPT_TEST_HELPER="+role) },
		}
	}
	var out bytes.Buffer
	term := fakeTTY{strings.NewReader(""), &out}
	got, err := edit(context.Background(), env("editor"), term, t.TempDir(), []byte("# Hi\n\nText.\n"))
	if want := "# Hi\n\nText.\nedited\n"; string(got) != want || err != nil {
		t.Errorf("edit = %q, %v; want %q", got, err, want)
	}
	if err := show(context.Background(), env("pager"), term, nil, "head", []byte("body\n"), message.Message{}, false, false, "prompt"); err != nil || !strings.Contains(out.String(), "paged ") {
		t.Errorf("show through $PAGER: %v; the terminal shows:\n%s", err, out.String())
	}
	// On a terminal of two files, the editor reads the input one.
	dir := t.TempDir()
	typed := filepath.Join(dir, "typed")
	if err := os.WriteFile(typed, []byte("typed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(typed)
	var screen *os.File
	if err == nil {
		defer in.Close()
		screen, err = os.Create(filepath.Join(dir, "screen"))
	}
	if err != nil {
		t.Fatal(err)
	}
	defer screen.Close()
	got, err = edit(context.Background(), env("editor"), split{in, screen}, dir, []byte("# Hi\n"))
	if want := "# Hi\ntyped\nedited\n"; string(got) != want || err != nil {
		t.Errorf("edit on a terminal of two files = %q, %v; want %q", got, err, want)
	}
}

// TestHelperProcess is the editor or pager of TestEditorAndPager.
func TestHelperProcess(t *testing.T) {
	switch os.Getenv("RAPT_TEST_HELPER") {
	case "editor": // appends what it reads and a line, saved with CRLF as notepad may
		p := os.Args[len(os.Args)-1]
		b, err := os.ReadFile(p)
		typed, _ := io.ReadAll(os.Stdin)
		if err == nil {
			err = os.WriteFile(p, []byte(strings.ReplaceAll(string(b)+string(typed)+"edited\n", "\n", "\r\n")), 0o600)
		}
		if err != nil {
			os.Exit(1)
		}
	case "pager":
		b, _ := io.ReadAll(os.Stdin)
		fmt.Printf("paged %d bytes\n", len(b))
	default:
		return
	}
	os.Exit(0)
}

// TestSplitTerminal: drain flushes the input file of a terminal of two
// files, as the Windows console is; on a pipe, which can't be flushed, that
// fails, and the gate stops.
func TestSplitTerminal(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if err := drain(split{r, w}, nil); err == nil {
		t.Error("drain did not flush the terminal's input file")
	}
	if in, out := ttyFiles(split{r, w}); in != r || out != w {
		t.Error("ttyFiles did not return the terminal's input and output")
	}
}
