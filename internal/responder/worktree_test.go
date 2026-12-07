package responder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/config"
)

// worktreeRepo is a project's folder on branch main: its commit, then
// what is on disk over it. See TestWorktreeSnapshot.
func worktreeRepo(t *testing.T) string {
	t.Helper()
	repo := newRepo(t, map[string]string{
		"src/x.go":       "package x\n\nfunc Old() {}\n",
		"src/same.go":    "package x\n",
		"gone.txt":       "deleted on disk\n",
		"secret.cfg":     "ENCRYPTED\n",
		".gitattributes": "secret.cfg filter=crypt\nexported export-ignore\n",
		".gitignore":     "node_modules/\n*.log\nnotes/\nCLAUDE.md\nbuild/\n.env\n",
		".rapt/deny":     "build/private.json\n",
		".rapt/include":  "build/*.json\n",
	})
	writeFiles(t, repo, map[string]string{
		"src/x.go":                  "package x\n\nfunc New() {}\n\nfunc More() {}\n", // changed, not committed
		"src/new.go":                "package x\n\nfunc Untracked() {}\n",
		"secret.cfg":                "PLAINTEXT\n", // as a smudge filter would leave it
		"notes/plan.md":             "# Plan\n",    // ignored, read
		"CLAUDE.md":                 "# Agent notes\n",
		"node_modules/x.js":         "x\n", // ignored, not read
		"x.log":                     "log\n",
		".env":                      "TOKEN=" + sentinel + "\n",
		"build/schema.json":         "{}\n", // ignored, in .rapt/include
		"build/other.txt":           "x\n",
		"build/private.json":        "{}\n",                          // in .rapt/include and .rapt/deny: deny wins
		".rapt/include":             "build/*.json\n*.log\nbuild/\n", // widened on disk: not read
		".rapt/deny":                "# loosened on disk\n",
		"vendor/lib/.git/HEAD":      "ref: refs/heads/main\n", // a repository inside
		"vendor/lib/lib.go":         "package lib\n",
		"link.md":                   "->/etc/hostname",
		"docs/big.md":               strings.Repeat("x", MaxDiskFile+1),
		"src/deep/dir/untracked.md": "deep\n",
		"exported/x.md":             "export-ignore, as git archive leaves it out\n",
	})
	os.Remove(filepath.Join(repo, "gone.txt"))
	return repo
}

func folderPolicy(t *testing.T, repo string) Policy {
	t.Helper()
	pol, err := LoadPolicy(context.Background(), repo, "", gitEnv(t))
	if err != nil {
		t.Fatal(err)
	}
	return pol
}

