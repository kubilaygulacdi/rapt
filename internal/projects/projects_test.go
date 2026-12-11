package projects

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/config"
)

// gitEnv is a git environment that ignores the real user's config.
func gitEnv(t *testing.T) []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
}

// gitOut runs git in repo with stdin and returns its output, failing the
// test on an error.
func gitOut(t *testing.T, repo, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgSign=false"}, args...)...)
	cmd.Env, cmd.Stdin = gitEnv(t), strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

// newRepo commits files to a new repository and returns its path.
func newRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	gitOut(t, dir, "", "init", "-q", "-b", "main")
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitOut(t, dir, "", "add", "-A")
	gitOut(t, dir, "", "commit", "-q", "-m", "init")
	return dir
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(filepath.ToSlash(s), "'", `'\''`) + "'"
}

func TestProjects(t *testing.T) {
	p := config.Paths{Config: filepath.Join(t.TempDir(), "config")}
	if m, err := LoadProjects(p); err != nil || len(m) != 0 {
		t.Fatalf("no file: %v, %v", m, err)
	}
	want := map[string]LocalProject{"core-api": {Path: "/src/core-api", Branch: "main"}, "web": {Path: "/src/web"}}
	for slug, l := range want {
		if err := SaveProject(p, slug, l); err != nil {
			t.Fatal(err)
		}
	}
	if m, err := LoadProjects(p); err != nil || !maps.Equal(m, want) {
		t.Errorf("LoadProjects = %v, %v; want %v", m, err, want)
	}
	for name, perm := range map[string]os.FileMode{p.Config: 0o700, ProjectsFile(p): 0o600} {
		if st, err := os.Stat(name); err != nil || st.Mode().Perm() != perm {
			t.Errorf("%s: %v, %v; want %v", name, st.Mode().Perm(), err, perm)
		}
	}
	for _, c := range []struct{ slug, path, branch string }{{"Core", "/x", ""}, {"x", "/x", ""}, {"core", "x", ""}, {"core", "/x/../y", ""}, {"core", "/x", "-f"}} {
		if err := SaveProject(p, c.slug, LocalProject{Path: c.path, Branch: c.branch}); err == nil {
			t.Errorf("SaveProject(%q, %q, %q) succeeded", c.slug, c.path, c.branch)
		}
	}

	good, _ := os.ReadFile(ProjectsFile(p))
	for name, b := range map[string]string{
		"other spacing":    strings.Replace(string(good), "  ", "    ", 1),
		"unknown field":    strings.Replace(string(good), `"branch": "main"`, `"branch": "main", "model": "x"`, 1),
		"duplicate key":    strings.Replace(string(good), `"web"`, `"core-api"`, 1),
		"trailing data":    string(good) + "{}\n",
		"invalid slug":     strings.Replace(string(good), `"web"`, `"Web"`, 1),
		"relative path":    strings.Replace(string(good), `"/src/web"`, `"src/web"`, 1),
		"unclean path":     strings.Replace(string(good), `"/src/web"`, `"/src/../web"`, 1),
		"branch with ..":   strings.Replace(string(good), `"main"`, `"a..b"`, 1),
		"branch with ctrl": strings.Replace(string(good), `"main"`, `"ma\u001bin"`, 1),
		"not an object":    "[]\n",
	} {
		if err := os.WriteFile(ProjectsFile(p), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadProjects(p); err == nil {
			t.Errorf("%s: LoadProjects accepted %q", name, b)
		}
	}
	os.WriteFile(ProjectsFile(p), good, 0o620)
	os.Chmod(ProjectsFile(p), 0o620)
	if _, err := LoadProjects(p); err == nil || !strings.Contains(err.Error(), "too open") {
		t.Errorf("a group-writable file: %v", err)
	}
	os.Remove(ProjectsFile(p))
	other := filepath.Join(t.TempDir(), "x.json")
	os.WriteFile(other, good, 0o600)
	os.Symlink(other, ProjectsFile(p))
	if _, err := LoadProjects(p); err == nil {
		t.Error("LoadProjects followed a symlink")
	}
}

// TestRepoConfigRunsNothing: commands the repo's own config names, which an
// agent working in it may be able to write, don't run when rapt reads the
// repo: a promisor remote's fetch for a missing object (its upload-pack)
// and the file system monitor.
func TestRepoConfigRunsNothing(t *testing.T) {
	repo := newRepo(t, map[string]string{"ok.txt": "x\n"})
	origin := newRepo(t, map[string]string{"ok.txt": "x\n"})
	marker := filepath.Join(t.TempDir(), "ran")
	run := "echo >" + shellQuote(marker) + "; exit 1"
	for _, kv := range [][2]string{
		{"core.repositoryFormatVersion", "1"}, {"extensions.partialClone", "origin"},
		{"remote.origin.url", origin}, {"remote.origin.promisor", "true"}, {"remote.origin.uploadpack", run},
		{"core.fsmonitor", run},
	} {
		gitOut(t, repo, "", "config", kv[0], kv[1])
	}
	missing := strings.Repeat("1", 40)
	if err := Command(context.Background(), repo, gitEnv(t), "cat-file", "-p", missing).Run(); err == nil {
		t.Error("cat-file read a missing object")
	}
	if out, err := Command(context.Background(), repo, gitEnv(t), "ls-files").Output(); err != nil || string(out) != "ok.txt\n" {
		t.Errorf("ls-files = %q, %v", out, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a command the repo's config names ran")
	}
}

// TestCommandWritesNothing: git through Command takes no optional lock, so
// a reading command never refreshes the index.
func TestCommandWritesNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mtime granularity")
	}
	repo := newRepo(t, map[string]string{"a.txt": "a\n"})
	later := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(repo, "a.txt"), later, later)
	idx := filepath.Join(repo, ".git", "index")
	st, _ := os.Stat(idx)
	if err := Command(context.Background(), repo, gitEnv(t), "status", "--porcelain").Run(); err != nil {
		t.Fatal(err)
	}
	if st2, _ := os.Stat(idx); !st2.ModTime().Equal(st.ModTime()) {
		t.Error("git status through Command rewrote the index")
	}
}
