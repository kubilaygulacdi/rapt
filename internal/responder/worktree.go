package responder

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// MaxDiskFile is the largest file the answering side reads from a
// project's folder rather than from its commit, in bytes.
const MaxDiskFile = 4 << 20

// The answering side reads a project mapped to folder F and branch B as
// B's committed files, and, only while F's checkout is on B, what is on
// disk in F over them (docs/design.md §2.5):
//   - tracked files with local changes, staged or not; one deleted on disk
//     is gone;
//   - untracked files git doesn't ignore;
//   - ignored files named *.md or *.markdown (any case), and ignored files
//     the tip's .rapt/include names.
//
// Whatever they say, these stay out: DefaultDeny and the tip's .rapt/deny,
// .git paths, files under a submodule or a nested repository, symlinks,
// files larger than MaxDiskFile on disk, and files whose git attributes
// name a filter (git-crypt, transcrypt, LFS…), whose bytes on disk are not
// the committed ones: those are read from the commit, never from disk.
// Nothing here writes into F: every git command runs with
// --no-optional-locks (Command) and the work tree pinned to F.

// readableIgnored reports whether p, an ignored file, may be read anyway:
// a Markdown file, or one include names.
func readableIgnored(p string, include []string) bool {
	l := strings.ToLower(path.Base(p))
	return strings.HasSuffix(l, ".md") || strings.HasSuffix(l, ".markdown") || denied(p, include)
}

// wt returns a git command on o.Repo's working folder, pinned to it: the
// repo's config, which an agent working in it may be able to write, could
// name another folder as its work tree (core.worktree).
func wt(ctx context.Context, o Opts, args ...string) *exec.Cmd {
	return git(ctx, o, append([]string{"--work-tree=" + o.Repo}, args...)...)
}

// OnBranch reports whether the checkout of repo, a project's folder, is
// on branch, so that the answering side reads its working folder too;
// when it is not, where is the branch it is on, or "a detached HEAD". env
// is git's environment.
func OnBranch(ctx context.Context, repo, branch string, env []string) (on bool, where string) {
	out, err := git(ctx, Opts{Repo: repo, Env: env}, "symbolic-ref", "-q", "HEAD").Output()
	head := strings.TrimSpace(string(out))
	if err == nil && head == "refs/heads/"+branch {
		return true, ""
	}
	if b, ok := strings.CutPrefix(head, "refs/heads/"); err == nil && ok {
		return false, b
	}
	return false, "a detached HEAD"
}

// OffBranch is the one line that says the folder repo is on where, not on
// branch, so only branch's committed files were read.
func OffBranch(repo, where, branch string) string {
	return fmt.Sprintf("%s is on %s: only %s's committed files were read", repo, where, branch)
}

// change is a path of the working folder that may differ from the commit.
type change struct {
	path    string
	tracked bool // in the commit or the index: else untracked or ignored
}

// changes lists the paths of o.Repo's working folder that may differ from
// commit: tracked ones git sees changed or deleted (diff-index, which
// compares the commit with the files on disk), and, unless trackedOnly,
// untracked ones git doesn't ignore and ignored ones readableIgnored
// takes. Gitlinks and nested repositories are passed over.
func changes(ctx context.Context, o Opts, commit string, trackedOnly bool) ([]change, error) {
	out, err := wt(ctx, o, "diff-index", "-z", "--no-renames", "--ignore-submodules=all", commit).Output()
	if err != nil {
		return nil, fmt.Errorf("git diff-index: %w", err)
	}
	var cs []change
	f := strings.Split(string(out), "\x00") // :<mode> <mode> <object> <object> <status> NUL <path> NUL
	for i := 0; i+1 < len(f); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(f[i], ":"))
		if len(meta) != 5 || !strings.HasPrefix(f[i], ":") {
			return nil, fmt.Errorf("git diff-index: malformed entry %.100q", f[i])
		}
		if meta[0] != "160000" && meta[1] != "160000" {
			cs = append(cs, change{path: f[i+1], tracked: true})
		}
	}
	for _, ignored := range []bool{false, true} {
		if trackedOnly {
			break
		}
		args := []string{"ls-files", "-z", "--others", "--exclude-standard"}
		if ignored {
			args = append(args, "--ignored")
		}
		out, err := wt(ctx, o, args...).Output()
		if err != nil {
			return nil, fmt.Errorf("git ls-files: %w", err)
		}
		for p := range strings.SplitSeq(string(out), "\x00") {
			if p != "" && !strings.HasSuffix(p, "/") && (!ignored || readableIgnored(p, o.Include)) { // p/ is a nested repository
				cs = append(cs, change{path: p})
			}
		}
	}
	return cs, nil
}