// TestWorktreeSnapshot: with the folder on the mapped branch, the snapshot
// holds the commit with what is on disk over it: local changes, untracked
// files, ignored .md files and those the tip's .rapt/include names; a file
// deleted on disk is gone. Denied paths, .git, nested repositories,
// symlinks, files over the size cap and files with a filter stay out or at
// the commit, and on-disk edits of .rapt/include and .rapt/deny change
// nothing. What differs from the commit is reported, and the sources on it
// are marked uncommitted. Nothing in the folder changes.
func TestWorktreeSnapshot(t *testing.T) {
	repo := worktreeRepo(t)
	// A file touched, not changed: a git status would refresh the index.
	later := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(repo, "src", "same.go"), later, later)
	before := folderState(t, repo)

	pol := folderPolicy(t, repo)
	o := Opts{Paths: config.Paths{Data: t.TempDir()}, Repo: repo, Commit: pol.Commit, Branch: "main", Include: pol.Include, Env: gitEnv(t)}
	dir, skipped, changed, release, err := snapshot(context.Background(), o, pol.Commit, slices.Concat(DefaultDeny, pol.Deny))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var files []string
	for _, p := range listFiles(t, dir) {
		if st, _ := os.Stat(filepath.Join(dir, p)); st.Mode().IsRegular() {
			files = append(files, p)
		}
	}
	want := []string{".gitattributes", ".gitignore", ".rapt/deny", ".rapt/include", "CLAUDE.md", "build/schema.json", "notes/plan.md",
		"secret.cfg", "src/deep/dir/untracked.md", "src/new.go", "src/same.go", "src/x.go"}
	if !reflect.DeepEqual(files, want) {
		t.Errorf("snapshot holds\n%q\nwant\n%q", files, want)
	}
	for p, data := range map[string]string{"src/x.go": "package x\n\nfunc New() {}\n\nfunc More() {}\n", "secret.cfg": "ENCRYPTED\n", "CLAUDE.md": "# Agent notes\n"} {
		if b, _ := os.ReadFile(filepath.Join(dir, p)); string(b) != data {
			t.Errorf("%s = %q, want %q", p, b, data)
		}
	}
	wantChanged := []string{".rapt/deny", ".rapt/include", "CLAUDE.md", "build/schema.json", "notes/plan.md", "src/deep/dir/untracked.md", "src/new.go", "src/x.go"}
	if got := slices.Sorted(maps.Keys(changed)); !reflect.DeepEqual(got, wantChanged) {
		t.Errorf("changed %q, want %q", got, wantChanged)
	}
	if len(skipped) != 1 || skipped[0].Path != "docs/big.md" || !strings.Contains(skipped[0].Why, "larger than 4 MiB on disk") {
		t.Errorf("skipped %+v, want docs/big.md for its size", skipped)
	}

	out := `{"answers":[{"id":"Q1","status":"answered","answer":"In New.","sources":["src/x.go:3","src/same.go:1","notes/plan.md:1"]}]}`
	answers, _, err := validate(context.Background(), []byte(out), []int{1}, dir, changed)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := answers[0].Sources, []string{"src/x.go:3 (uncommitted)", "src/same.go:1", "notes/plan.md:1 (uncommitted)"}; !reflect.DeepEqual(got, want) {
		t.Errorf("sources %q, want %q", got, want)
	}
	// Validate, as rapt_draft_answer checks a draft, reads the same.
	if a, err := Validate(context.Background(), o, []byte(out), []int{1}); err != nil || a[0].Sources[0] != "src/x.go:3 (uncommitted)" {
		t.Errorf("Validate: %v, %v", a, err)
	}
	// The committed file's lines, not the folder's, fail at the tip only.
	if _, err := Validate(context.Background(), Opts{Paths: o.Paths, Repo: repo, Env: o.Env}, []byte(out), []int{1}); err == nil {
		t.Error("Validate without the branch took the folder's src/x.go:3 or notes/plan.md")
	}
	if after := folderState(t, repo); !reflect.DeepEqual(after, before) {
		t.Errorf("the folder changed:\nbefore %v\nafter  %v", before, after)
	}
}

// folderState is every path of repo with its size, mode and modification
// time, and the bytes of its index: what a write would change.
func folderState(t *testing.T, repo string) map[string]string {
	t.Helper()
	m := map[string]string{}
	filepath.WalkDir(repo, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := os.Lstat(p)
		if err == nil {
			m[p] = fmt.Sprint(st.Mode(), " ", st.ModTime(), " ", st.Size())
		}
		return nil
	})
	b, _ := os.ReadFile(filepath.Join(repo, ".git", "index"))
	m["index"] = string(b)
	return m
}

// TestWorktreeOffBranch: with the folder on another branch, or detached,
// the snapshot holds the mapped branch's commit only, and says so once.
func TestWorktreeOffBranch(t *testing.T) {
	repo := worktreeRepo(t)
	pol := folderPolicy(t, repo)
	for _, how := range [][]string{{"checkout", "-q", "-b", "other"}, {"checkout", "-q", "--detach"}} {
		cmd := exec.Command("git", append([]string{"-C", repo}, how...)...)
		cmd.Env = gitEnv(t)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", how, err, out)
		}
		o := Opts{Paths: config.Paths{Data: t.TempDir()}, Repo: repo, Commit: pol.Commit, Branch: "main", Include: pol.Include, Env: gitEnv(t)}
		dir, skipped, changed, release, err := snapshot(context.Background(), o, pol.Commit, slices.Concat(DefaultDeny, pol.Deny))
		if err != nil {
			t.Fatal(err)
		}
		where := map[string]string{"-b": "other", "--detach": "a detached HEAD"}[how[2]]
		note := repo + " is on " + where + ": only main's committed files were read"
		if len(skipped) != 1 || skipped[0] != (skip{Kind: "note", Why: note}) {
			t.Errorf("%v: skipped %+v, want the one note %q", how, skipped, note)
		}
		if len(changed) > 0 {
			t.Errorf("%v: changed %v", how, changed)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "src", "x.go")); string(b) != "package x\n\nfunc Old() {}\n" {
			t.Errorf("%v: src/x.go = %q, want the commit's", how, b)
		}
		if _, err := os.Stat(filepath.Join(dir, "src", "new.go")); err == nil {
			t.Errorf("%v: the snapshot holds an untracked file", how)
		}
		release()
	}
}

