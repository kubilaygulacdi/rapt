package hub

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/identity"
)

var ctx = context.Background()

func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("skipping: the hub integration tests need git on PATH")
	}
}

// person is one teammate: a rapt home of their own, with a git setup hostile
// to rapt that rapt must override: hooks that fail (the hub's receive-pack
// reads them too), CRLF conversion, signing, recursion, an LFS-style filter
// that marks <home>/filtered when it runs, fsck off and its name checks
// ignored, and variables pointing git at another repository.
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
		"[push]\n\tgpgSign = true\n[merge]\n\tverifySignatures = true\n[log]\n\tshowSignature = true\n[submodule]\n\trecurse = true\n"+
		"[filter \"lfs\"]\n\tclean = "+filter+"\n\tsmudge = "+filter+"\n\trequired = true\n"+
		"[fetch]\n\tfsckObjects = false\n[fetch \"fsck\"]\n\thasDotgit = ignore\n\thasDot = ignore\n"+
		"\thasDotdot = ignore\n\tfullPathname = ignore\n\temptyName = ignore\n", 0o600)
	return Opts{
		Paths:  config.Paths{Config: filepath.Join(home, "config"), Data: filepath.Join(home, "data")},
		Handle: handle,
		Env: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + gitconfig,
			"GIT_DIR=" + filepath.Join(home, "elsewhere"), "GIT_INDEX_FILE=" + filepath.Join(home, "index"),
			"GIT_OBJECT_DIRECTORY=" + filepath.Join(home, "objects")},
	}
}

