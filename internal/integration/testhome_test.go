package integration

import (
	"os"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/testhome"
)

// TestMain runs the tests in a temp home, never the real one.
func TestMain(m *testing.M) { os.Exit(testhome.Run(m)) }