// TestPolicyInclude: .rapt/include is read from the commit, like
// .rapt/deny; a "!" line or a malformed glob fails the load.
func TestPolicyInclude(t *testing.T) {
	repo := worktreeRepo(t)
	pol := folderPolicy(t, repo)
	if !reflect.DeepEqual(pol.Include, []string{"build/*.json"}) || !reflect.DeepEqual(pol.Deny, []string{"build/private.json"}) {
		t.Errorf("policy %+v: want the commit's include and deny, not the folder's", pol)
	}
	for _, bad := range []string{"!build/\n", "build/[a-\n"} {
		r := newRepo(t, map[string]string{".rapt/include": bad})
		if _, err := LoadPolicy(context.Background(), r, "", gitEnv(t)); err == nil || !strings.Contains(err.Error(), ".rapt/include") {
			t.Errorf("include %q: %v", bad, err)
		}
	}
}

// TestFolder: the research guard's set is the snapshot's. On the branch:
// what the snapshot takes from disk, minus what it keeps at the commit (a
// file with a filter: its bytes on disk are not those). Off it: the tip's
// files unchanged on disk only. A directory Grep must read only files of
// the set.
func TestFolder(t *testing.T) {
	ctx := context.Background()
	repo := worktreeRepo(t)
	pol := folderPolicy(t, repo)
	f, err := OpenFolder(ctx, repo, "main", pol.Commit, pol, gitEnv(t))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !f.OnBranch {
		t.Fatal("the folder is on main")
	}
	allowed := []string{".", "src", "src/x.go", "src/same.go", "src/new.go", "notes", "notes/plan.md", "CLAUDE.md", "build/schema.json",
		"src/deep/dir/untracked.md", ".rapt/deny", "node_modules"}
	refused := map[string]string{
		"secret.cfg": "filter", "node_modules/x.js": "git ignores it", "x.log": "git ignores it", ".env": ".rapt/deny keep it",
		"build/other.txt": "git ignores it", "build/private.json": ".rapt/deny keep it", "vendor/lib/lib.go": "submodule or a repository",
		"vendor/lib": "submodule or a repository", "docs/big.md": "larger than", "gone.txt": "not in the project's folder", ".git/config": "git's own",
		"exported/x.md": "export-ignore",
	}
	for _, p := range allowed {
		if why := f.Why(ctx, p); why != "" {
			t.Errorf("Why(%s) = %q, want allowed", p, why)
		}
	}
	for p, want := range refused {
		if why := f.Why(ctx, p); !strings.Contains(why, want) {
			t.Errorf("Why(%s) = %q, want %q", p, why, want)
		}
	}
	all := func(string) bool { return true }
	only := func(ext string) func(string) bool { return func(p string) bool { return strings.HasSuffix(p, ext) } }
	tip := func(string) (TipEntry, bool) { return TipEntry{Mode: "100644"}, true }
	for _, c := range []struct {
		dir      string
		searched func(string) bool
		want     string
	}{
		{"src", all, ""},
		{"src", only(".go"), ""},
		{".", only(".cfg"), "filter"},
		{".", only(".go"), "holds \"vendor/lib/lib.go\", which it is in a submodule or a repository"},
		{".", only("big.md"), "larger than"},
		{"exported", all, "export-ignore"},
		{"node_modules", all, "ignored by git"},
		{"notes", all, "ignored by git"},
	} {
		if why := f.WhySearch(ctx, c.dir, c.searched, tip); !strings.Contains(why, c.want) || (c.want == "") != (why == "") {
			t.Errorf("WhySearch(%s) = %q, want %q", c.dir, why, c.want)
		}
	}

	// Off the branch: the tip's files that are unchanged on disk.
	cmd := exec.Command("git", "-C", repo, "checkout", "-q", "-b", "other")
	cmd.Env = gitEnv(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("checkout: %v\n%s", err, out)
	}
	off, err := OpenFolder(ctx, repo, "main", pol.Commit, pol, gitEnv(t))
	if err != nil {
		t.Fatal(err)
	}
	defer off.Close()
	if off.OnBranch || off.Where != "other" {
		t.Fatalf("OnBranch %v, Where %q", off.OnBranch, off.Where)
	}
	for _, p := range []string{".", "src", "src/same.go", ".gitignore"} {
		if why := off.Why(ctx, p); why != "" {
			t.Errorf("off the branch: Why(%s) = %q, want allowed", p, why)
		}
	}
	for p, want := range map[string]string{"src/x.go": "differs on disk", "src/new.go": "not in the tip of main", "notes/plan.md": "not in the tip of main",
		"secret.cfg": "differs on disk", ".env": ".rapt/deny keep it"} {
		why := off.Why(ctx, p)
		if !strings.Contains(why, want) || want != ".rapt/deny keep it" && !strings.Contains(why, "is on other: only main's committed files were read") {
			t.Errorf("off the branch: Why(%s) = %q, want %q", p, why, want)
		}
	}
	out, _ := Command(ctx, repo, gitEnv(t), "ls-tree", "-r", "-z", "--full-tree", pol.Commit).Output()
	tree := ParseTree(string(out))
	inTip := func(p string) (TipEntry, bool) { e, ok := tree[p]; return e, ok }
	for _, c := range []struct {
		dir      string
		searched func(string) bool
		want     string
	}{
		{"src", only("same.go"), ""},
		{"src", only("x.go"), "differs on disk"},
		{"src", only("new.go"), "not in the mapped branch's tip"},
	} {
		if why := off.WhySearch(ctx, c.dir, c.searched, inTip); !strings.Contains(why, c.want) || (c.want == "") != (why == "") {
			t.Errorf("off the branch: WhySearch(%s) = %q, want %q", c.dir, why, c.want)
		}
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

// git runs git in repo for a test, failing it on an error.
func gitT(t *testing.T, repo string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgSign=false"}, args...)...)
	cmd.Env = gitEnv(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// TestWorktreeRunsNoFilter: reading the folder never runs a clean filter
// or a filter process the repo's config names, which git would run, as the
// person, to compare a changed file with the commit: not for a snapshot,
// nor for the guard on or off the branch.
func TestWorktreeRunsNoFilter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the filter is a shell command")
	}
	ctx := context.Background()
	repo := newRepo(t, map[string]string{".gitattributes": "*.txt filter=x\n", "a.txt": "a\n", "b.go": "package b\n"})
	marker := filepath.Join(t.TempDir(), "ran")
	gitT(t, repo, "config", "filter.x.clean", "sh -c 'touch "+marker+"; cat'")
	gitT(t, repo, "config", "filter.x.process", "sh -c 'touch "+marker+"'")
	gitT(t, repo, "config", "filter.x.required", "true")
	// Changed, its size kept, and racily clean (its mtime the index's): to
	// compare it with the commit, git would clean it.
	writeFiles(t, repo, map[string]string{"a.txt": "b\n", "b.go": "package b\n\n// changed\n"})
	same := time.Now().Truncate(time.Second)
	for _, p := range []string{"a.txt", ".git/index"} {
		os.Chtimes(filepath.Join(repo, p), same, same)
	}
	// The case is real: git diff-index, as rapt ran it before, runs it.
	Command(ctx, repo, gitEnv(t), "diff-index", "HEAD").Run()
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("git diff-index ran no filter here (%v): the test checks nothing", err)
	}
	os.Remove(marker)
	for _, p := range []string{"a.txt", ".git/index"} {
		os.Chtimes(filepath.Join(repo, p), same, same)
	}
	pol := folderPolicy(t, repo)
	o := Opts{Paths: config.Paths{Data: t.TempDir()}, Repo: repo, Commit: pol.Commit, Branch: "main", Env: gitEnv(t)}
	_, _, changed, release, err := snapshot(ctx, o, pol.Commit, DefaultDeny)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if !changed["b.go"] || changed["a.txt"] {
		t.Errorf("changed %v: want b.go, and a.txt, filtered, at the commit", changed)
	}
	f, err := OpenFolder(ctx, repo, "main", pol.Commit, pol, gitEnv(t))
	if err != nil {
		t.Fatal(err)
	}
	f.Why(ctx, "a.txt")
	f.WhySearch(ctx, ".", func(string) bool { return true }, func(string) (TipEntry, bool) { return TipEntry{}, false })
	f.Close()
	// On another branch, switched to without git touching the folder.
	gitT(t, repo, "update-ref", "refs/heads/other", "HEAD")
	gitT(t, repo, "symbolic-ref", "HEAD", "refs/heads/other")
	off, err := OpenFolder(ctx, repo, "main", pol.Commit, pol, gitEnv(t))
	if err != nil {
		t.Fatal(err)
	}
	if why := off.Why(ctx, "b.go"); !strings.Contains(why, "differs on disk") {
		t.Errorf("off the branch, b.go: %q", why)
	}
	off.Close()
	if _, err := os.Stat(marker); err == nil {
		t.Error("a filter the repo's config names ran")
	}
}

// TestFilterNeverUnset: a filter set anywhere stays set: info/attributes
// or the user's attributes file saying "* -filter" changes nothing, and a
// filter set through a macro, in a .gitattributes below the top, in the
// folder's own .gitattributes or in info/attributes counts.
func TestFilterNeverUnset(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t, map[string]string{
		".gitattributes":      "secret.cfg filter=crypt\n[attr]vault filter=git-crypt diff=git-crypt\nkeys/* vault\n",
		"secret.cfg":          "ENCRYPTED\n",
		"keys/a.key.txt":      "ENCRYPTED\n",
		"deep/.gitattributes": "*.bin filter=lfs\n",
		"deep/x/y.bin":        "pointer\n",
		"plain.txt":           "x\n",
	})
	home := t.TempDir()
	attrs := filepath.Join(home, "attributes")
	writeFiles(t, home, map[string]string{"attributes": "* -filter\n"})
	gitT(t, repo, "config", "core.attributesFile", attrs)
	writeFiles(t, repo, map[string]string{
		".git/info/attributes": "* -filter\n!filter\nnotes.md filter=lfs\n",
		"secret.cfg":           "PLAINTEXT\n",
		"keys/a.key.txt":       "PLAINTEXT\n",
		"deep/x/y.bin":         "big binary\n",
		"new/.gitattributes":   "*.cfg filter=crypt\n", // untracked, on disk only
		"new/n.cfg":            "PLAINTEXT\n",
		"notes.md":             "smudged\n",
		"plain.txt":            "changed\n",
	})
	pol := folderPolicy(t, repo)
	o := Opts{Repo: repo, Commit: pol.Commit, Env: gitEnv(t)}
	ps := []string{"secret.cfg", "keys/a.key.txt", "deep/x/y.bin", "new/n.cfg", "notes.md", "plain.txt"}
	got, err := filtered(ctx, o, pol.Commit, ps)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"secret.cfg": true, "keys/a.key.txt": true, "deep/x/y.bin": true, "new/n.cfg": true, "notes.md": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("filtered %v, want %v", got, want)
	}
	o.Paths, o.Branch = config.Paths{Data: t.TempDir()}, "main"
	dir, _, changed, release, err := snapshot(ctx, o, pol.Commit, DefaultDeny)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if b, _ := os.ReadFile(filepath.Join(dir, "secret.cfg")); string(b) != "ENCRYPTED\n" {
		t.Errorf("secret.cfg = %q, want the committed blob", b)
	}
	if got := slices.Sorted(maps.Keys(changed)); !reflect.DeepEqual(got, []string{"new/.gitattributes", "plain.txt"}) {
		t.Errorf("changed %v", got)
	}
	f, err := OpenFolder(ctx, repo, "main", pol.Commit, pol, gitEnv(t))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, p := range []string{"secret.cfg", "keys/a.key.txt", "new/n.cfg", "notes.md"} {
		if why := f.Why(ctx, p); !strings.Contains(why, "filter") {
			t.Errorf("Why(%s) = %q, want the filter", p, why)
		}
	}
}

