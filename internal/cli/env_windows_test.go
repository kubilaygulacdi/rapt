package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRepoTopWindows: git prints C:/…; repoTop gives a Windows path, so a
// project install run in the repo's top has Root equal to Cwd.
func TestRepoTopWindows(t *testing.T) {
	dir := realTempDir(t)
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	top, err := repoTop(context.Background(), Env{}, sub)
	if err != nil || top != dir || strings.Contains(top, "/") {
		t.Errorf("repoTop = %q, %v; want %q", top, err, dir)
	}
	vars := map[string]string{"USERPROFILE": dir, "HOME": dir, "RAPT_HOME": filepath.Join(dir, "rapt")}
	c, err := claudeAt(context.Background(), Env{Getenv: func(k string) string { return vars[k] }}, "project", dir)
	if err != nil || c.Root != c.Cwd {
		t.Errorf("claudeAt in the repo's top: Root %q, Cwd %q, %v", c.Root, c.Cwd, err)
	}
}
