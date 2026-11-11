package hub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kubilaygulacdi/poke/internal/config"
	"github.com/kubilaygulacdi/poke/internal/identity"
)

var ctx = context.Background()

func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("skipping: the hub integration tests need git on PATH")
	}
}

// person is one teammate: a poke home of their own, and a git setup hostile
// to poke (failing hooks, CRLF conversion, commit signing, GIT_DIR set) that
// poke must override.
func person(t *testing.T, handle string) Opts {
	t.Helper()
	home := t.TempDir()
	hooks := filepath.Join(home, "hooks")
	if err := os.Mkdir(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"pre-commit", "commit-msg", "pre-push", "post-checkout", "pre-rebase"} {
		writeFile(t, filepath.Join(hooks, h), "#!/bin/sh\nexit 1\n", 0o700)
	}
	gitconfig := filepath.Join(home, "gitconfig")
	writeFile(t, gitconfig, "[core]\n\thooksPath = "+hooks+"\n\tautocrlf = true\n[commit]\n\tgpgSign = true\n", 0o600)
	return Opts{
		Paths:  config.Paths{Config: filepath.Join(home, "config"), Data: filepath.Join(home, "data")},
		Handle: handle,
		Env: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=" + gitconfig, "GIT_DIR=" + filepath.Join(home, "elsewhere")},
	}
}

// newHub has ada init a hub in a new local bare repo, and bora join it.
func newHub(t *testing.T) (remote string, ada, bora *Git) {
	t.Helper()
	needGit(t)
	remote = filepath.Join(t.TempDir(), "team.git")
	ada, err := Init(ctx, person(t, "ada"), remote, "")
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	bora, err = Join(ctx, person(t, "bora"), remote)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	return remote, ada, bora
}

