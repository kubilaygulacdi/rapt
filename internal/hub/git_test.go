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

// person is one teammate: a poke home of their own, with a git setup hostile
// to poke that poke must override: hooks that fail (the hub's receive-pack
// reads them too), CRLF conversion, signing, recursion, an LFS-style filter
// that marks <home>/filtered when it runs, and variables pointing git
// at another repository.
func person(t *testing.T, handle string) Opts {
	t.Helper()
	home := t.TempDir()
	hooks := filepath.Join(home, "hooks")
	if err := os.Mkdir(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"pre-commit", "commit-msg", "pre-push", "pre-receive", "update", "post-receive", "reference-transaction"} {
		writeFile(t, filepath.Join(hooks, h), "#!/bin/sh\nexit 1\n", 0o700)
	}
	filter := filepath.Join(home, "filter.sh")
	writeFile(t, filter, "#!/bin/sh\ntouch "+filepath.Join(home, "filtered")+"\nprintf FILTERED\n", 0o700)
	gitconfig := filepath.Join(home, "gitconfig")
	writeFile(t, gitconfig, "[core]\n\thooksPath = "+hooks+"\n\tautocrlf = true\n[commit]\n\tgpgSign = true\n"+
		"[push]\n\tgpgSign = true\n[merge]\n\tverifySignatures = true\n[submodule]\n\trecurse = true\n"+
		"[filter \"lfs\"]\n\tclean = "+filter+"\n\tsmudge = "+filter+"\n\trequired = true\n", 0o600)
	return Opts{
		Paths:  config.Paths{Config: filepath.Join(home, "config"), Data: filepath.Join(home, "data")},
		Handle: handle,
		Env: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + gitconfig,
			"GIT_DIR=" + filepath.Join(home, "elsewhere"), "GIT_INDEX_FILE=" + filepath.Join(home, "index"),
			"GIT_OBJECT_DIRECTORY=" + filepath.Join(home, "objects")},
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

// gitRaw runs git in dir with a plain config, for setup and checks.
func gitRaw(t *testing.T, dir string, args ...string) string {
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
	return string(out)
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return strings.TrimSpace(gitRaw(t, dir, args...))
}

// push has a hub writer, outside poke, commit what stage puts into the index
// of a plain clone, and push it as an ordinary fast-forward.
func push(t *testing.T, remote string, stage func(dir string)) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "w")
	gitOut(t, "", "clone", "-q", "--branch", "main", remote, dir)
	stage(dir)
	gitOut(t, dir, "commit", "-q", "-m", "by hand")
	gitOut(t, dir, "push", "-q", "origin", "HEAD:main")
}