// filtered is the paths of ps that git attributes name a filter for,
// in the commit's attributes (with the repo's info/attributes and the
// user's) or in the working folder's: either may be the one that says the
// bytes on disk are not the committed ones. Where git can't read
// attributes from a commit (before 2.40), the commit's root .gitattributes
// is read instead.
func filtered(ctx context.Context, o Opts, commit string, ps []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ps) == 0 {
		return out, nil
	}
	in := strings.Join(ps, "\x00") + "\x00"
	read := func(args ...string) error {
		cmd := wt(ctx, o, append([]string{"check-attr", "-z", "--stdin"}, args...)...)
		cmd.Stdin = strings.NewReader(in)
		b, err := cmd.Output()
		if err != nil {
			return err
		}
		f := strings.Split(string(b), "\x00") // <path> NUL filter NUL <value> NUL
		for i := 0; i+2 < len(f); i += 3 {
			if v := f[i+2]; v != "unspecified" && v != "unset" {
				out[f[i]] = true
			}
		}
		return nil
	}
	if err := read("filter"); err != nil {
		return nil, fmt.Errorf("git check-attr: %w", err)
	}
	if read(attrSource+commit, "filter") != nil {
		globs := rootAttr(ctx, o, commit, "filter")
		for _, p := range ps {
			if denied(p, globs) {
				out[p] = true
			}
		}
	}
	return out, nil
}

// nested reports whether the slash-separated path p of the folder root is
// below a directory, other than root itself, that holds a .git entry or
// is not a plain directory: a submodule's or a nested repository's files,
// or a path through a symlink.
func nested(root *os.Root, p string) bool {
	segs := strings.Split(p, "/")
	for i := 1; i < len(segs); i++ {
		d := strings.Join(segs[:i], "/")
		st, err := root.Lstat(filepath.FromSlash(d))
		if err != nil || !st.IsDir() {
			return true
		}
		if _, err := root.Lstat(filepath.FromSlash(d + "/.git")); err == nil {
			return true
		}
	}
	return false
}

// errGone is readDisk's error for a path that is no regular file on disk:
// missing, a symlink, a directory or a device.
var errGone = errors.New("no regular file")

// errLarge is readDisk's error for a file larger than MaxDiskFile.
var errLarge = fmt.Errorf("larger than %d MiB on disk", MaxDiskFile>>20)

// readDisk reads the regular file at the slash-separated path p of root,
// never through a symlink.
func readDisk(root *os.Root, p string) ([]byte, error) {
	name := filepath.FromSlash(p)
	st, err := root.Lstat(name)
	if err != nil || !st.Mode().IsRegular() {
		return nil, errGone
	}
	if st.Size() > MaxDiskFile {
		return nil, errLarge
	}
	f, err := root.OpenFile(name, os.O_RDONLY|safefs.NoFollow, 0)
	if err != nil {
		return nil, errGone
	}
	defer f.Close()
	if fst, err := f.Stat(); err != nil || !os.SameFile(st, fst) {
		return nil, errGone
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxDiskFile+1))
	if err != nil {
		return nil, fmt.Errorf("read %.100q: %w", p, err)
	} else if len(b) > MaxDiskFile {
		return nil, errLarge
	}
	return b, nil
}

