package ccgate

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/testhome"
)

// TestMain runs the tests in a temp home, never the real one. Run with
// RAPT_FAKE_CLAUDE set, as 'plugin validate', the test binary is a fake
// claude (fakeClaude).
func TestMain(m *testing.M) {
	if dir := os.Getenv("RAPT_FAKE_CLAUDE"); dir != "" && len(os.Args) > 2 && os.Args[1] == "plugin" && os.Args[2] == "validate" {
		os.Exit(fakeClaude(dir, os.Args[1:]))
	}
	os.Exit(testhome.Run(m))
}

// fakeClaude is 'claude plugin validate', its directory dir: it appends
// its arguments to dir/log, waits dir/sleep's seconds, prints dir/out and
// exits with dir/exit's code (0 if none).
func fakeClaude(dir string, args []string) int {
	f, err := os.OpenFile(filepath.Join(dir, "log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		f.WriteString(strings.Join(args, " ") + "\n")
		f.Close()
	}
	if b, err := os.ReadFile(filepath.Join(dir, "sleep")); err == nil {
		s, _ := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
		time.Sleep(time.Duration(s * float64(time.Second)))
	}
	if b, err := os.ReadFile(filepath.Join(dir, "out")); err == nil {
		os.Stdout.Write(b)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "exit"))
	code, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return code
}