// testID creates handle's identity in a directory of its own.
func testID(t *testing.T, handle string) identity.Identity {
	t.Helper()
	id, _, err := identity.Create(filepath.Join(t.TempDir(), "identity"), handle, "Test "+handle)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// none is a Setup that trusts the hub and publishes nothing more.
func none(*Git, Info, Admin) (map[string][]byte, error) { return nil, nil }

// newHub has ada init a hub in a new local bare repo, and bora join it.
func newHub(t *testing.T) (remote string, ada, bora *Git) {
	t.Helper()
	needGit(t)
	remote = filepath.Join(t.TempDir(), "team.git")
	ada, err := Init(ctx, person(t, "ada"), testID(t, "ada"), remote, "", none)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	bora, err = Join(ctx, person(t, "bora"), remote, none)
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
	return gitStdin(t, dir, "", args...)
}

func gitStdin(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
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

// push has a hub writer, outside rapt, commit what stage puts into the index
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

// entry is one entry of a tree object, its mode as a tree stores it.
type entry struct{ mode, name, sha string }

// treeOf lists the root of treeish in the repo at dir.
func treeOf(t *testing.T, dir, treeish string) []entry {
	t.Helper()
	var es []entry
	for l := range strings.Lines(gitOut(t, dir, "ls-tree", treeish)) {
		meta, name, _ := strings.Cut(strings.TrimSpace(l), "\t")
		f := strings.Fields(meta)
		es = append(es, entry{strings.TrimPrefix(f[0], "0"), name, f[2]})
	}
	return es
}

// rawTree writes a tree object with exactly these entries, in this order,
// into the repo at dir, skipping git's checks as a hostile writer can.
func rawTree(t *testing.T, dir string, es []entry) string {
	t.Helper()
	var b []byte
	for _, e := range es {
		sha, _ := hex.DecodeString(e.sha)
		b = append(append(b, e.mode+" "+e.name+"\x00"...), sha...)
	}
	return strings.TrimSpace(gitStdin(t, dir, string(b), "hash-object", "-t", "tree", "-w", "--literally", "--stdin"))
}

func blobIn(t *testing.T, dir, content string) string {
	t.Helper()
	return strings.TrimSpace(gitStdin(t, dir, content, "hash-object", "-w", "--stdin"))
}

// hostileCommit commits tree on top of ref in the repo at dir, with any
// extra parents, and moves ref to it.
func hostileCommit(t *testing.T, dir, ref, tree string, parents ...string) {
	t.Helper()
	args := []string{"commit-tree", tree, "-p", ref, "-m", "hostile"}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	gitOut(t, dir, "update-ref", ref, gitOut(t, dir, args...))
}

func add(t *testing.T, g *Git, files ...string) {
	t.Helper()
	m := map[string][]byte{}
	for _, f := range files {
		m[f] = []byte(g.opts.Handle + " wrote " + f + "\n")
	}
	if err := g.add(ctx, m, "add "+strings.Join(files, " ")); err != nil {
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
	if err != nil || info.Rapt != 1 || info.Name != "team" || (len(info.Admins) != 1 || info.Admins[0].Handle != "ada") || info.Created.IsZero() {
		t.Errorf("bora's hub.json: %+v, %v", info, err)
	}
	if b, err := bora.Read("hub.json"); err != nil || string(b) != blob(t, remote, "hub.json") {
		t.Errorf("bora's hub.json = %q, %v", b, err)
	}
	if got := gitOut(t, remote, "log", "--format=%an <%ae>|%cn <%ce>|%s", "main"); got != "ada <ada@users.rapt.invalid>|ada <ada@users.rapt.invalid>|hub: init" {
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
	if runtime.GOOS != "windows" {
		// The hub init made holds everyone's threads: nothing in it, the
		// objects ada and bora pushed included, is open to other users.
		filepath.WalkDir(remote, func(p string, d fs.DirEntry, err error) error {
			if st, serr := os.Lstat(p); err != nil || serr != nil || st.Mode().Perm()&0o077 != 0 {
				t.Errorf("hub repo %s: %v, %v; want no access for others", p, st, cmp.Or(err, serr))
			}
			return nil
		})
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
	if err != nil || !reflect.DeepEqual(again.Config(), bora.Config()) || again.Config().URL != remote || again.LastSync().IsZero() {
		t.Errorf("Open = %+v, %v; want %+v", again.Config(), err, bora.Config())
	}
}

func TestAddSync(t *testing.T) {
	remote, ada, bora := newHub(t)
	files := map[string][]byte{
		"people/ada.json":     []byte("{\r\n  \"crlf\": true\r\n}\n"), // exact despite autocrlf=true
		"people/ada.json.sig": []byte("sig\n"),
	}
	if err := ada.add(ctx, files, "register ada"); err != nil {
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
	if _, err := bora.Read("people"); !errors.Is(err, ErrNotRegular) {
		t.Errorf("Read(a directory) = %v, want ErrNotRegular", err)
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
		"no files":    {},
		"git dir":     {".git/hooks/pre-commit": []byte("x")},
		"escape":      {"../x": []byte("x")},
		"one bad":     {"ok.json": []byte("x"), ".gitattributes": []byte("* text")},
		"too large":   {"big.md": make([]byte, MaxFileSize+1)},
		"file as dir": {"people/ada.json/x": []byte("x")},
		"a message":   {"threads/2026/T-7f3k9q/001-request.v1.md": []byte("x")},
	} {
		if err := ada.Add(ctx, files, "bad"); err == nil {
			t.Errorf("Add(%s) succeeded", name)
		}
	}
	if err := ada.Add(ctx, map[string][]byte{"x": nil}, ""); err == nil {
		t.Error("Add with no message succeeded")
	}
	if err := ada.AddMessage(ctx, map[string][]byte{"threads/2026/T-7f3k9q/001-request.v1.md": []byte("x"), "people/x.json": []byte("x")}, "bad"); err == nil {
		t.Error("AddMessage outside threads/ succeeded")
	}
	checkHistory(t, remote, 2, ada, bora)
}

// TestRemote: Remote is the remote's main, read with nothing fetched: it
// moves when someone else adds, and a Sync brings the local tip to it.
func TestRemote(t *testing.T) {
	remote, ada, bora := newHub(t)
	tip := func(g *Git) string { s, _ := g.tip(ctx); return s }
	for i, step := range []func(){
		func() {},
		func() { add(t, ada, "people/ada.json") },
		func() { bora.Sync(ctx) },
	} {
		step()
		got, err := bora.Remote(ctx)
		if want := gitOut(t, remote, "rev-parse", "refs/heads/main"); got != want || err != nil {
			t.Errorf("step %d: Remote = %q, %v; want %q", i, got, err, want)
		}
		if moved := got != tip(bora); moved != (i == 1) {
			t.Errorf("step %d: the remote moved past the local tip: %v, want %v", i, moved, i == 1)
		}
	}
	gone := &Git{cfg: Local{URL: filepath.Join(t.TempDir(), "gone.git")}, repo: bora.repo, opts: bora.opts}
	if got, err := gone.Remote(ctx); got != "" || err == nil {
		t.Errorf("Remote of a missing hub = %q, %v; want an error", got, err)
	}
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
	if got := gitOut(t, remote, "ls-tree", "-r", "--name-only", "main"); got != "hub.json\nhub.json.sig\nthreads/a.md\nthreads/b.md" {
		t.Errorf("hub files:\n%s", got)
	}
}

// TestAddRefused: a rejected push after which the hub's main is where it
// was is no lost race. Here a lock on the hub's main, which git reports as
// [remote rejected] (its wording varies by version). One that clears in a
// moment gets one more try after a pause and lands; one that stays fails
// after that try, not after maxPushes. A [remote rejected] after which
// main did move is a lost race: rapt retries at once.
func TestAddRefused(t *testing.T) {
	defer func(d time.Duration) { stuckPause = d }(stuckPause)
	stuckPause = 50 * time.Millisecond
	locked := func(t *testing.T) (remote string, ada, bora *Git, unlock func()) {
		remote, ada, bora = newHub(t)
		lock := filepath.Join(remote, "refs", "heads", "main.lock")
		writeFile(t, lock, "", 0o600)
		return remote, ada, bora, func() {
			if err := os.Remove(lock); err != nil {
				t.Error(err)
			}
		}
	}

	t.Run("for good", func(t *testing.T) {
		remote, ada, _, unlock := locked(t)
		err := ada.add(ctx, map[string][]byte{"threads/a.md": []byte("a\n")}, "a")
		if err == nil || !strings.Contains(err.Error(), "the hub refused the push [remote rejected]") || !strings.Contains(err.Error(), "twice, and its main did not move, so rapt did not retry") {
			t.Errorf("add = %v, want a refusal rapt did not retry", err)
		}
		if n := ada.rejects.Load(); n != 2 {
			t.Errorf("ada's push was rejected %d times, want 2", n)
		}
		unlock()
		add(t, ada, "threads/a.md")
		checkHistory(t, remote, 2, ada)
	})

	t.Run("a lock that clears", func(t *testing.T) {
		remote, ada, _, unlock := locked(t)
		ada.rejected = unlock // cleared during the pause
		add(t, ada, "threads/a.md")
		if n := ada.rejects.Load(); n != 1 {
			t.Errorf("ada's push was rejected %d times, want 1", n)
		}
		checkHistory(t, remote, 2, ada)
	})

	t.Run("main moved", func(t *testing.T) {
		stuckPause = time.Hour // a pause would end the test by its timeout
		defer func() { stuckPause = 50 * time.Millisecond }()
		remote, ada, bora, unlock := locked(t)
		ada.rejected = func() {
			ada.rejected = nil
			unlock()
			add(t, bora, "threads/b.md") // the push that came first
		}
		add(t, ada, "threads/a.md")
		if n := ada.rejects.Load(); n != 1 {
			t.Errorf("ada's push was rejected %d times, want 1", n)
		}
		checkHistory(t, remote, 3, ada)
	})
}

// TestLayoutFileSigned: with the user's log.showSignature on, a hub commit
// with a signature (the hub's text, so its gpg output too) still gets the
// commit named right: rapt's git log never checks signatures.
func TestLayoutFileSigned(t *testing.T) {
	remote, _, bora := newHub(t)
	dir := filepath.Join(t.TempDir(), "w")
	gitOut(t, "", "clone", "-q", "--branch", "main", remote, dir)
	stage(t, dir, "100644", "threads/2026", "junk\n")
	tree := gitOut(t, dir, "write-tree")
	parent := gitOut(t, dir, "rev-parse", "HEAD")
	signed := strings.TrimSpace(gitStdin(t, dir, "tree "+tree+"\nparent "+parent+"\nauthor c <c@example.com> 1 +0000\ncommitter c <c@example.com> 1 +0000\n"+
		"gpgsig -----BEGIN PGP SIGNATURE-----\n \n iQEz\n -----END PGP SIGNATURE-----\n\nsigned\n", "hash-object", "-t", "commit", "-w", "--stdin"))
	gitOut(t, dir, "push", "-q", "origin", signed+":refs/heads/main")
	err := bora.Sync(ctx)
	if want := "hub commit " + signed[:12] + ` puts a file at "threads/2026"`; !errors.Is(err, ErrHistory) || !strings.Contains(err.Error(), want) {
		t.Errorf("Sync = %v, want %q", err, want)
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
	err := bora.add(ctx, map[string][]byte{"threads/x.md": []byte("bora's"), "threads/x.md.sig": nil}, "x")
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
	if err := ada.add(ctx, map[string][]byte{"threads/x.md": nil}, "x"); !errors.Is(err, ErrPathTaken) || ada.rejects.Load() != 0 {
		t.Errorf("ada.Add(x) again = %v (rejects %d), want ErrPathTaken without a push", err, ada.rejects.Load())
	}

	// Both at once: exactly one wins.
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, g := range []*Git{ada, bora} {
		wg.Go(func() { errs[i] = g.add(ctx, map[string][]byte{"threads/z.md": []byte(g.opts.Handle)}, "z") })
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
// that rapt reads or writes, nor make git run the user's filter.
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
			if err := bora.add(ctx, map[string][]byte{"threads/b.md": []byte(want)}, "b"); err != nil {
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
		stage(t, dir, "120000", "threads/etc", "/etc")
		stage(t, dir, "160000", "threads/sub", main)
		stage(t, dir, "100644", "threads/ok.md", "ok\n")
		stage(t, dir, "100644", "big.md", strings.Repeat("x", MaxFileSize+1))
	})
	if err := bora.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"threads/link.md", "threads/sub", "threads/etc/passwd"} {
		if b, err := bora.Read(p); err == nil {
			t.Errorf("Read(%s) = %q, want an error", p, b)
		}
	}
	// What the hub holds is told apart from a failure to read it.
	for p, want := range map[string]error{"threads/link.md": ErrNotRegular, "threads/sub": ErrNotRegular, "big.md": ErrTooLarge} {
		if _, err := bora.Read(p); !errors.Is(err, want) {
			t.Errorf("Read(%s) = %v, want %v", p, err, want)
		}
	}
	if names, err := bora.List("threads"); err != nil || !slices.Equal(names, []string{"ok.md"}) {
		t.Errorf("List(threads) = %q, %v; want [ok.md]", names, err)
	}
	if names, err := bora.List("threads/etc"); err != nil || names != nil {
		t.Errorf("List(threads/etc) = %q, %v; want empty", names, err)
	}
	if err := bora.add(ctx, map[string][]byte{"threads/link.md": nil}, "x"); !errors.Is(err, ErrPathTaken) {
		t.Errorf("Add over a symlink = %v, want ErrPathTaken", err)
	}
}

// TestBatchReads: ReadDir reads what keep accepts below a folder, the way
// Read would (a symlink is ErrNotRegular, a file over max ErrTooLarge, with
// only its hash), going down only into folders keep accepts; AddedOrder lists
// paths in the order history added them.
func TestBatchReads(t *testing.T) {
	remote, _, bora := newHub(t)
	push(t, remote, func(w string) {
		stage(t, w, "100644", "people/bora/v1.json", "card\n")
		stage(t, w, "100644", "people/bora/v1.json.sig.d/ada.sig", "cs\n")
		stage(t, w, "100644", "people/bora/v1.json.sig.d/eve.sig", "junk\n")
		stage(t, w, "120000", "people/bora/v2.json", "../../hub.json")
		stage(t, w, "100644", "people/bora/v3.json", strings.Repeat("x", 100))
		stage(t, w, "100644", "people/bora/junk/v9.json", "deep\n")
	})
	push(t, remote, func(w string) { stage(t, w, "100644", "people/bora/v1.json.sig", "sig\n") })
	if err := bora.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	keep := func(rel string, isDir bool) bool {
		if isDir {
			return strings.HasSuffix(rel, ".sig.d")
		}
		return rel != "junk" && !strings.HasSuffix(rel, "eve.sig")
	}
	files, err := bora.ReadDir("people/bora", keep, 50)
	got := map[string]string{}
	for p, f := range files {
		got[p] = string(f.Data)
		if f.Err != nil {
			got[p] = f.Err.Error()
		}
	}
	want := map[string]string{
		"people/bora/v1.json": "card\n", "people/bora/v1.json.sig": "sig\n", "people/bora/v1.json.sig.d/ada.sig": "cs\n",
		"people/bora/v2.json": "read hub file people/bora/v2.json: not a regular file",
		"people/bora/v3.json": "read hub file people/bora/v3.json: larger than 50 bytes: too large",
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("ReadDir = %q, %v\nwant %q", got, err, want)
	}
	// A file too large to keep still has its hash, for a card's prev.
	if f, sum := files["people/bora/v3.json"], sha256.Sum256([]byte(strings.Repeat("x", 100))); f.Sum != hex.EncodeToString(sum[:]) || f.Size != 100 {
		t.Errorf("v3.json over max: sum %q, size %d", f.Sum, f.Size)
	}
	order, err := bora.AddedOrder("people", func(p string) bool { return strings.HasPrefix(p, "people/bora/v1.json") })
	if want := []string{"people/bora/v1.json", "people/bora/v1.json.sig.d/ada.sig", "people/bora/v1.json.sig.d/eve.sig", "people/bora/v1.json.sig"}; err != nil || !slices.Equal(order, want) {
		t.Errorf("AddedOrder = %q, %v; want %q", order, err, want)
	}
}

// TestReadDirJunk: ReadDir holds only what keep accepts, so no number of
// other names in a folder, nor of names keep turns down, makes it fail:
// here a folder far over the output cap, with more names keep turns down
// than the entry cap.
func TestReadDirJunk(t *testing.T) {
	remote, _, bora := newHub(t)
	push(t, remote, func(w string) {
		blob := gitStdin(t, w, "x\n", "hash-object", "-w", "--stdin")
		var index strings.Builder
		for i := range 3000 {
			fmt.Fprintf(&index, "100644 %s\tpeople/bora/junk-%0100d\n", strings.TrimSpace(blob), i)
		}
		for k := range 300 {
			fmt.Fprintf(&index, "100644 %s\tpeople/bora/v%d.json.sig\n", strings.TrimSpace(blob), 2+k)
		}
		gitStdin(t, w, index.String(), "update-index", "--add", "--index-info")
		stage(t, w, "100644", "people/bora/v1.json", "card\n")
	})
	if err := bora.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	defer func(e, o int) { maxEntries, maxOutput = e, o }(maxEntries, maxOutput)
	maxEntries, maxOutput = 100, 64<<10
	files, err := bora.ReadDir("people/bora", func(rel string, isDir bool) bool { return !isDir && rel == "v1.json" }, 50)
	if err != nil || len(files) != 1 || string(files["people/bora/v1.json"].Data) != "card\n" {
		t.Errorf("ReadDir with junk = %d files, %v; want v1.json", len(files), err)
	}
}

// TestLayoutFile: a file, symlink or submodule where rapt's layout needs a
// folder would block every add under it for good, so sync never adopts it
// and join refuses the hub; the error names the commit and how to drop it,
// and once an admin resets main the hub works again. Junk anywhere else is
// adopted as before.
func TestLayoutFile(t *testing.T) {
	for _, tt := range []struct {
		mode, path string
		refused    bool
	}{
		{"100644", "threads", true},
		{"100644", "people", true},
		{"100644", "projects", true},
		{"100644", "people/bora", true},
		{"100644", "projects/core-api", true},
		{"100644", "threads/2026", true},
		{"120000", "threads/2026", true},
		{"160000", "threads/2026", true},
		{"100644", "threads/2026/T-7f3k9q", true},
		{"100644", "people/bora/v1.json.sig.d", true},
		{"100644", "threads/a.md", false},
		{"100644", "threads/20266", false},
		{"100644", "threads/2026/notes.md", false},
		{"100644", "people/Bora!", false},
		{"100644", "projects/x", false},
		{"100644", "README.md", false},
	} {
		t.Run(tt.mode+" "+tt.path, func(t *testing.T) {
			remote, ada, bora := newHub(t)
			add(t, ada, "notes/a.md")
			if err := bora.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			before, _ := bora.Head(ctx)
			good := gitOut(t, remote, "rev-parse", "main")
			push(t, remote, func(dir string) {
				content := "junk\n"
				if tt.mode == "160000" {
					content = good
				}
				stage(t, dir, tt.mode, tt.path, content)
			})
			bad := gitOut(t, remote, "rev-parse", "--short=12", "main")
			err := bora.Sync(ctx)
			if !tt.refused {
				if err != nil {
					t.Fatalf("Sync after junk at %s: %v", tt.path, err)
				}
				return
			}
			want := "hub commit " + bad + " puts a file at " + strconv.Quote(tt.path) + ", where rapt needs a folder"
			if !errors.Is(err, ErrHistory) || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), bad+"~1:main") {
				t.Errorf("Sync = %v, want ErrHistory with %q", err, want)
			}
			if head, _ := bora.Head(ctx); head != before {
				t.Errorf("bora's tip moved from %s to %s", before, head)
			}
			carol := person(t, "carol")
			if _, err := Join(ctx, carol, remote, none); !errors.Is(err, ErrHistory) || !strings.Contains(err.Error(), want) {
				t.Errorf("Join = %v, want ErrHistory with %q", err, want)
			}
			noJoin(t, carol, "a join of a hub with a file at "+tt.path)

			gitOut(t, remote, "update-ref", "refs/heads/main", bad+"~1")
			if err := bora.Sync(ctx); err != nil {
				t.Fatalf("Sync after main was reset: %v", err)
			}
			add(t, bora, "threads/2026/T-bbbbbb/001-request.v1.md", "people/bora/v1.json")
		})
	}
}

// TestLayoutFileRange: in a sync of several commits, the error names the
// first commit that puts a file where a folder must be, not an earlier one
// that made the folder or that a path read as a pathspec would match, and
// shows the path quoted, control and format characters escaped. Main reset
// to the commit
// before it, the commits ahead of it are adopted.
func TestLayoutFileRange(t *testing.T) {
	file := func(p string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) { stage(t, dir, "100644", p, "junk\n") }
	}
	for _, tt := range []struct {
		name    string
		commits []func(t *testing.T, dir string)
		bad     int    // the commit to name
		shown   string // the path as the error shows it
	}{
		{"after good commits", []func(*testing.T, string){file("notes/b.md"), file("notes/c.md"), file("threads/2026"), file("notes/d.md")}, 2, "threads/2026"},
		{"a folder first", []func(*testing.T, string){
			file("threads/2026/x.md"),
			func(t *testing.T, dir string) {
				gitOut(t, dir, "rm", "-q", "--cached", "threads/2026/x.md")
				stage(t, dir, "100644", "threads/2026", "junk\n")
			},
			file("notes/b.md"),
		}, 1, "threads/2026"},
		{"pathspec magic", []func(*testing.T, string){file("notes/z.sig.d.md"), file(":(exclude)z.sig.d")}, 1, ":(exclude)z.sig.d"},
		{"control characters", []func(*testing.T, string){file("notes/b.md"), file("x\x1b]0;owned\x07\u200e\nnext.sig.d")}, 1, "x\x1b]0;owned\x07\u200e\nnext.sig.d"},
		{"two bad paths", []func(*testing.T, string){file("notes/b.md"), file("projects/core-api"), file("people/bora")}, 1, "projects/core-api"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			remote, ada, bora := newHub(t)
			add(t, ada, "notes/a.md")
			if err := bora.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			before, _ := bora.Head(ctx)
			dir := filepath.Join(t.TempDir(), "w")
			gitOut(t, "", "clone", "-q", "--branch", "main", remote, dir)
			var shas []string
			for i, c := range tt.commits {
				c(t, dir)
				gitOut(t, dir, "commit", "-q", "-m", fmt.Sprint("by hand ", i))
				shas = append(shas, gitOut(t, dir, "rev-parse", "--short=12", "HEAD"))
			}
			gitOut(t, dir, "push", "-q", "origin", "HEAD:main")
			err := bora.Sync(ctx)
			want := "hub commit " + shas[tt.bad] + " puts a file at " + strconv.Quote(tt.shown) + ", where rapt needs a folder"
			if !errors.Is(err, ErrHistory) || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), shas[tt.bad]+"~1:main") {
				t.Errorf("Sync = %v\nwant ErrHistory with %q", err, want)
			}
			if err != nil && strings.ContainsFunc(err.Error(), func(r rune) bool { return r < 0x20 }) {
				t.Errorf("the error holds control characters: %q", err)
			}
			if head, _ := bora.Head(ctx); head != before {
				t.Errorf("bora's tip moved from %s to %s", before, head)
			}
			gitOut(t, remote, "update-ref", "refs/heads/main", shas[tt.bad]+"~1")
			if err := bora.Sync(ctx); err != nil {
				t.Fatalf("Sync after main was reset: %v", err)
			}
			if head, _ := bora.Head(ctx); tt.bad > 0 && !strings.HasPrefix(head, shas[tt.bad-1]) {
				t.Errorf("after the reset bora's tip is %s, want %s", head, shas[tt.bad-1])
			}
		})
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
	pushing := func(f func(t *testing.T, dir string)) func(t *testing.T, remote string) {
		return func(t *testing.T, remote string) { push(t, remote, func(dir string) { f(t, dir) }) }
	}
	for name, change := range map[string]func(t *testing.T, remote string){
		"deletion":     pushing(func(t *testing.T, dir string) { gitOut(t, dir, "rm", "-q", "--cached", "threads/a.md") }),
		"modification": pushing(func(t *testing.T, dir string) { stage(t, dir, "100644", "threads/a.md", "changed\n") }),
		"type change":  pushing(func(t *testing.T, dir string) { stage(t, dir, "120000", "threads/a.md", "../hub.json") }),
		"mode change":  pushing(func(t *testing.T, dir string) { gitOut(t, dir, "update-index", "--chmod=+x", "threads/a.md") }),
		"rename":       pushing(func(t *testing.T, dir string) { gitOut(t, dir, "mv", "threads/a.md", "threads/z.md") }),
		"merge": func(t *testing.T, remote string) {
			// The old tip is only the second parent of a merge whose tree
			// has no threads/; the first parent is unrelated.
			es := slices.DeleteFunc(treeOf(t, remote, "main"), func(e entry) bool { return e.name == "threads" })
			tree := rawTree(t, remote, es)
			orphan := gitOut(t, remote, "commit-tree", tree, "-m", "orphan")
			main := gitOut(t, remote, "rev-parse", "main")
			gitOut(t, remote, "update-ref", "refs/heads/main", gitOut(t, remote, "commit-tree", tree, "-p", orphan, "-p", main, "-m", "merge"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			remote, ada, bora := newHub(t)
			add(t, ada, "threads/a.md")
			if err := bora.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			change(t, remote)
			want := fmt.Sprintf(`hub commit %s changed or deleted an existing file: "threads/a.md"; `, gitOut(t, remote, "rev-parse", "--short=12", "main"))
			if name == "merge" {
				want = "hub history has a merge commit"
			}
			for _, err := range []error{bora.Sync(ctx), bora.Sync(ctx), bora.add(ctx, map[string][]byte{"threads/b.md": nil}, "b")} {
				if !errors.Is(err, ErrHistory) || !strings.Contains(err.Error(), want) {
					t.Errorf("after a %s: %v, want %q", name, err, want)
				}
			}
			if got, _ := bora.Read("threads/a.md"); string(got) != "ada wrote threads/a.md\n" {
				t.Errorf("bora's tip moved: threads/a.md = %q", got)
			}
			if gitOut(t, remote, "log", "-1", "--format=%an", "main") == "bora" {
				t.Error("bora published on top of the broken tip")
			}
		})
	}
}

// TestAppendOnlyEachCommit: a push whose end only adds files is refused all
// the same if one of its commits changes or deletes one, by a sync and by a
// first join, whatever the person's own git config says; the error names
// that commit and how an admin drops it, and works.
func TestAppendOnlyEachCommit(t *testing.T) {
	put := func(content string) func(*testing.T, string) {
		return func(t *testing.T, dir string) { stage(t, dir, "100644", "threads/b.md", content) }
	}
	drop := func(t *testing.T, dir string) { gitOut(t, dir, "rm", "-q", "--cached", "threads/b.md") }
	link := func(t *testing.T, dir string) { stage(t, dir, "120000", "threads/b.md", "a.md") }
	module := func(oid string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			gitOut(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat(oid, 40)+",threads/b.md")
		}
	}
	for name, commits := range map[string][]func(*testing.T, string){
		"added, then changed":       {put("one"), put("two")},
		"added, then deleted":       {put("one"), drop},
		"added, deleted, and again": {put("one"), drop, put("one")},
		"added, then retyped":       {put("one"), link},
		"a submodule changed":       {module("1"), module("2")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			remote, ada, bora := newHub(t)
			add(t, ada, "threads/a.md")
			dir := filepath.Join(t.TempDir(), "w")
			gitOut(t, "", "clone", "-q", "--branch", "main", remote, dir)
			var shas []string
			for i, c := range commits {
				c(t, dir)
				gitOut(t, dir, "commit", "-q", "-m", fmt.Sprint("by hand ", i))
				shas = append(shas, gitOut(t, dir, "rev-parse", "--short=12", "HEAD"))
			}
			gitOut(t, dir, "push", "-q", "origin", "HEAD:main")
			hostile(t, bora)
			carol := person(t, "carol")
			_, jerr := Join(ctx, carol, remote, none)
			for what, err := range map[string]error{"Sync": bora.Sync(ctx), "Join": jerr} {
				for _, want := range []string{"hub commit " + shas[1] + ` changed or deleted an existing file: "threads/b.md"; `, "An admin drops it", shas[1] + "~1:main"} {
					if !errors.Is(err, ErrHistory) || !strings.Contains(err.Error(), want) {
						t.Errorf("%s = %v, want ErrHistory with %q", what, err, want)
					}
				}
			}
			noJoin(t, carol, "a join of a hub with such a commit")
			gitOut(t, remote, "update-ref", "refs/heads/main", shas[1]+"~1")
			if err := bora.Sync(ctx); err != nil {
				t.Errorf("Sync after an admin dropped it: %v", err)
			}
		})
	}
}

