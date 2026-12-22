package update

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestWatch: another rapt in this one's place is reported once; an
// unchanged one, however new its file looks, never.
func TestWatch(t *testing.T) {
	old := VersionAt
	t.Cleanup(func() { VersionAt = old })
	// A fake rapt's content is its version, "+" and more of it, or "dev".
	VersionAt = func(p string) (string, error) {
		b, err := os.ReadFile(p)
		if len(b) == 0 {
			return "", errors.Join(err, errors.New("no rapt"))
		}
		if v, _, _ := strings.Cut(string(b), "+"); IsRelease(v) {
			return v, nil
		}
		return "", nil
	}
	type step struct {
		do   func(t *testing.T, exe string)
		to   string
		told bool
	}
	replace := func(content, goos string) func(*testing.T, string) {
		return func(t *testing.T, exe string) {
			if err := Replace(exe, []byte(content), goos); err != nil {
				t.Fatal(err)
			}
		}
	}
	nothing := func(*testing.T, string) {}
	remove := func(t *testing.T, exe string) { os.Remove(exe) }
	write := func(content string) func(*testing.T, string) {
		return func(t *testing.T, exe string) {
			if err := os.WriteFile(exe, []byte(content), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, tt := range map[string]struct {
		current, content string
		steps            []step
	}{
		"unchanged": {"v0.1.1", "v0.1.1", []step{{nothing, "", false}, {nothing, "", false}}},
		"updated, then again": {"v0.1.1", "v0.1.1", []step{
			{replace("v0.1.2", "linux"), "v0.1.2", true}, {nothing, "", false}, {replace("v0.1.3", "linux"), "v0.1.3", true}, {nothing, "", false}}},
		"on Windows":      {"v0.1.1", "v0.1.1", []step{{replace("v0.1.2", "windows"), "v0.1.2", true}, {nothing, "", false}}},
		"older installed": {"v0.1.1", "v0.1.1", []step{{replace("v0.1.0", "linux"), "v0.1.0", true}}},
		"touched": {"v0.1.1", "v0.1.1", []step{{func(t *testing.T, exe string) {
			at := time.Now().Add(time.Hour)
			if err := os.Chtimes(exe, at, at); err != nil {
				t.Fatal(err)
			}
		}, "", false}}},
		"same release again":      {"v0.1.1", "v0.1.1", []step{{replace("v0.1.1", "linux"), "", false}, {replace("v0.1.2", "linux"), "v0.1.2", true}}},
		"same release, re-signed": {"v0.1.1", "v0.1.1", []step{{replace("v0.1.1+signature", "linux"), "", false}}},
		"put back":                {"v0.1.1", "v0.1.1", []step{{replace("v0.1.2", "linux"), "v0.1.2", true}, {replace("v0.1.1", "linux"), "", false}}},
		"dev build again":         {"dev", "dev1", []step{{write("dev1"), "", false}, {write("dev2"), "", true}, {nothing, "", false}}},
		"dev build to a release":  {"dev", "dev1", []step{{replace("v0.1.2", "linux"), "v0.1.2", true}}},
		"gone, then new":          {"v0.1.1", "v0.1.1", []step{{remove, "", false}, {write(""), "", false}, {write("v0.1.2"), "v0.1.2", true}}},
	} {
		t.Run(name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), "rapt")
			write(tt.content)(t, exe)
			w := NewWatch(exe, tt.current)
			<-w.ready
			for i, s := range tt.steps {
				s.do(t, exe)
				if to, told := w.Replaced(); to != s.to || told != s.told {
					t.Errorf("step %d: %q, %v; want %q, %v", i+1, to, told, s.to, s.told)
				}
			}
		})
	}
}

// TestWatchSymlink: a package manager keeps each version in a folder of
// its own and moves a symlink. Started keeps the symlink, so the new one
// counts; a rapt started at its own folder is unchanged, and starts again
// as it was.
func TestWatchSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need a right there")
	}
	old := VersionAt
	t.Cleanup(func() { VersionAt = old })
	VersionAt = func(string) (string, error) { return "v0.1.2", nil }
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	next, link := filepath.Join(dir, "next"), filepath.Join(dir, "rapt")
	if err := errors.Join(os.WriteFile(next, []byte("v0.1.2"), 0o755), os.Symlink(exe, link)); err != nil {
		t.Fatal(err)
	}
	if got, err := Started(link); got != link || err != nil {
		t.Fatalf("Started(symlink) = %q, %v", got, err)
	}
	for _, arg0 := range []string{next, "no-such-rapt", ""} {
		if got, err := Started(arg0); got != exe || err != nil {
			t.Errorf("Started(%q) = %q, %v; want %q", arg0, got, err, exe)
		}
	}
	t.Setenv("PATH", dir)
	if got, _ := Started("rapt"); got != link {
		t.Errorf("Started(rapt on PATH) = %q", got)
	}
	linked, own := NewWatch(link, "v0.1.1"), NewWatch(exe, "v0.1.1")
	<-linked.ready
	if err := errors.Join(os.Remove(link), os.Symlink(next, link)); err != nil {
		t.Fatal(err)
	}
	if to, ok := linked.Replaced(); to != "v0.1.2" || !ok {
		t.Errorf("a moved symlink: %q, %v", to, ok)
	}
	if _, ok := own.Replaced(); ok {
		t.Error("the old version's own path counts as replaced")
	}
}

// TestVersionAt reads the version of real binaries, never running them.
func TestVersionAt(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	dir := t.TempDir()
	run := func(name string, args ...string) {
		t.Helper()
		c := exec.Command(name, args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=true", "GOWORK=off", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}
	main := filepath.Join(dir, "cmd", "rapt")
	if err := errors.Join(os.MkdirAll(main, 0o755), os.MkdirAll(filepath.Join(dir, "cmd", "other"), 0o755),
		os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module github.com/kubilaygulacdi/rapt\n\ngo 1.27\n"), 0o644),
		os.WriteFile(filepath.Join(main, "main.go"), []byte("package main\n\nfunc main() { panic(\"run\") }\n"), 0o644),
		os.WriteFile(filepath.Join(dir, "cmd", "other", "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644)); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	at := func(name string) string { return filepath.Join(out, name) }
	run("git", "init", "-q")
	run("git", "add", ".")
	run("git", "-c", "user.name=Ada", "-c", "user.email=ada@example.com", "commit", "-q", "-m", "x")
	run("git", "tag", "v0.1.2")
	run("go", "build", "-trimpath", "-ldflags=-s -w", "-o", at("release"), "./cmd/rapt")
	run("go", "build", "-o", at("other"), "./cmd/other")
	if err := os.WriteFile(filepath.Join(dir, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("go", "build", "-o", at("dirty"), "./cmd/rapt")
	if err := os.WriteFile(at("script"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"release": "v0.1.2", "dirty": ""} {
		if v, err := VersionAt(at(name)); v != want || err != nil {
			t.Errorf("%s: %q, %v; want %q", name, v, err, want)
		}
	}
	for _, name := range []string{"other", "script", "none"} {
		if v, err := VersionAt(at(name)); err == nil {
			t.Errorf("%s counts as rapt %q", name, v)
		}
	}
}