func writeFile(t *testing.T, name, data string, mode fs.FileMode) {
	t.Helper()
	if err := os.WriteFile(name, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

// gitOut runs git in dir with a plain config, for checks.
func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func add(t *testing.T, g *Git, files ...string) {
	t.Helper()
	m := map[string][]byte{}
	for _, f := range files {
		m[f] = []byte(g.opts.Handle + " wrote " + f + "\n")
	}
	if err := g.Add(ctx, m, "add "+strings.Join(files, " ")); err != nil {
		t.Fatalf("%s: Add(%v): %v", g.opts.Handle, files, err)
	}
}

// checkHistory checks that the hub's main is linear, with commits commits,
// and that the checkout is clean at the hub's tip.
func checkHistory(t *testing.T, remote string, commits int, checkouts ...*Git) {
	t.Helper()
	if merges := gitOut(t, remote, "rev-list", "--merges", "main"); merges != "" {
		t.Errorf("hub history has merges: %s", merges)
	}
	if n := gitOut(t, remote, "rev-list", "--count", "main"); n != fmt.Sprint(commits) {
		t.Errorf("hub has %s commits, want %d", n, commits)
	}
	tip := gitOut(t, remote, "rev-parse", "main")
	for _, g := range checkouts {
		if head := gitOut(t, g.dir, "rev-parse", "HEAD"); head != tip {
			t.Errorf("%s: checkout at %s, hub at %s", g.opts.Handle, head, tip)
		}
		if st := gitOut(t, g.dir, "status", "--porcelain"); st != "" {
			t.Errorf("%s: checkout not clean:\n%s", g.opts.Handle, st)
		}
	}
}

func TestInitJoin(t *testing.T) {
	remote, ada, bora := newHub(t)

	if _, err := os.Stat(filepath.Join(remote, "HEAD")); err != nil {
		t.Errorf("init did not create a bare repo: %v", err)
	}
	if err := identity.ValidHubID(ada.ID()); err != nil || bora.ID() != ada.ID() {
		t.Errorf("hub ids: ada %q (%v), bora %q", ada.ID(), err, bora.ID())
	}
	info, err := bora.Info()
	if err != nil || info.Poke != 1 || info.Name != "team" || !slices.Equal(info.Admins, []string{"ada"}) || info.Created.IsZero() {
		t.Errorf("bora's hub.json: %+v, %v", info, err)
	}
	a, _ := ada.Read("hub.json")
	if b, err := bora.Read("hub.json"); err != nil || !bytes.Equal(a, b) {
		t.Errorf("hub.json differs: ada %q, bora %q (%v)", a, b, err)
	}
	if got := gitOut(t, remote, "log", "--format=%an <%ae>|%cn <%ce>|%s", "main"); got != "ada <ada@users.poke.invalid>|ada <ada@users.poke.invalid>|hub: init" {
		t.Errorf("hub log = %q", got)
	}
	checkHistory(t, remote, 1, ada, bora)

	for path, want := range map[string]fs.FileMode{
		filepath.Dir(configFile(bora.opts.Paths)): fs.ModeDir | 0o700,
		bora.opts.Paths.Data:                      fs.ModeDir | 0o700,
		configFile(bora.opts.Paths):               0o600,
	} {
		if st, err := os.Stat(path); err != nil || st.Mode()&(fs.ModeDir|fs.ModePerm) != want {
			t.Errorf("%s: %v, want mode %v", path, st, want)
		}
	}
	again, err := Open(bora.opts)
	if err != nil || again.Config() != bora.Config() || again.Config().URL != remote || again.LastSync().IsZero() {
		t.Errorf("Open = %+v, %v; want %+v", again.Config(), err, bora.Config())
	}
}

func TestAddSync(t *testing.T) {
	remote, ada, bora := newHub(t)
	files := map[string][]byte{
		"people/ada.json":     []byte("{\r\n  \"crlf\": true\r\n}\n"), // bytes survive autocrlf=true
		"people/ada.json.sig": []byte("sig\n"),
	}
	if err := ada.Add(ctx, files, "register ada"); err != nil {
		t.Fatal(err)
	}
	before, _ := bora.Head(ctx)
	if err := bora.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := bora.Added(ctx, before); n != 2 || err != nil {
		t.Errorf("Added = %d, %v; want 2", n, err)
	}
	for p, want := range files {
		if got, err := bora.Read(p); err != nil || !bytes.Equal(got, want) {
			t.Errorf("bora.Read(%s) = %q, %v; want %q", p, got, err, want)
		}
	}
	if names, err := bora.List("people"); err != nil || !slices.Equal(names, []string{"ada.json", "ada.json.sig"}) {
		t.Errorf("List(people) = %q, %v", names, err)
	}
	if names, err := bora.List("projects"); names != nil || err != nil {
		t.Errorf("List(projects) = %q, %v; want empty", names, err)
	}
	if _, err := bora.Read("people/nobody.json"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Read(missing) = %v, want fs.ErrNotExist", err)
	}
	for _, p := range []string{".git/config", "../config/hub.json", "/etc/passwd"} {
		if _, err := bora.Read(p); err == nil {
			t.Errorf("Read(%q) succeeded", p)
		}
		if _, err := bora.List(p); err == nil {
			t.Errorf("List(%q) succeeded", p)
		}
	}

	for name, files := range map[string]map[string][]byte{
		"no files":  {},
		"git dir":   {".git/hooks/pre-commit": []byte("x")},
		"escape":    {"../x": []byte("x")},
		"one bad":   {"ok.json": []byte("x"), ".gitattributes": []byte("* text")},
		"too large": {"big.md": make([]byte, MaxFileSize+1)},
	} {
		if err := ada.Add(ctx, files, "bad"); err == nil {
			t.Errorf("Add(%s) succeeded", name)
		}
	}
	if err := ada.Add(ctx, map[string][]byte{"x": nil}, ""); err == nil {
		t.Error("Add with no message succeeded")
	}
	checkHistory(t, remote, 2, ada, bora)
}

// TestAddRebase forces the retry path: ada's checkout is behind when she
// adds, so her push is rejected, and she fetches, rebases and pushes again.
func TestAddRebase(t *testing.T) {
	remote, ada, bora := newHub(t)
	add(t, bora, "threads/b.md")
	add(t, ada, "threads/a.md")
	if n := ada.rejects.Load(); n != 1 {
		t.Errorf("ada's pushes rejected %d times, want 1", n)
	}
	checkHistory(t, remote, 3, ada)
	if got := gitOut(t, remote, "ls-tree", "-r", "--name-only", "main"); got != "hub.json\nthreads/a.md\nthreads/b.md" {
		t.Errorf("hub files:\n%s", got)
	}
}

// TestAddConcurrent races both clients, three Adds each, all at once. Each
// client's Adds take turns on its checkout lock; the two clients race on
// the hub. Every Add must land, with a linear history.
func TestAddConcurrent(t *testing.T) {
	remote, ada, bora := newHub(t)
	var wg sync.WaitGroup
	for _, g := range []*Git{ada, bora} {
		for i := range 3 {
			wg.Go(func() { add(t, g, fmt.Sprintf("threads/%s-%d.md", g.opts.Handle, i)) })
		}
	}
	wg.Wait()
	t.Logf("rejected pushes: ada %d, bora %d", ada.rejects.Load(), bora.rejects.Load())
	checkHistory(t, remote, 7)
	if n := len(strings.Fields(gitOut(t, remote, "ls-tree", "-r", "--name-only", "main", "threads"))); n != 6 {
		t.Errorf("hub has %d thread files, want 6", n)
	}
}

func TestAddSamePath(t *testing.T) {
	remote, ada, bora := newHub(t)
	add(t, ada, "threads/x.md")

	// bora is behind: her push is rejected, and the fetch shows x is taken.
	err := bora.Add(ctx, map[string][]byte{"threads/x.md": []byte("bora's"), "threads/x.md.sig": nil}, "x")
	var taken *PathTakenError
	if !errors.Is(err, ErrPathTaken) || !errors.As(err, &taken) || taken.Path != "threads/x.md" {
		t.Fatalf("bora.Add(x) = %v, want a PathTakenError for threads/x.md", err)
	}
	if got, _ := bora.Read("threads/x.md"); string(got) != "ada wrote threads/x.md\n" {
		t.Errorf("bora's checkout has x = %q, want ada's", got)
	}
	checkHistory(t, remote, 2, ada, bora) // nothing of bora's published or left behind
	add(t, bora, "threads/y.md")

	// ada has x locally: taken without a push.
	if err := ada.Add(ctx, map[string][]byte{"threads/x.md": nil}, "x"); !errors.Is(err, ErrPathTaken) || ada.rejects.Load() != 0 {
		t.Errorf("ada.Add(x) again = %v (rejects %d), want ErrPathTaken without a push", err, ada.rejects.Load())
	}

	// Both at once: exactly one wins.
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, g := range []*Git{ada, bora} {
		wg.Go(func() { errs[i] = g.Add(ctx, map[string][]byte{"threads/z.md": []byte(g.opts.Handle)}, "z") })
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs...), ErrPathTaken) {
		t.Errorf("concurrent Add(z) = %v, %v; want one nil and one ErrPathTaken", errs[0], errs[1])
	}
	checkHistory(t, remote, 4)
}

func TestInitRefused(t *testing.T) {
	remote, ada, _ := newHub(t)
	carol := person(t, "carol")
	if _, err := Init(ctx, carol, remote, ""); err == nil || !strings.Contains(err.Error(), "has commits") {
		t.Errorf("Init on a hub with commits = %v", err)
	}
	if _, err := Open(carol); !errors.Is(err, ErrNotJoined) {
		t.Errorf("carol after a refused init: Open = %v, want ErrNotJoined", err)
	}
	if _, err := os.Stat(filepath.Join(carol.Paths.Data, "hub")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("refused init left a checkout: %v", err)
	}

	other := filepath.Join(t.TempDir(), "other.git")
	for name, f := range map[string]func() error{
		"init": func() error { _, err := Init(ctx, ada.opts, other, ""); return err },
		"join": func() error { _, err := Join(ctx, ada.opts, remote); return err },
	} {
		if err := f(); !errors.Is(err, ErrJoined) || !strings.Contains(err.Error(), remote) {
			t.Errorf("%s when joined = %v, want ErrJoined naming %s", name, err, remote)
		}
	}
	if _, err := os.Stat(other); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("refused init created %s", other)
	}
}