// hostile gives g a person's git config that changes what git's porcelain
// shows of a history.
func hostile(t *testing.T, g *Git) {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	writeFile(t, filepath.Join(filepath.Dir(cfg), "order"), "*request*\n", 0o600)
	writeFile(t, cfg, "[diff]\n\tignoreSubmodules = all\n\trenames = copies\n\trelative = true\n\tnoprefix = true\n\torderFile = "+filepath.ToSlash(filepath.Dir(cfg))+"/order\n"+
		"[log]\n\tshowRoot = false\n\tfollow = true\n\tdecorate = full\n\tdate = raw\n\tdiffMerges = off\n[format]\n\tpretty = oneline\n[color]\n\tui = always\n[core]\n\tquotePath = true\n\tabbrev = 5\n", 0o600)
	g.opts.Env = append(slices.DeleteFunc(slices.Clone(g.opts.Env), func(kv string) bool { return strings.HasPrefix(kv, "GIT_CONFIG_GLOBAL=") }), "GIT_CONFIG_GLOBAL="+cfg)
}

// TestAddedIn: the files each commit added, oldest commit first and by path
// within one, the root commit's and a submodule's too, the same whatever
// the person's own git config says, from the start or from a commit on, and
// in however many batches.
func TestAddedIn(t *testing.T) {
	remote, ada, bora := newHub(t)
	// A history whose first commit holds messages already.
	dir := filepath.Join(t.TempDir(), "w")
	gitOut(t, "", "clone", "-q", "--branch", "main", remote, dir)
	gitOut(t, dir, "checkout", "-q", "--orphan", "other")
	stage(t, dir, "100644", "threads/2026/T-aaaaaa/002-note.v1.md", "n")
	stage(t, dir, "100644", "threads/2026/T-aaaaaa/001-request.v1.md", "r")
	gitOut(t, dir, "commit", "-q", "-m", "root")
	gitOut(t, dir, "commit", "-q", "--allow-empty", "-m", "nothing")
	mid := gitOut(t, dir, "rev-parse", "HEAD")
	gitOut(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+",threads/2026/T-aaaaaa/003-answer.v1.md")
	stage(t, dir, "100755", "threads/2026/T-aaaaaa/004-document.v1.md", "d")
	stage(t, dir, "100644", "notes/x.md", "x")
	gitOut(t, dir, "commit", "-q", "-m", "more")
	gitOut(t, remote, "fetch", "-q", dir, "+HEAD:refs/heads/main")
	for _, g := range []*Git{ada, bora} {
		gitOut(t, g.Dir(), "fetch", "-q", remote, "+refs/heads/main:"+tipRef)
	}
	hostile(t, bora)
	old := changeBatch
	defer func() { changeBatch = old }()
	read := func(g *Git, from string) (out []string) {
		tip, err := g.Tip()
		if err == nil {
			err = g.AddedIn(from, tip, "threads", func(p string) bool { return !strings.Contains(p, "note") }, func(as []Addition) {
				var line []string
				for _, a := range as {
					line = append(line, a.Mode+" "+a.Path[strings.LastIndex(a.Path, "/")+1:])
				}
				out = append(out, strings.Join(line, ", "))
			})
		}
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	last := "160000 003-answer.v1.md, 100755 004-document.v1.md"
	for _, changeBatch = range []int{old, 1, 2} {
		for _, g := range []*Git{ada, bora} {
			if got, want := read(g, ""), []string{"100644 001-request.v1.md", last}; !slices.Equal(got, want) {
				t.Errorf("%s: %q, want %q", g.opts.Handle, got, want)
			}
			if got, want := read(g, mid), []string{last}; !slices.Equal(got, want) {
				t.Errorf("%s, from the second commit: %q, want %q", g.opts.Handle, got, want)
			}
		}
	}
}

// TestEachBlob: every blob once, in the order given, however little one read may hold; one over
// max and one that is not there come with no bytes.
func TestEachBlob(t *testing.T) {
	remote, _, bora := newHub(t)
	push(t, remote, func(dir string) {
		for i := range 9 {
			stage(t, dir, "100644", fmt.Sprintf("notes/%d.md", i), strings.Repeat(fmt.Sprint(i), 300*i))
		}
	})
	if err := bora.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	var oids []string
	for i := range 9 {
		oids = append(oids, gitOut(t, remote, "rev-parse", fmt.Sprintf("main:notes/%d.md", i)))
	}
	defer func(n int) { maxOutput = n }(maxOutput)
	maxOutput = 3000
	var got []int
	bad := 0
	order := []int{5, 1, 8, 3, 0, 6, 2, 7, 4, 1, 5}
	var ask []string
	for _, i := range order {
		ask = append(ask, oids[i])
	}
	err := bora.EachBlob(append(ask, strings.Repeat("0", 40)), 2100, func(oid string, f File) {
		i := slices.Index(oids, oid)
		switch {
		case f.Err != nil:
			if bad++; f.Data != nil || i >= 0 && !errors.Is(f.Err, ErrTooLarge) || i < 0 && !errors.Is(f.Err, fs.ErrNotExist) {
				t.Errorf("%d: %d bytes, %v", i, len(f.Data), f.Err)
			}
		case string(f.Data) != strings.Repeat(fmt.Sprint(i), 300*i) || f.Size != 300*i:
			t.Errorf("%d: %q", i, f.Data)
		default:
			got = append(got, i)
		}
	})
	if want := []int{5, 1, 3, 0, 6, 2, 7, 4}; err != nil || bad != 2 || !slices.Equal(got, want) {
		t.Errorf("EachBlob: read %v, %d with an error, %v", got, bad, err)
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
			for _, err := range []error{bora.Sync(ctx), bora.Sync(ctx), bora.add(ctx, map[string][]byte{"threads/b.md": nil}, "b")} {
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

// TestFsckRejectsMalformedTrees: a fetched tree with a name twice, or with a
// name git refuses (.git, its NTFS short name, .., a slash), is rejected at
// fetch; the tip stays and nothing is built on it.
// TestMergeRefused: the hub's history is one chain. Carol pushes a merge of
// main and an orphan commit backdated to 2000 that adds her own request for
// Ada's thread, which a date-ordered walk would list first. Sync never
// adopts it and keeps the local tip, and a hub whose history already has a
// merge can't be joined.
func TestMergeRefused(t *testing.T) {
	remote, ada, bora := newHub(t)
	add(t, ada, "threads/2026/T-aaaaaa/001-request.v1.md")
	if err := bora.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	before, _ := bora.Head(ctx)
	dir := filepath.Join(t.TempDir(), "w")
	gitOut(t, "", "clone", "-q", "--branch", "main", remote, dir)
	gitOut(t, dir, "checkout", "-q", "--orphan", "carol")
	gitOut(t, dir, "rm", "-rqf", ".")
	stage(t, dir, "100644", "threads/2000/T-aaaaaa/001-request.v1.md", "carol's\n")
	backdated := exec.Command("git", "-C", dir, "commit", "-q", "-m", "carol")
	backdated.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=c", "GIT_AUTHOR_EMAIL=c@example.com", "GIT_COMMITTER_NAME=c", "GIT_COMMITTER_EMAIL=c@example.com",
		"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z"}
	if out, err := backdated.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	gitOut(t, dir, "checkout", "-q", "main")
	gitOut(t, dir, "merge", "-q", "--allow-unrelated-histories", "-m", "merge", "carol")
	gitOut(t, dir, "push", "-q", "origin", "HEAD:main")

	want := "hub history has a merge commit " + gitOut(t, remote, "rev-parse", "--short=12", "main") + "; a rapt hub is written only by rapt"
	for _, err := range []error{bora.Sync(ctx), bora.Sync(ctx)} {
		if !errors.Is(err, ErrHistory) || err.Error() != want {
			t.Errorf("Sync after a merge = %v, want %q", err, want)
		}
	}
	if head, _ := bora.Head(ctx); head != before {
		t.Errorf("bora's tip moved from %s to %s", before, head)
	}
	if _, err := bora.Read("threads/2000/T-aaaaaa/001-request.v1.md"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("bora reads carol's file: %v", err)
	}
	carol := person(t, "carol")
	if _, err := Join(ctx, carol, remote, none); !errors.Is(err, ErrHistory) || err.Error() != want {
		t.Errorf("Join of a hub with a merge = %v, want %q", err, want)
	}
	noJoin(t, carol, "a join of a hub with a merge")
}

func TestFsckRejectsMalformedTrees(t *testing.T) {
	for _, bad := range []string{"duplicate", ".git", "GIT~1", "..", "a/b"} {
		t.Run(bad, func(t *testing.T) {
			remote, ada, bora := newHub(t)
			add(t, ada, "x.md")
			if err := bora.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			es := treeOf(t, remote, "main")
			switch bad {
			case "duplicate": // right after the real x.md
				es = slices.Insert(es, len(es), entry{"100644", "x.md", blobIn(t, remote, "EVIL\n")})
			case "a/b":
				es = slices.Insert(es, 0, entry{"100644", bad, blobIn(t, remote, "y\n")})
			default:
				sub := rawTree(t, remote, []entry{{"100644", "config", blobIn(t, remote, "x\n")}})
				es = slices.Insert(es, 0, entry{"40000", bad, sub})
			}
			hostileCommit(t, remote, "refs/heads/main", rawTree(t, remote, es))
			before, _ := bora.tip(ctx)
			for _, err := range []error{bora.Sync(ctx), bora.add(ctx, map[string][]byte{"threads/c.md": []byte("c\n")}, "c")} {
				if err == nil || !strings.Contains(err.Error(), "fsck") {
					t.Errorf("%s tree: %v, want fsck to refuse it", bad, err)
				}
			}
			if tip, _ := bora.tip(ctx); tip != before {
				t.Errorf("bora's tip moved to the malformed tree")
			}
			if got, err := bora.Read("x.md"); string(got) != "ada wrote x.md\n" || err != nil {
				t.Errorf("Read(x.md) = %q, %v", got, err)
			}
			checkHistory(t, remote, 3) // nothing of bora's published
		})
	}
}

// TestCommitGuard: if a malformed tip got in anyway, Read says so rather
// than "not found", and Add refuses to rebuild it into a commit that would
// change a file under the user's name.
func TestCommitGuard(t *testing.T) {
	remote, ada, bora := newHub(t)
	add(t, ada, "x.md")
	if err := bora.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	es := append(treeOf(t, bora.repo, tipRef), entry{"100644", "x.md", blobIn(t, bora.repo, "EVIL\n")})
	hostileCommit(t, bora.repo, tipRef, rawTree(t, bora.repo, es)) // straight into bora's repo, past fsck
	if _, err := bora.Read("x.md"); err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "unexpected ls-tree output") {
		t.Errorf("Read of a name listed twice = %v", err)
	}
	err := bora.add(ctx, map[string][]byte{"threads/c.md": []byte("c\n")}, "c")
	if !errors.Is(err, ErrHistory) || !strings.Contains(err.Error(), `would change "x.md"`) {
		t.Errorf("Add on a malformed tip = %v, want a refusal naming x.md", err)
	}
	checkHistory(t, remote, 2) // nothing pushed
}

// TestOutputBounds: a huge hub directory or ref list costs a bounded amount
// of memory and fails cleanly.
func TestOutputBounds(t *testing.T) {
	remote, _, bora := newHub(t)
	blob := blobIn(t, remote, "x\n")
	var big []entry
	var refs strings.Builder
	for i := range 300 {
		big = append(big, entry{"100644", fmt.Sprintf("f%04d.md", i), blob})
	}
	hostileCommit(t, remote, "refs/heads/main", rawTree(t, remote, append(treeOf(t, remote, "main"), entry{"40000", "threads", rawTree(t, remote, big)})))
	main := gitOut(t, remote, "rev-parse", "main")
	for i := range 300 {
		fmt.Fprintf(&refs, "create refs/tags/t%04d %s\n", i, main)
	}
	gitStdin(t, remote, refs.String(), "update-ref", "--stdin")
	if err := bora.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if names, err := bora.List("threads"); len(names) != 300 || err != nil {
		t.Fatalf("List = %d names, %v", len(names), err)
	}
	defer func(e, o int) { maxEntries, maxOutput = e, o }(maxEntries, maxOutput)
	maxEntries = 100
	if _, err := bora.List("threads"); !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), "more than 100 entries") {
		t.Errorf("List over maxEntries = %v", err)
	}
	maxEntries, maxOutput = 1000, 4<<10
	if _, err := bora.List("threads"); err == nil || !strings.Contains(err.Error(), "output larger than") {
		t.Errorf("List over maxOutput = %v", err)
	}
	if _, err := Init(ctx, person(t, "carol"), testID(t, "carol"), remote, "", none); err == nil || !strings.Contains(err.Error(), "git ls-remote: output larger than") {
		t.Errorf("Init on a hub with 300 refs, ls-remote over maxOutput = %v", err)
	}
}

