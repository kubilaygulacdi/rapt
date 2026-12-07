package term

import (
	"os"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/testhome"
)

// TestMain runs the tests in a temp home, never the real one (on Unix,
// session_unix_test.go's TestMain does).
func TestMain(m *testing.M) { os.Exit(testhome.Run(m)) }