func TestJoinNotAHub(t *testing.T) {
	needGit(t)
	dir := t.TempDir()
	gitOut(t, dir, "init", "-q", "--bare", "--initial-branch=main", "plain.git")
	gitOut(t, dir, "init", "-q", "--initial-branch=main", "work")
	writeFile(t, filepath.Join(dir, "work", "README"), "hi\n", 0o600)
	gitOut(t, filepath.Join(dir, "work"), "add", "README")
	gitOut(t, filepath.Join(dir, "work"), "commit", "-q", "-m", "readme")
	gitOut(t, filepath.Join(dir, "work"), "push", "-q", filepath.Join(dir, "plain.git"), "main")
	for _, remote := range []string{filepath.Join(dir, "plain.git"), filepath.Join(dir, "missing.git")} {
		carol := person(t, "carol")
		if _, err := Join(ctx, carol, remote); err == nil {
			t.Errorf("Join(%s) succeeded", remote)
		}
		if _, err := os.Stat(filepath.Join(carol.Paths.Data, "hub")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("failed join left a checkout: %v", err)
		}
	}
}

// TestRecover: an Add killed half way leaves a commit and loose files; the
// next call puts the checkout back first.
func TestRecover(t *testing.T) {
	remote, ada, bora := newHub(t)
	writeFile(t, filepath.Join(bora.dir, "stray.md"), "x", 0o600)
	gitOut(t, bora.dir, "add", "stray.md")
	gitOut(t, bora.dir, "commit", "-q", "-m", "unpushed")
	writeFile(t, filepath.Join(bora.dir, "loose.md"), "x", 0o600)
	writeFile(t, filepath.Join(bora.dir, ".git", "index.lock"), "", 0o600)
	add(t, ada, "threads/a.md")
	if err := bora.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	add(t, bora, "stray.md") // free again: the unpushed commit is gone
	checkHistory(t, remote, 3, bora)
}