// overlay puts over the snapshot in dir, which holds the files of commit,
// what o.Repo's working folder holds now (see the comment at the top),
// and returns the paths it wrote that differ from the commit, slash-
// separated, and the files it left at the commit or out for their size.
// A file the folder no longer holds as a regular file is removed. Paths
// export-ignore takes out of the commit stay out.
func overlay(ctx context.Context, o Opts, commit string, deny []string, dir string) (map[string]bool, []skip, error) {
	cs, err := changes(ctx, o, commit, false)
	if err != nil {
		return nil, nil, err
	}
	var ps []string
	for _, c := range cs {
		if fs.ValidPath(c.path) && !slices.ContainsFunc(strings.Split(c.path, "/"), gitName) && !denied(c.path, deny) {
			ps = append(ps, c.path)
		}
	}
	filters, err := filtered(ctx, o, commit, ps)
	if err != nil {
		return nil, nil, err
	}
	ignored, globs, _ := exportIgnored(ctx, o, commit, lsTreeOf(ps))
	exported := blobs{ignored: ignored, globs: globs}
	root, err := os.OpenRoot(o.Repo)
	if err != nil {
		return nil, nil, fmt.Errorf("open %s: %w", o.Repo, err)
	}
	defer root.Close()
	snap, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("open snapshot: %w", err)
	}
	defer snap.Close()
	changed := map[string]bool{}
	var skipped []skip
	// Removals first: a file in the commit may be a directory on disk now.
	var writes [][]byte
	var wpaths []string
	for _, p := range ps {
		if filters[p] || exported.exportIgnored(p) || nested(root, p) {
			continue // the commit's bytes, if any: never the ones on disk
		}
		b, err := readDisk(root, p)
		switch {
		case errors.Is(err, errGone):
			removeFile(dir, p)
		case errors.Is(err, errLarge):
			skipped = append(skipped, skip{Kind: "skipped", Path: p, Why: errLarge.Error() + ": " + o.Branch + "'s committed version was read, if it has one"})
		case err != nil:
			return nil, nil, err
		default:
			if old, err := snap.ReadFile(filepath.FromSlash(p)); err == nil && bytes.Equal(old, b) {
				continue
			}
			writes, wpaths = append(writes, b), append(wpaths, p)
		}
	}
	for i, p := range wpaths {
		if why := unportable(runtime.GOOS, p); why != "" {
			skipped = append(skipped, skip{Kind: "skipped", Path: p, Why: why})
			continue
		}
		target := filepath.Join(dir, filepath.FromSlash(p))
		os.RemoveAll(target)
		for d := path.Dir(p); d != "."; d = path.Dir(d) { // a file of the commit where the folder has a directory now
			if st, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(d))); err == nil && !st.IsDir() {
				os.Remove(filepath.Join(dir, filepath.FromSlash(d)))
			}
		}
		if err := writeFile(target, bytes.NewReader(writes[i])); err != nil {
			skipped = append(skipped, skip{Kind: "skipped", Path: p, Why: "the snapshot could not hold it"})
			continue
		}
		changed[p] = true
	}
	if gitDirLayout(dir) {
		return nil, nil, errors.New("the project's folder has a HEAD file with objects/ and refs/ (or a commondir file) at its root: " +
			"git would take the snapshot for a repository and could run commands its config names; refusing it")
	}
	return changed, skipped, nil
}

// lsTreeOf is ps, with the directories above them, as exportIgnored takes
// paths: as ls-tree -r -t -z lists them. A directory marked export-ignore
// takes what is below it, as git archive leaves it out whole.
func lsTreeOf(ps []string) string {
	var b strings.Builder
	dirs := map[string]bool{}
	for _, p := range ps {
		for d := path.Dir(p); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
			b.WriteString("040000 tree 0\t" + d + "\x00")
		}
		b.WriteString("100644 blob 0\t" + p + "\x00")
	}
	return b.String()
}

// removeFile removes the regular file at the slash-separated path p of the
// snapshot in dir, and then each directory above it left empty.
func removeFile(dir, p string) {
	target := filepath.Join(dir, filepath.FromSlash(p))
	if st, err := os.Lstat(target); err != nil || st.IsDir() || os.Remove(target) != nil {
		return
	}
	for d := path.Dir(p); d != "."; d = path.Dir(d) {
		if os.Remove(filepath.Join(dir, filepath.FromSlash(d))) != nil {
			return
		}
	}
}