// TestOpenInNoSymlink: a directory swapped for a symlink after the folder
// was listed doesn't lead the read elsewhere, inside the folder or out of
// it, and a repository inside is told apart.
func TestOpenInNoSymlink(t *testing.T) {
	repo := newRepo(t, map[string]string{"notes/plan.md": "# plan\n", "a.txt": "a\n"})
	writeFiles(t, repo, map[string]string{"secret/k.md": "key\n", "sub/.git/HEAD": "x\n", "sub/s.md": "s\n"})
	if b, err := readDisk(repo, "notes/plan.md"); err != nil || string(b) != "# plan\n" {
		t.Fatalf("readDisk(notes/plan.md) = %q, %v", b, err)
	}
	// notes/ swapped for a link to .git, to secret/, or out of the folder.
	os.RemoveAll(filepath.Join(repo, "notes"))
	for _, target := range []string{".git", "secret", filepath.Join(repo, ".git")} {
		os.Remove(filepath.Join(repo, "notes"))
		if err := os.Symlink(target, filepath.Join(repo, "notes")); err != nil {
			t.Log("no symlinks here:", err) // Windows without the privilege
			break
		}
		for _, p := range []string{"notes/config", "notes/k.md", "notes/HEAD"} {
			if b, err := readDisk(repo, p); err == nil {
				t.Errorf("readDisk(%s) through notes -> %s = %q", p, target, b)
			}
		}
	}
	if err := os.Symlink("a.txt", filepath.Join(repo, "link.md")); err == nil {
		if _, err := readDisk(repo, "link.md"); !errors.Is(err, errGone) {
			t.Errorf("readDisk(link.md) = %v, want errGone", err)
		}
	}
	if _, err := readDisk(repo, "sub/s.md"); !errors.Is(err, errNested) {
		t.Errorf("readDisk(sub/s.md) = %v, want errNested", err)
	}
}