// TestRewrittenHistory: a force-pushed hub fails every sync and write; it is
// never merged or adopted.
func TestRewrittenHistory(t *testing.T) {
	remote, ada, bora := newHub(t)
	add(t, ada, "threads/a.md")
	if err := bora.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	gitOut(t, ada.dir, "reset", "-q", "--hard", "HEAD~1")
	gitOut(t, ada.dir, "push", "-q", "--force", "origin", "HEAD:main")
	for i := range 2 {
		if err := bora.Sync(ctx); err == nil {
			t.Errorf("sync %d after a rewrite succeeded", i+1)
		}
	}
	if err := bora.Add(ctx, map[string][]byte{"threads/b.md": nil}, "b"); err == nil {
		t.Error("Add after a rewrite succeeded")
	}
	if _, err := bora.Read("threads/a.md"); err != nil {
		t.Errorf("bora lost threads/a.md: %v", err)
	}
	if n := gitOut(t, remote, "rev-list", "--count", "main"); n != "1" {
		t.Errorf("hub has %s commits, want the rewritten 1", n)
	}
}

func TestErrorsRedactCredentials(t *testing.T) {
	needGit(t)
	url := "https://ada:s3cret-token@127.0.0.1:1/team/hub.git" // nothing listens on port 1
	for name, f := range map[string]func() error{
		"init": func() error { _, err := Init(ctx, person(t, "ada"), url, ""); return err },
		"join": func() error { _, err := Join(ctx, person(t, "ada"), url); return err },
	} {
		err := f()
		if err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: error %v; want one without the token", name, err)
		}
	}

	// git 2.43 already hides that token itself, so make git print one.
	g := &Git{opts: person(t, "ada")}
	_, err := g.git(ctx, "", "-c", `alias.leak=!printf 'fatal: https://ada:s3cret@example.com/x \033[31mred\n' >&2; exit 1`, "leak")
	if err == nil || strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "\x1b") ||
		!strings.HasSuffix(err.Error(), "fatal: https://***@example.com/x [31mred") {
		t.Errorf("git error = %q; want it redacted, without control characters", err)
	}
}