// Folder is what the answering side may read of a project's folder, path
// by path, for the research agent's guard, which lets it read the files
// on disk: the set a snapshot holds (see the comment at the top). A file
// a snapshot would take from the commit, one whose attributes name a
// filter, or, with the folder on another branch, one that differs from
// the commit on disk, is refused: the bytes on disk are not those.
type Folder struct {
	o        Opts
	deny     []string
	root     *os.Root
	OnBranch bool            // the folder is on o.Branch: its working folder is read over o.Commit
	Where    string          // else the branch it is on, or "a detached HEAD"
	changed  map[string]bool // with OnBranch false, the tracked files that differ on disk from o.Commit
}

// OpenFolder opens repo, a project's folder mapped to branch, whose tip is
// commit, with pol, the policy at commit (LoadPolicy). env is git's
// environment. Close it when done.
func OpenFolder(ctx context.Context, repo, branch, commit string, pol Policy, env []string) (*Folder, error) {
	f := &Folder{o: Opts{Repo: repo, Branch: branch, Commit: commit, Include: pol.Include, Env: env}, deny: slices.Concat(DefaultDeny, pol.Deny)}
	f.OnBranch, f.Where = OnBranch(ctx, repo, branch, env)
	if !f.OnBranch {
		cs, err := changes(ctx, f.o, commit, true)
		if err != nil {
			return nil, err
		}
		f.changed = map[string]bool{}
		for _, c := range cs {
			if c.tracked {
				f.changed[c.path] = true
			}
		}
	}
	root, err := os.OpenRoot(repo)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", repo, err)
	}
	f.root = root
	return f, nil
}

// Close releases the folder.
func (f *Folder) Close() { f.root.Close() }

// Refusals, for the agent.
const (
	whyDenied   = "rapt's secret paths or the project's .rapt/deny keep it from rapt's answering agents"
	whyFilter   = "its git attributes name a filter (git-crypt, LFS…), so its bytes on disk are not the committed ones"
	whyNested   = "it is in a submodule or a repository inside the project"
	whyIgnored  = "git ignores it, and it is neither a .md file nor named in the tip's .rapt/include"
	whyNotThere = "it is not in the project's folder"
)

// offBranch says why a file outside the tip, or one that differs from it,
// is refused while the folder is on another branch.
func (f *Folder) offBranch(what string) string {
	return fmt.Sprintf("%s, and %s: the research agent reads only that", what, OffBranch(f.o.Repo, f.Where, f.o.Branch))
}

// inTip reports whether the tip holds rel, a file or a directory ("" for
// its root).
func (f *Folder) inTip(ctx context.Context, rel string) bool {
	return git(ctx, f.o, "cat-file", "-e", f.o.Commit+":"+rel).Run() == nil
}

// Why says why the answering side may not read rel, a file or a
// directory of the folder, slash-separated ("." for the folder itself),
// "" if it may. A directory is checked for itself: what a Grep of it
// reads, WhySearch checks.
func (f *Folder) Why(ctx context.Context, rel string) string {
	if rel == "." || rel == "" {
		return ""
	}
	switch {
	case !fs.ValidPath(rel) || slices.ContainsFunc(strings.Split(rel, "/"), gitName):
		return "the research agent never reads git's own files"
	case denied(rel, f.deny):
		return whyDenied
	}
	st, err := f.root.Lstat(filepath.FromSlash(rel))
	file := err == nil && st.Mode().IsRegular()
	if !f.OnBranch {
		switch {
		case !f.inTip(ctx, rel):
			return f.offBranch("it is not in the tip of " + f.o.Branch)
		case file && f.changed[rel]:
			return f.offBranch("it differs on disk from the tip of " + f.o.Branch)
		}
	} else {
		switch {
		case nested(f.root, rel) || err == nil && st.IsDir() && nested(f.root, rel+"/x"):
			return whyNested
		case err != nil:
			return whyNotThere
		case st.IsDir():
			return ""
		case !file:
			return "it is not a regular file"
		case st.Size() > MaxDiskFile:
			return "it is " + errLarge.Error()
		case !f.listed(ctx, rel) && !readableIgnored(rel, f.o.Include):
			return whyIgnored
		}
	}
	if file {
		if fl, err := filtered(ctx, f.o, f.o.Commit, []string{rel}); err != nil || fl[rel] {
			return whyFilter
		}
	}
	return ""
}