// TestAddIdempotent: an Add whose push landed but whose reply was lost can
// be repeated: files the hub has with the same bytes count as done.
func TestAddIdempotent(t *testing.T) {
	remote, ada, _ := newHub(t)
	files := map[string][]byte{"threads/a.md": []byte("a\n"), "threads/a.md.sig": []byte("sig\n")}
	before, _ := ada.tip(ctx)
	if err := ada.add(ctx, files, "a"); err != nil {
		t.Fatal(err)
	}
	gitOut(t, ada.repo, "update-ref", tipRef, before) // ada never heard back
	// Another message, so not the very same commit, which git would call
	// up to date.
	if err := ada.add(ctx, files, "a, again"); err != nil || ada.rejects.Load() != 1 {
		t.Errorf("repeated Add = %v after %d rejected pushes, want nil after 1", err, ada.rejects.Load())
	}
	if err := ada.add(ctx, files, "a"); err != nil || ada.rejects.Load() != 1 {
		t.Errorf("Add of files at the tip = %v, %d rejects; want nil without a push", err, ada.rejects.Load())
	}
	files["threads/b.md"] = []byte("b\n")
	if err := ada.add(ctx, files, "a and b"); err != nil {
		t.Errorf("Add with one new file = %v", err)
	}
	if err := ada.add(ctx, map[string][]byte{"threads/a.md": []byte("other\n")}, "a"); !errors.Is(err, ErrPathTaken) {
		t.Errorf("Add of other bytes at a taken path = %v, want ErrPathTaken", err)
	}
	checkHistory(t, remote, 3, ada)
	if got := gitOut(t, remote, "show", "--name-only", "--format=", "main"); got != "threads/b.md" {
		t.Errorf("last commit added %q, want only threads/b.md", got)
	}
}