// readDisk reads the file at p of the folder top as the snapshot does:
// through openIn, a regular file only.
func readDisk(top, p string) ([]byte, error) {
	f, err := openIn(top, p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, errGone
	}
	return io.ReadAll(f)
}

// TestWorktreeSizes: a file's size is compared with its blob's before any
// byte is: another size is a change. A file over MaxDiskFile is never read
// nor hashed: the commit's stays, and the transcript says so only when its
// size changed; the guard refuses it. Past diskTotal bytes taken from the
// folder, tracked changes first, the commit's versions stay, and one note
// says how many files were left.
func TestWorktreeSizes(t *testing.T) {
	ctx := context.Background()
	big := strings.Repeat("x", MaxDiskFile+10)
	repo := newRepo(t, map[string]string{"big.bin": big, "same.bin": big, "a.txt": "aaaa\n", "b.txt": "bbbb\n"})
	writeFiles(t, repo, map[string]string{
		"big.bin":  big + "more", // another size
		"same.bin": strings.Repeat("y", MaxDiskFile+10),
		"a.txt":    "AAAAAAAA\n", // tracked changes: 9 bytes each
		"b.txt":    "BBBBBBBB\n",
		"u1.md":    "untracked, left out for the cap\n",
	})
	pol := folderPolicy(t, repo)
	defer func(n int) { diskTotal = n }(diskTotal)
	diskTotal = 20 // both tracked changes, not the untracked file
	o := Opts{Paths: config.Paths{Data: t.TempDir()}, Repo: repo, Commit: pol.Commit, Branch: "main", Env: gitEnv(t)}
	dir, skipped, changed, release, err := snapshot(ctx, o, pol.Commit, DefaultDeny)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if got := slices.Sorted(maps.Keys(changed)); !reflect.DeepEqual(got, []string{"a.txt", "b.txt"}) {
		t.Errorf("changed %v, want the tracked changes within the cap", got)
	}
	want := []skip{
		{Kind: "skipped", Path: "big.bin", Why: "larger than 4 MiB on disk: main's committed version was read, if it has one"},
		{Kind: "note", Why: "the files taken from " + repo + " over main's commit reached 0 MiB: for 1 more, the committed version was read, if there is one"},
	}
	if !reflect.DeepEqual(skipped, want) {
		t.Errorf("skipped\n%+v\nwant\n%+v", skipped, want)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "same.bin")); string(b) != big {
		t.Error("same.bin is not the commit's")
	}

	// The size alone tells: the right blob id with another size differs.
	writeFiles(t, repo, map[string]string{"c.txt": "cccc\n"})
	id, _ := blobID(strings.NewReader("cccc\n"), 5, false)
	if differs(repo, "c.txt", TipEntry{ID: id, Size: 5}, false) || !differs(repo, "c.txt", TipEntry{ID: id, Size: 6}, false) {
		t.Error("differs does not go by the size first")
	}
	f, err := OpenFolder(ctx, repo, "main", pol.Commit, pol, gitEnv(t))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, p := range []string{"big.bin", "same.bin"} {
		if why := f.Why(ctx, p); !strings.Contains(why, "larger than 4 MiB") {
			t.Errorf("Why(%s) = %q", p, why)
		}
	}
}