// listed reports whether git lists rel as tracked, or untracked and not
// ignored.
func (f *Folder) listed(ctx context.Context, rel string) bool {
	out, err := wt(ctx, f.o, "--literal-pathspecs", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", rel).Output()
	return err == nil && slices.Contains(strings.Split(string(out), "\x00"), rel)
}

// WhySearch says why the answering side may not let Grep read the files
// below rel, a directory of the folder ("." for the folder itself), that
// searched keeps (by their path relative to rel), "" if it may. Grep
// reads what git lists there, tracked or untracked and not ignored: it
// skips ignored files as git does, so a directory git ignores, whose files
// it would read all, is refused. tip gives a file's mode in the tip, ok
// false if the tip has none.
func (f *Folder) WhySearch(ctx context.Context, rel string, searched func(string) bool, tip func(string) (mode string, ok bool)) string {
	spec := []string{"--"}
	if rel == "." || rel == "" {
		rel = ""
	} else {
		spec = append(spec, rel)
		if wt(ctx, f.o, "check-ignore", "-q", "--", rel).Run() == nil { // check-ignore takes no pathspec magic
			return "is ignored by git, so Grep would read files rapt doesn't list there"
		}
	}
	out, err := wt(ctx, f.o, slices.Concat([]string{"--literal-pathspecs", "ls-files", "-z", "--cached", "--others", "--exclude-standard"}, spec)...).Output()
	if err != nil {
		return "rapt could not list the files there"
	}
	var read []string // the files Grep reads there, for their attributes
	for p := range strings.SplitSeq(string(out), "\x00") {
		if strings.HasSuffix(p, "/") { // a repository git doesn't enter, Grep does: whatever the glob
			return fmt.Sprintf("holds the repository %.200q, whose files rapt's answering agents don't read", p)
		}
		sub := p
		if rel != "" {
			sub = strings.TrimPrefix(p, rel+"/")
		}
		if p == "" || !searched(sub) {
			continue
		}
		if denied(p, f.deny) {
			return fmt.Sprintf("holds %.200q, which %s", p, whyDenied)
		}
		if !f.OnBranch {
			switch mode, ok := tip(p); {
			case !ok:
				return fmt.Sprintf("holds %.200q, which is not in the mapped branch's tip (untracked or changed since), and %s", p, OffBranch(f.o.Repo, f.Where, f.o.Branch))
			case mode == "160000":
				return fmt.Sprintf("holds the submodule %.200q, whose files are not in the mapped branch's tip", p)
			case f.changed[p]:
				return fmt.Sprintf("holds %.200q, which differs on disk from the mapped branch's tip, and %s", p, OffBranch(f.o.Repo, f.Where, f.o.Branch))
			}
			read = append(read, p)
			continue
		}
		st, err := f.root.Lstat(filepath.FromSlash(p))
		switch {
		case err != nil || st.Mode()&fs.ModeSymlink != 0: // gone, or a symlink Grep doesn't follow
		case nested(f.root, p):
			return fmt.Sprintf("holds %.200q, which %s", p, whyNested)
		case st.IsDir():
			return fmt.Sprintf("holds the submodule %.200q, whose files rapt's answering agents don't read", p)
		case st.Size() > MaxDiskFile:
			return fmt.Sprintf("holds %.200q, which is %s", p, errLarge)
		default:
			read = append(read, p)
		}
	}
	fl, err := filtered(ctx, f.o, f.o.Commit, read)
	if err != nil {
		return "rapt could not read the files' git attributes there"
	}
	for _, p := range read {
		if fl[p] {
			return fmt.Sprintf("holds %.200q: %s", p, whyFilter)
		}
	}
	return ""
}