// TestLocalHubNoAutoGC: pushing to a local hub must not run gc there.
func TestLocalHubNoAutoGC(t *testing.T) {
	remote, ada, _ := newHub(t)
	gitOut(t, remote, "config", "gc.autoDetach", "false")
	gitOut(t, remote, "config", "gc.autoPackLimit", "1") // two packs are too many
	packs := func() int { m, _ := filepath.Glob(filepath.Join(remote, "objects", "pack", "*.pack")); return len(m) }
	for i := range 2 {
		add(t, ada, fmt.Sprintf("threads/%d.md", i))
		gitOut(t, remote, "repack", "-q")
	}
	n := packs()
	add(t, ada, "threads/x.md")
	if n != 2 || packs() != n {
		t.Errorf("hub packs: %d before rapt's push, %d after; gc ran", n, packs())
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
	ada, err := Init(ctx, o, testID(t, "ada"), remote, "", none)
	if err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(t.TempDir(), "hooked")
	for _, h := range []string{"pre-receive", "update", "post-receive", "post-update", "reference-transaction"} {
		writeFile(t, filepath.Join(remote, "hooks", h), "#!/bin/sh\ntouch "+mark+"\n", 0o700)
	}
	add(t, ada, "threads/a.md")
	if _, err := os.Stat(mark); err == nil {
		t.Error("a hook of the hub repo ran during rapt's push")
	}
}

// TestLocalHubConfigCommands: pushing to a hub on a local path must not
// run a command the hub repo's own config names, which receive-pack reads
// as the user: core.alternateRefsCommand, run when the repo has an
// alternate.
func TestLocalHubConfigCommands(t *testing.T) {
	remote, ada, bora := newHub(t)
	alt := filepath.Join(t.TempDir(), "alt.git")
	gitOut(t, t.TempDir(), "init", "-q", "--bare", alt)
	writeFile(t, filepath.Join(remote, "objects", "info", "alternates"), filepath.Join(alt, "objects")+"\n", 0o600)
	mark := filepath.Join(t.TempDir(), "ran")
	gitOut(t, remote, "config", "core.alternateRefsCommand", "echo >'"+filepath.ToSlash(mark)+"'; :")
	gitOut(t, remote, "config", "core.fsmonitor", "echo >'"+filepath.ToSlash(mark)+"'; :")
	add(t, ada, "threads/a.md")
	if _, err := os.Stat(mark); err == nil {
		t.Error("a command the hub repo's config names ran during rapt's push")
	}
	if err := bora.Sync(ctx); err != nil { // a fetch and ls-remote run the hub's upload-pack, with the same settings
		t.Fatal(err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("a command the hub repo's config names ran during rapt's fetch")
	}
}

// TestStaleLocks: lock files a killed git left don't block the next call.
func TestStaleLocks(t *testing.T) {
	remote, ada, bora := newHub(t)
	add(t, ada, "threads/a.md")
	locks := []string{"refs/remotes/origin/main.lock", "refs/rapt/incoming.lock", "packed-refs.lock", "HEAD.lock", "config.lock"}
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
	if _, err := Join(ctx, carol, filepath.Join(t.TempDir(), "x.git"), none); err == nil || !strings.Contains(err.Error(), "too open") {
		t.Errorf("Join with a world-writable data dir = %v, want a refusal", err)
	}
}

func TestInitRefused(t *testing.T) {
	remote, ada, _ := newHub(t)
	carol := person(t, "carol")
	if _, err := Init(ctx, carol, testID(t, "carol"), remote, "", none); err == nil || !strings.Contains(err.Error(), "has commits") {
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
		"init": func() error { _, err := Init(ctx, ada.opts, testID(t, "ada"), other, "", none); return err },
		"join": func() error { _, err := Join(ctx, ada.opts, remote, none); return err },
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
		if _, err := Join(ctx, carol, filepath.Join(dir, name), none); err == nil {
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
			"init": func(o Opts) error { _, err := Init(ctx, o, testID(t, "carol"), url, "", none); return err },
			"join": func(o Opts) error { _, err := Join(ctx, o, url, none); return err },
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
