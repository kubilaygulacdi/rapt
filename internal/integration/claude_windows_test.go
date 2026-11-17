package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestInstallNativeWindows: on Windows itself, with real temp paths, an
// install writes rules that name rapt's directories in //c/… form, status
// finds them and the MCP server, and a project install is refused below
// the repo's root but not at the root typed in another case.
func TestInstallNativeWindows(t *testing.T) {
	c, _ := fakeClaude(t, "project")
	c.GOOS = "windows"
	r := c.rule(c.Rapt.Config)
	if len(r) < 4 || r[:2] != "//" || r[2] < 'a' || r[2] > 'z' || r[3] != '/' || strings.Contains(r, `\`) {
		t.Fatalf("the rule form of %s is %s", c.Rapt.Config, r)
	}
	apply(t, plan(t, c, true, `"Read(`+r+`/**)"`, "Note: "+NoSandbox))
	checks, _ := c.Status()
	if !checks[0].OK || !checks[1].OK || checks[2].OK || !checks[3].OK || !checks[4].OK {
		t.Errorf("status after install: %+v", checks)
	}

	c.Cwd = filepath.Join(c.Root, "sub")
	if err := os.MkdirAll(c.Cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := c.check(); err == nil || !strings.Contains(err.Error(), "run this in "+c.Root) {
		t.Errorf("a project install below the root: %v", err)
	}
	c.Cwd = strings.ToLower(c.Root)
	if err := c.check(); err != nil {
		t.Errorf("a project install at the root, typed in lower case: %v", err)
	}
	n := 0
	for _, st := range c.settings() {
		if strings.EqualFold(st.file, c.Settings()) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("status reads %s %d times with the root typed in lower case", c.Settings(), n)
	}
}