// stage puts content at path, with mode, into the index of the clone in
// dir; for a gitlink (160000), content is the commit id.
func stage(t *testing.T, dir, mode, path, content string) {
	t.Helper()
	sha := content
	if mode != "160000" {
		tmp := filepath.Join(t.TempDir(), "blob")
		writeFile(t, tmp, content, 0o600)
		sha = gitOut(t, dir, "hash-object", "-w", "--no-filters", tmp)
	}
	gitOut(t, dir, "update-index", "--add", "--cacheinfo", mode+","+sha+","+path)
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

// checkHistory checks that the hub's main is linear with commits commits,
// and that each client's local tip is the hub's main.
func checkHistory(t *testing.T, remote string, commits int, clients ...*Git) {
	t.Helper()
	if merges := gitOut(t, remote, "rev-list", "--merges", "main"); merges != "" {
		t.Errorf("hub history has merges: %s", merges)
	}
	if n := gitOut(t, remote, "rev-list", "--count", "main"); n != fmt.Sprint(commits) {
		t.Errorf("hub has %s commits, want %d", n, commits)
	}
	main := gitOut(t, remote, "rev-parse", "main")
	for _, g := range clients {
		if tip, err := g.tip(ctx); tip != main || err != nil {
			t.Errorf("%s: local tip %s (%v), hub main %s", g.opts.Handle, tip, err, main)
		}
	}
}

// blob is the exact bytes of path on the hub's main.
func blob(t *testing.T, remote, path string) string {
	t.Helper()
	return gitRaw(t, remote, "cat-file", "blob", "main:"+path)
}

func TestInitJoin(t *testing.T) {
	remote, ada, bora := newHub(t)

	if got := gitOut(t, remote, "rev-parse", "--is-bare-repository"); got != "true" {
		t.Errorf("init did not create a bare repo at %s", remote)
	}
	if err := identity.ValidHubID(ada.ID()); err != nil || bora.ID() != ada.ID() {
		t.Errorf("hub ids: ada %q (%v), bora %q", ada.ID(), err, bora.ID())
	}
	info, err := bora.Info()
	if err != nil || info.Poke != 1 || info.Name != "team" || !slices.Equal(info.Admins, []string{"ada"}) || info.Created.IsZero() {
		t.Errorf("bora's hub.json: %+v, %v", info, err)
	}
	if b, err := bora.Read("hub.json"); err != nil || string(b) != blob(t, remote, "hub.json") {
		t.Errorf("bora's hub.json = %q, %v", b, err)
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
	if got := gitOut(t, bora.repo, "rev-parse", "--is-bare-repository"); got != "true" {
		t.Errorf("bora's local repo is not bare")
	}
	// git never went where the user's GIT_DIR, GIT_INDEX_FILE or
	// GIT_OBJECT_DIRECTORY pointed.
	for _, name := range []string{"elsewhere", "index", "objects"} {
		if _, err := os.Stat(filepath.Join(filepath.Dir(bora.opts.Paths.Config), name)); err == nil {
			t.Errorf("git used the user's %s", name)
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
		"people/ada.json":     []byte("{\r\n  \"crlf\": true\r\n}\n"), // exact despite autocrlf=true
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
		if got, err := bora.Read(p); err != nil || !bytes.Equal(got, want) || blob(t, remote, p) != string(want) {
			t.Errorf("bora.Read(%s) = %q, %v; want %q, as on the hub", p, got, err, want)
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
	if _, err := bora.Read("people"); err == nil {
		t.Error("Read(a directory) succeeded")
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

// TestAddRetry forces the retry path: ada's tip is behind when she adds, so
// her push is rejected, and she fetches, rebuilds and pushes again.
func TestAddRetry(t *testing.T) {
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
// client's Adds take turns on its lock; the two clients race on the hub.
// Every Add must land, with a linear history.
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
		t.Errorf("bora reads x = %q, want ada's", got)
	}
	checkHistory(t, remote, 2, ada, bora) // nothing of bora's published
	add(t, bora, "threads/y.md")

	// ada has x at her tip: taken without a push.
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

// TestReadDuringAdd: readers never see a half-built state while the same
// Git adds and syncs.
func TestReadDuringAdd(t *testing.T) {
	_, ada, _ := newHub(t)
	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for last := 0; ; {
				select {
				case <-done:
					return
				default:
				}
				names, err := ada.List("threads")
				if _, ierr := ada.Info(); err != nil || ierr != nil || len(names) < last {
					t.Errorf("during Add: List = %q, %v; Info: %v", names, err, ierr)
					return
				}
				last = len(names)
			}
		})
	}
	for i := range 5 {
		add(t, ada, fmt.Sprintf("threads/%d.md", i))
		if err := ada.Sync(ctx); err != nil {
			t.Error(err)
		}
	}
	close(done)
	wg.Wait()
}

// TestHostileAttributes: a hub writer's .gitattributes can't change a byte
// that poke reads or writes, nor make git run the user's filter.
func TestHostileAttributes(t *testing.T) {
	for _, attr := range []string{"* text eol=crlf", "* working-tree-encoding=UTF-16", "* filter=lfs", "* ident"} {
		t.Run(attr, func(t *testing.T) {
			remote, _, bora := newHub(t)
			push(t, remote, func(dir string) {
				stage(t, dir, "100644", ".gitattributes", attr+"\n")
				stage(t, dir, "100644", "threads/a.md", "x\ny $Id$\n")
			})
			if err := bora.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if got, err := bora.Read("threads/a.md"); string(got) != "x\ny $Id$\n" || err != nil {
				t.Errorf("Read = %q, %v; want the blob's bytes", got, err)
			}
			if _, err := bora.Info(); err != nil {
				t.Errorf("Info: %v", err)
			}
			want := "a\r\nb $Id$\n\xff"
			if err := bora.Add(ctx, map[string][]byte{"threads/b.md": []byte(want)}, "b"); err != nil {
				t.Fatal(err)
			}
			if got := blob(t, remote, "threads/b.md"); got != want {
				t.Errorf("hub stored %q, want %q", got, want)
			}
			if got, _ := bora.Read("threads/b.md"); string(got) != want {
				t.Errorf("Read back = %q, want %q", got, want)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(bora.opts.Paths.Config), "filtered")); err == nil {
				t.Error("the user's filter ran")
			}
		})
	}
}

func TestHostileGitignore(t *testing.T) {
	remote, _, bora := newHub(t)
	push(t, remote, func(dir string) { stage(t, dir, "100644", ".gitignore", "*\n") })
	if err := bora.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	add(t, bora, "threads/b.md")
	if got := blob(t, remote, "threads/b.md"); got != "bora wrote threads/b.md\n" {
		t.Errorf("hub has threads/b.md = %q", got)
	}
}

// TestSymlinkGitlink: links and submodules in the hub are never followed:
// Read refuses them and List leaves them out.
func TestSymlinkGitlink(t *testing.T) {
	remote, _, bora := newHub(t)
	main := gitOut(t, remote, "rev-parse", "main")
	push(t, remote, func(dir string) {
		stage(t, dir, "120000", "threads/link.md", "../hub.json")
		stage(t, dir, "120000", "people", "/etc")
		stage(t, dir, "160000", "threads/sub", main)
		stage(t, dir, "100644", "threads/ok.md", "ok\n")
	})
	if err := bora.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"threads/link.md", "threads/sub", "people/passwd"} {
		if b, err := bora.Read(p); err == nil {
			t.Errorf("Read(%s) = %q, want an error", p, b)
		}
	}
	if names, err := bora.List("threads"); err != nil || !slices.Equal(names, []string{"ok.md"}) {
		t.Errorf("List(threads) = %q, %v; want [ok.md]", names, err)
	}
	if names, err := bora.List("people"); err != nil || names != nil {
		t.Errorf("List(people) = %q, %v; want empty", names, err)
	}
	if err := bora.Add(ctx, map[string][]byte{"threads/link.md": nil}, "x"); !errors.Is(err, ErrPathTaken) {
		t.Errorf("Add over a symlink = %v, want ErrPathTaken", err)
	}
}

// TestCaseCollision: names differing only in case stay two files, on any
// file system.
func TestCaseCollision(t *testing.T) {
	remote, _, bora := newHub(t)
	push(t, remote, func(dir string) {
		stage(t, dir, "100644", "threads/A.md", "upper\n")
		stage(t, dir, "100644", "threads/a.md", "lower\n")
	})
	if err := bora.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{"threads/A.md": "upper\n", "threads/a.md": "lower\n"} {
		if got, err := bora.Read(p); string(got) != want || err != nil {
			t.Errorf("Read(%s) = %q, %v; want %q", p, got, err, want)
		}
	}
	if names, _ := bora.List("threads"); !slices.Equal(names, []string{"A.md", "a.md"}) {
		t.Errorf("List = %q", names)
	}
}

// TestAppendOnly: a fast-forward that deletes or changes a file is never
// adopted, by Sync or by Add's fetch.
func TestAppendOnly(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, dir string){
		"deletion":     func(t *testing.T, dir string) { gitOut(t, dir, "rm", "-q", "--cached", "threads/a.md") },
		"modification": func(t *testing.T, dir string) { stage(t, dir, "100644", "threads/a.md", "changed\n") },
		"type change":  func(t *testing.T, dir string) { stage(t, dir, "120000", "threads/a.md", "../hub.json") },
	} {
		t.Run(name, func(t *testing.T) {
			remote, ada, bora := newHub(t)
			add(t, ada, "threads/a.md")
			if err := bora.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			push(t, remote, func(dir string) { change(t, dir) })
			want := "hub history changed an existing file: threads/a.md"
			for _, err := range []error{bora.Sync(ctx), bora.Sync(ctx), bora.Add(ctx, map[string][]byte{"threads/b.md": nil}, "b")} {
				if !errors.Is(err, ErrHistory) || !strings.Contains(err.Error(), want) {
					t.Errorf("after a %s: %v, want %q", name, err, want)
				}
			}
			if got, _ := bora.Read("threads/a.md"); string(got) != "ada wrote threads/a.md\n" {
				t.Errorf("bora's tip moved: threads/a.md = %q", got)
			}
			checkHistory(t, remote, 3) // nothing of bora's published
		})
	}
}

// TestRewrittenHistory: a force-pushed or deleted main is named, and never
// adopted or written over.
func TestRewrittenHistory(t *testing.T) {
	for name, rewrite := range map[string][]string{
		"force-push":      {"update-ref", "refs/heads/main", "main~1"},
		"branch deletion": {"update-ref", "-d", "refs/heads/main"},
	} {
		t.Run(name, func(t *testing.T) {
			remote, ada, bora := newHub(t)
			add(t, ada, "threads/a.md")
			if err := bora.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			gitOut(t, remote, rewrite...)
			want := "hub history was rewritten (force-push or branch deletion)"
			for _, err := range []error{bora.Sync(ctx), bora.Sync(ctx), bora.Add(ctx, map[string][]byte{"threads/b.md": nil}, "b")} {
				if !errors.Is(err, ErrHistory) || !strings.Contains(err.Error(), want) {
					t.Errorf("after a %s: %v, want %q", name, err, want)
				}
			}
			if _, err := bora.Read("threads/a.md"); err != nil {
				t.Errorf("bora lost threads/a.md: %v", err)
			}
		})
	}
}

// TestLocalHubHooks: pushing to a hub on a local path must not run the hub
// repo's own hooks, which git would run as the user.
func TestLocalHubHooks(t *testing.T) {
	needGit(t)
	remote := filepath.Join(t.TempDir(), "team.git")
	o := person(t, "ada")
	o.Env = append(slices.DeleteFunc(o.Env, func(kv string) bool { return strings.HasPrefix(kv, "GIT_CONFIG_GLOBAL=") }),
		"GIT_CONFIG_GLOBAL=/dev/null") // no user hooksPath, so the hub's hooks directory is in force
	ada, err := Init(ctx, o, remote, "")
	if err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(t.TempDir(), "hooked")
	for _, h := range []string{"pre-receive", "update", "post-receive", "post-update", "reference-transaction"} {
		writeFile(t, filepath.Join(remote, "hooks", h), "#!/bin/sh\ntouch "+mark+"\n", 0o700)
	}
	add(t, ada, "threads/a.md")
	if _, err := os.Stat(mark); err == nil {
		t.Error("a hook of the hub repo ran during poke's push")
	}
}

// TestStaleLocks: lock files a killed git left don't block the next call.
func TestStaleLocks(t *testing.T) {
	remote, ada, bora := newHub(t)
	add(t, ada, "threads/a.md")
	locks := []string{"refs/remotes/origin/main.lock", "refs/poke/incoming.lock", "packed-refs.lock", "HEAD.lock", "config.lock"}
	for _, l := range locks {
		writeFile(t, filepath.Join(bora.repo, l), "", 0o600)
	}
	if err := bora.Sync(ctx); err != nil {
		t.Fatalf("Sync with stale locks: %v", err)
	}
	add(t, bora, "threads/b.md")
	checkHistory(t, remote, 3, bora)
	for _, l := range locks {
		if _, err := os.Stat(filepath.Join(bora.repo, l)); err == nil {
			t.Errorf("%s is still there", l)
		}
	}
}

// TestDirChecks: the config and data directories and the local repo must
// be the user's own and not writable by others, as identity requires.
func TestDirChecks(t *testing.T) {
	_, _, bora := newHub(t)
	for _, name := range []string{bora.repo, filepath.Join(bora.repo, "config")} {
		if st, err := os.Stat(name); err != nil || st.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v, want it private", name, st)
		}
	}
	for _, dir := range []string{bora.opts.Paths.Config, bora.opts.Paths.Data, bora.repo} {
		if err := os.Chmod(dir, 0o770); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(bora.opts); err == nil || !strings.Contains(err.Error(), "too open") {
			t.Errorf("Open with %s 0770 = %v, want a refusal", dir, err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	carol := person(t, "carol")
	if err := os.Mkdir(carol.Paths.Data, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(carol.Paths.Data, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := Join(ctx, carol, filepath.Join(t.TempDir(), "x.git")); err == nil || !strings.Contains(err.Error(), "too open") {
		t.Errorf("Join with a world-writable data dir = %v, want a refusal", err)
	}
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
	if _, err := os.Stat(filepath.Join(carol.Paths.Data, "hub.git")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("refused init left a repo: %v", err)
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
	gitOut(t, dir, "init", "-q", "--bare", "--initial-branch=main", "empty.git")
	gitOut(t, dir, "init", "-q", "--initial-branch=main", "work")
	writeFile(t, filepath.Join(dir, "work", "README"), "hi\n", 0o600)
	gitOut(t, filepath.Join(dir, "work"), "add", "README")
	gitOut(t, filepath.Join(dir, "work"), "commit", "-q", "-m", "readme")
	gitOut(t, filepath.Join(dir, "work"), "push", "-q", filepath.Join(dir, "plain.git"), "main")
	for _, name := range []string{"plain.git", "empty.git", "missing.git"} {
		carol := person(t, "carol")
		if _, err := Join(ctx, carol, filepath.Join(dir, name)); err == nil {
			t.Errorf("Join(%s) succeeded", name)
		}
		if _, err := os.Stat(filepath.Join(carol.Paths.Data, "hub.git")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("failed join of %s left a repo: %v", name, err)
		}
	}
}

// TestCredentialURLs: a URL carrying a secret is refused before anything is
// stored, and a joined hub's repo holds no URL at all.
func TestCredentialURLs(t *testing.T) {
	_, _, bora := newHub(t)
	if got := gitOut(t, bora.repo, "config", "--list", "--local"); strings.Contains(got, "url") {
		t.Errorf("bora's repo config holds a url:\n%s", got)
	}
	for _, url := range []string{"https://ada:s3cret@example.com/team.git", "https://s3cret@example.com/team.git",
		"ssh://ada:s3cret@example.com/team.git", "HTTP://s3cret@example.com/team.git"} {
		for name, f := range map[string]func(Opts) error{
			"init": func(o Opts) error { _, err := Init(ctx, o, url, ""); return err },
			"join": func(o Opts) error { _, err := Join(ctx, o, url); return err },
		} {
			o := person(t, "carol")
			err := f(o)
			if err == nil || strings.Contains(err.Error(), "s3cret") || !strings.Contains(err.Error(), "credential helper") {
				t.Errorf("%s(%s) = %v; want a credential refusal without the secret", name, url, err)
			}
			for _, p := range []string{configFile(o.Paths), o.Paths.Data} {
				if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s(%s) created %s", name, url, p)
				}
			}
		}
	}
}

func TestEnvScrub(t *testing.T) {
	needGit(t)
	for v := range strings.FieldsSeq(gitOut(t, "", "rev-parse", "--local-env-vars")) {
		if !slices.Contains(repoEnv, v) {
			t.Errorf("git's local env var %s is not dropped", v)
		}
	}
}

func TestErrorsRedactCredentials(t *testing.T) {
	needGit(t)
	// Make git itself print a token and an escape sequence.
	g := &Git{opts: person(t, "ada")}
	_, err := g.gitIn(ctx, t.TempDir(), nil, nil, "-c", `alias.leak=!printf 'fatal: https://ada:s3cret@example.com/x \033[31mred\n' >&2; exit 1`, "leak")
	if err == nil || strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "\x1b") ||
		!strings.HasSuffix(err.Error(), "fatal: https://***@example.com/x [31mred") {
		t.Errorf("git error = %q; want it redacted, without control characters", err)
	}
}