// TestWorktreeHardLinks: an untracked or changed file with another hard
// link, which may be a file outside the folder, is skipped, with a
// transcript line, and the guard refuses it; an unchanged tracked one is
// the commit's and may be read.
func TestWorktreeHardLinks(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t, map[string]string{"kept.txt": "kept\n", "changed.txt": "old\n"})
	outside := filepath.Join(t.TempDir(), "outside.txt")
	writeFiles(t, filepath.Dir(outside), map[string]string{"outside.txt": "SECRET\n"})
	if err := os.Link(outside, filepath.Join(repo, "notes.md")); err != nil {
		t.Skip("no hard links here:", err)
	}
	os.Remove(filepath.Join(repo, "changed.txt"))
	writeFiles(t, filepath.Dir(outside), map[string]string{"changed.txt": "new, linked\n"})
	if err := os.Link(filepath.Join(filepath.Dir(outside), "changed.txt"), filepath.Join(repo, "changed.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(repo, "kept.txt"), filepath.Join(filepath.Dir(outside), "kept.txt")); err != nil {
		t.Fatal(err)
	}
	pol := folderPolicy(t, repo)
	o := Opts{Paths: config.Paths{Data: t.TempDir()}, Repo: repo, Commit: pol.Commit, Branch: "main", Env: gitEnv(t)}
	dir, skipped, changed, release, err := snapshot(ctx, o, pol.Commit, DefaultDeny)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if len(changed) > 0 {
		t.Errorf("changed %v, want none", changed)
	}
	why := "it has another hard link, which may be a file outside the folder: main's committed version was read, if it has one"
	if want := []skip{{Kind: "skipped", Path: "changed.txt", Why: why}, {Kind: "skipped", Path: "notes.md", Why: why}}; !reflect.DeepEqual(skipped, want) {
		t.Errorf("skipped\n%+v\nwant\n%+v", skipped, want)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "changed.txt")); string(b) != "old\n" {
		t.Errorf("changed.txt = %q, want the commit's", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "notes.md")); err == nil {
		t.Error("the snapshot holds notes.md")
	}
	f, err := OpenFolder(ctx, repo, "main", pol.Commit, pol, gitEnv(t))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for p, want := range map[string]string{"notes.md": "hard link", "changed.txt": "hard link", "kept.txt": ""} {
		if why := f.Why(ctx, p); !strings.Contains(why, want) || (want == "") != (why == "") {
			t.Errorf("Why(%s) = %q, want %q", p, why, want)
		}
	}
	out, _ := Command(ctx, repo, gitEnv(t), "ls-tree", "-r", "-z", "-l", "--full-tree", pol.Commit).Output()
	tree := ParseTree(string(out))
	if why := f.WhySearch(ctx, ".", func(p string) bool { return strings.HasSuffix(p, ".md") }, func(p string) (TipEntry, bool) { e, ok := tree[p]; return e, ok }); !strings.Contains(why, "notes.md") {
		t.Errorf("WhySearch(.) = %q, want notes.md refused", why)
	}
}
