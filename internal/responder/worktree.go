package responder

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// MaxDiskFile is the largest file the answering side reads from a
// project's folder rather than from its commit, in bytes.
const MaxDiskFile = 4 << 20

// MaxDiskTotal is the most bytes a snapshot takes from a project's folder
// over its commit: the files it reads from disk are held in memory and
// copied into <data>/tmp, and a folder of ignored notes or untracked
// output could hold far more than an answer needs. Tracked changes go
// first, then untracked files, then ignored ones; past the cap the commit's
// version stays, and the transcript says how many files were left.
const MaxDiskTotal = 64 << 20

// diskTotal is MaxDiskTotal; tests make it smaller.
var diskTotal = MaxDiskTotal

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
// --no-optional-locks (Command) and the work tree pinned to F. No git
// command reads a file of F either, which would run the clean filter the
// repo's config names: git lists names and reads its own objects; rapt
// reads F's files itself, never through a symlink (openIn), and tells a
// changed one by its bytes.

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

// TipEntry is a file of a commit's tree, as ls-tree lists it.
type TipEntry struct {
	Mode string // 100644, 100755, 120000 (a symlink), 160000 (a gitlink)
	ID   string // its blob's object id
	Size int64  // its blob's size, -1 if not known
}

// tipFiles is the files of commit, path → entry, read from git's objects
// (ls-tree), never from the folder.
func tipFiles(ctx context.Context, o Opts, commit string) (map[string]TipEntry, error) {
	out, err := git(ctx, o, "ls-tree", "-r", "-z", "-l", "--full-tree", commit).Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-tree: %w", err)
	}
	return ParseTree(string(out)), nil
}

// ParseTree is the entries of ls-tree -r -z output, with -l or without
// it, path → entry.
func ParseTree(ls string) map[string]TipEntry {
	tree := map[string]TipEntry{}
	for rec := range strings.SplitSeq(ls, "\x00") {
		meta, name, ok := strings.Cut(rec, "\t") // <mode> SP <type> SP <object> [SP <size>] TAB <path>
		f := strings.Fields(meta)
		if !ok || len(f) != 3 && len(f) != 4 {
			continue
		}
		e := TipEntry{Mode: f[0], ID: f[2], Size: -1}
		if len(f) == 4 {
			if n, err := strconv.ParseInt(f[3], 10, 64); err == nil && n >= 0 {
				e.Size = n
			}
		}
		tree[name] = e
	}
	return tree
}

// candidates lists the paths of o.Repo's folder that may differ from the
// commit whose files are tip, by their names alone: every file of tip and
// of the index (ls-files -s, which reads the index, never the folder), but
// gitlinks; the untracked files git doesn't ignore; and the ignored ones
// readableIgnored takes. No git command here reads a file of the folder:
// one that compared them would run the clean filter the repo's config
// names, as the person, for a file whose stat data changed. Which of them
// differ, rapt tells by their bytes (overlay, differs). They come tracked
// ones first, then untracked, then ignored, each sorted: the order in
// which MaxDiskTotal takes them.
func candidates(ctx context.Context, o Opts, tip map[string]TipEntry) ([]string, error) {
	seen := map[string]int{} // path → 0 tracked, 1 untracked, 2 ignored
	add := func(p string, class int) {
		if c, ok := seen[p]; !ok || class < c {
			seen[p] = class
		}
	}
	for p, e := range tip {
		if e.Mode != "160000" {
			add(p, 0)
		}
	}
	out, err := wt(ctx, o, "ls-files", "-z", "-s").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	for rec := range strings.SplitSeq(string(out), "\x00") {
		meta, name, ok := strings.Cut(rec, "\t") // <mode> SP <object> SP <stage> TAB <path>
		if f := strings.Fields(meta); ok && len(f) == 3 && f[0] != "160000" {
			add(name, 0)
		}
	}
	for _, ignored := range []bool{false, true} {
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
				add(p, map[bool]int{false: 1, true: 2}[ignored])
			}
		}
	}
	ps := slices.Sorted(maps.Keys(seen))
	slices.SortStableFunc(ps, func(a, b string) int { return seen[a] - seen[b] })
	return ps, nil
}

// sha256Repo reports whether the repo whose commit id is commit names its
// objects by SHA-256 rather than SHA-1.
func sha256Repo(commit string) bool { return len(commit) == 64 }

// blobID is the id git gives a blob of size bytes read from r: the hash
// of "blob <size>" NUL and the bytes, SHA-1 or SHA-256. No filter or
// conversion: the bytes as they are.
func blobID(r io.Reader, size int64, sha256Hash bool) (string, error) {
	h := sha1.New()
	if sha256Hash {
		h = sha256.New()
	}
	fmt.Fprintf(h, "blob %d\x00", size)
	if n, err := io.Copy(h, r); err != nil || n != size {
		return "", cmp.Or(err, errGone)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// differs reports whether the file at the slash-separated path p of the
// folder top may not be, on disk, the blob of e: gone, no regular file, of
// another size, larger than MaxDiskFile (never hashed), or other bytes.
// sha256Hash says how the repo names objects.
func differs(top, p string, e TipEntry, sha256Hash bool) bool {
	f, err := openIn(top, p)
	if err != nil {
		return true
	}
	defer f.Close()
	st, err := f.Stat()
	return err != nil || differsOpen(f, st, e, sha256Hash)
}

// differsOpen is differs for the open file f, whose stat is st.
func differsOpen(f *os.File, st fs.FileInfo, e TipEntry, sha256Hash bool) bool {
	switch {
	case !st.Mode().IsRegular(), e.Size >= 0 && st.Size() != e.Size, st.Size() > MaxDiskFile:
		return true
	}
	got, err := blobID(f, st.Size(), sha256Hash)
	return err != nil || got != e.ID
}

// linked reports whether f has more names than one: another hard link to
// it, which may be a file outside the folder (rapt reads none of those).
func linked(f *os.File) bool {
	n, err := safefs.Links(f)
	return err != nil || n > 1
}

// filtered is the paths of ps whose bytes on disk may not be the
// committed ones: those any attributes git could read names a filter for
// (git-crypt, transcrypt, LFS…), the filter's driver configured or not. A
// filter is only ever added, never taken away: rapt reads the
// .gitattributes of commit and of the folder in each directory on each
// path's way, the repo's info/attributes and the user's attributes file
// itself (filterRules), each line that sets filter, or a macro that does,
// counting, and no "-filter" or "!filter" anywhere unsetting it, so
// neither info/attributes nor core.attributesFile can switch one off. What
// git check-attr says, from the folder and from commit, is added too.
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
	read(attrSource+commit, "filter") // before git 2.40 it can't: filterRules reads the commit's files itself
	rules, err := filterRules(ctx, o, commit, ps)
	if err != nil {
		return nil, err
	}
	for _, p := range ps {
		if denied(p, rules) {
			out[p] = true
		}
	}
	return out, nil
}

// maxAttrFile is the most of an attributes file rapt reads, in bytes; one
// larger takes every path below its directory as filtered.
const maxAttrFile = 1 << 20

// filterRules is the globs, matched as deny globs are (so wider than
// git's own matching, never narrower), of the paths some attributes file
// names a filter for: the .gitattributes of each directory above a path
// of ps in commit and in the folder, the repo's info/attributes, the
// system's attributes file and the user's (attrFiles). Each
// glob is taken where its file is; a file rapt can't read whole, or a
// pattern it can't match, takes all below it.
func filterRules(ctx context.Context, o Opts, commit string, ps []string) ([]string, error) {
	dirs := map[string]bool{"": true}
	for _, p := range ps {
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	type file struct{ dir, text string }
	var files []file
	var all []string // the directories whose rules take everything below
	// The commit's, in one cat-file: <commit>:<dir>/.gitattributes each.
	names := slices.Sorted(maps.Keys(dirs))
	var q strings.Builder
	for _, d := range names {
		q.WriteString(commit + ":" + path.Join(d, ".gitattributes") + "\n")
	}
	cmd := git(ctx, o, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(q.String())
	b, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("read the commit's .gitattributes: %w", err)
	}
	r := bufio.NewReader(bytes.NewReader(b))
	for _, d := range names {
		head, err := r.ReadString('\n') // <object> SP <type> SP <size> LF, or <name> SP missing LF
		h := strings.Fields(head)
		if err != nil || len(h) < 2 {
			return nil, errors.New("read the commit's .gitattributes: git cat-file's output is malformed")
		}
		if h[len(h)-1] == "missing" {
			continue
		}
		size, err := strconv.Atoi(h[len(h)-1])
		if len(h) != 3 || err != nil || size < 0 {
			return nil, fmt.Errorf("read the commit's .gitattributes: git cat-file answered %.100q", strings.TrimSpace(head))
		}
		data := make([]byte, size+1) // and its LF
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, fmt.Errorf("read the commit's .gitattributes: %w", err)
		}
		if h[1] != "blob" || size > maxAttrFile {
			all = append(all, d) // a .gitattributes that is no file, or too large to read: all of it
			continue
		}
		files = append(files, file{d, string(data[:size])})
	}
	// The folder's, never through a symlink.
	for _, d := range names {
		f, err := openIn(o.Repo, path.Join(d, ".gitattributes"))
		if err != nil {
			continue // none there, or in a repository inside, whose files are never read
		}
		data, rerr := io.ReadAll(io.LimitReader(f, maxAttrFile+1))
		f.Close()
		if rerr != nil || len(data) > maxAttrFile {
			all = append(all, d)
			continue
		}
		files = append(files, file{d, string(data)})
	}
	// The repo's and the user's, which apply from the top.
	for _, p := range attrFiles(ctx, o) {
		data, err := os.ReadFile(p)
		if err == nil && len(data) > maxAttrFile {
			all = append(all, "")
		} else if err == nil {
			files = append(files, file{"", string(data)})
		}
	}
	// Macros first, from every file: [attr]name with filter among its
	// attributes, or another such macro.
	macros := map[string]bool{"filter": true}
	for range 8 { // a macro may name one defined later
		for _, f := range files {
			for line := range strings.Lines(f.text) {
				fs := strings.Fields(line)
				if len(fs) > 1 && strings.HasPrefix(fs[0], "[attr]") && slices.ContainsFunc(fs[1:], func(a string) bool { return sets(a, macros) }) {
					macros[strings.TrimPrefix(fs[0], "[attr]")] = true
				}
			}
		}
	}
	var globs []string
	for _, d := range all {
		globs = append(globs, cmp.Or(d, "**"))
	}
	for _, f := range files {
		for line := range strings.Lines(f.text) {
			fs := strings.Fields(line)
			if len(fs) < 2 || strings.HasPrefix(fs[0], "#") || strings.HasPrefix(fs[0], "[attr]") || !slices.ContainsFunc(fs[1:], func(a string) bool { return sets(a, macros) }) {
				continue
			}
			pat := strings.TrimPrefix(strings.Trim(fs[0], `"`), "!") // a quoted pattern, or an odd one: taken as plainly as can be
			anchored := strings.Contains(strings.TrimSuffix(pat, "/"), "/")
			g := strings.TrimPrefix(pat, "/")
			switch {
			case f.dir != "" && anchored:
				g = f.dir + "/" + g
			case f.dir != "":
				g = f.dir + "/**/" + g
			}
			if strings.Trim(g, "/") == "" || checkGlobs([]string{g}) != nil {
				g = cmp.Or(f.dir, "**") // a pattern rapt can't match: everything below its file
			}
			globs = append(globs, g)
		}
	}
	return globs, nil
}

// sets reports whether the attribute token a sets one of names: "name" or
// "name=<value>", not "-name" or "!name".
func sets(a string, names map[string]bool) bool {
	n, _, _ := strings.Cut(a, "=")
	return names[n]
}

// attrFiles is the paths of the repo's info/attributes, the system's
// attributes file and the user's: core.attributesFile, else
// $XDG_CONFIG_HOME/git/attributes or ~/.config/git/attributes, from o.Env.
func attrFiles(ctx context.Context, o Opts) []string {
	var ps []string
	if out, err := git(ctx, o, "rev-parse", "--git-path", "info/attributes").Output(); err == nil {
		p := filepath.FromSlash(strings.TrimSpace(string(out)))
		if !filepath.IsAbs(p) {
			p = filepath.Join(o.Repo, p)
		}
		ps = append(ps, p)
	}
	// The system's (git 2.42 names it; an older git's check-attr still
	// reads it, its filters added to rapt's).
	if out, err := git(ctx, o, "var", "GIT_ATTR_SYSTEM").Output(); err == nil && strings.TrimSpace(string(out)) != "" {
		ps = append(ps, filepath.FromSlash(strings.TrimSpace(string(out))))
	}
	if out, err := git(ctx, o, "config", "--type=path", "--get", "core.attributesFile").Output(); err == nil && strings.TrimSpace(string(out)) != "" {
		return append(ps, strings.TrimSpace(string(out)))
	}
	get := func(k string) string {
		for _, kv := range o.Env {
			if v, ok := strings.CutPrefix(kv, k+"="); ok {
				return v
			}
		}
		return ""
	}
	if x := get("XDG_CONFIG_HOME"); x != "" {
		return append(ps, filepath.Join(x, "git", "attributes"))
	}
	if h := get("HOME"); h != "" {
		ps = append(ps, filepath.Join(h, ".config", "git", "attributes"))
	}
	return ps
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

// errGone is openIn's error for a path that is no regular
// file on disk: missing, a symlink or a path through one, a directory or
// a device.
var errGone = errors.New("no regular file")

// errNested is openIn's error for a path below a directory, other than the
// folder's top, that holds a .git entry: a submodule's or a nested
// repository's files.
var errNested = errors.New("in a repository inside the folder")

// errLarge says a file is larger than MaxDiskFile.
var errLarge = fmt.Errorf("larger than %d MiB on disk", MaxDiskFile>>20)

// overlay puts over the snapshot in dir, which holds the files of commit,
// what o.Repo's working folder holds now (see the comment at the top),
// and returns the paths it wrote that differ from the commit, slash-
// separated, and the files it left at the commit or out for their size.
// A file the folder no longer holds as a regular file is removed. Paths
// export-ignore takes out of the commit stay out.
func overlay(ctx context.Context, o Opts, commit string, deny []string, dir string) (map[string]bool, []skip, error) {
	tip, err := tipFiles(ctx, o, commit)
	if err != nil {
		return nil, nil, err
	}
	cs, err := candidates(ctx, o, tip)
	if err != nil {
		return nil, nil, err
	}
	var ps []string
	for _, p := range cs {
		if fs.ValidPath(p) && !slices.ContainsFunc(strings.Split(p, "/"), gitName) && !denied(p, deny) {
			ps = append(ps, p)
		}
	}
	filters, err := filtered(ctx, o, commit, ps)
	if err != nil {
		return nil, nil, err
	}
	ignored, globs, _ := exportIgnored(ctx, o, commit, lsTreeOf(ps))
	exported := blobs{ignored: ignored, globs: globs}
	snap, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("open snapshot: %w", err)
	}
	defer snap.Close()
	changed := map[string]bool{}
	var skipped []skip
	committed := ": " + o.Branch + "'s committed version was read, if it has one"
	// Removals first: a file in the commit may be a directory on disk now.
	var writes [][]byte
	var wpaths []string
	total, over := 0, 0
	for _, p := range ps {
		if filters[p] || exported.exportIgnored(p) {
			continue // the commit's bytes, if any: never the ones on disk
		}
		e, inTip := tip[p]
		b, sk, gone, err := fromDisk(o.Repo, p, e, inTip, snap)
		switch {
		case err != nil:
			return nil, nil, err
		case gone:
			removeFile(dir, p)
		case sk != "":
			skipped = append(skipped, skip{Kind: "skipped", Path: p, Why: sk + committed})
		case b == nil: // the commit's, unchanged, or a repository inside
		case total+len(b) > diskTotal:
			over++
		default:
			total += len(b)
			writes, wpaths = append(writes, b), append(wpaths, p)
		}
	}
	if over > 0 {
		skipped = append(skipped, skip{Kind: "note", Why: fmt.Sprintf("the files taken from %s over %s's commit reached %d MiB: for %d more, the committed version was read, if there is one",
			o.Repo, o.Branch, diskTotal>>20, over)})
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

// fromDisk is the bytes of the file at the slash-separated path p of the
// folder top that the snapshot takes over the commit, whose entry for p is
// e (inTip): nil if the commit's stays (the file is the same on disk, or
// in a repository inside the folder); gone if the folder holds no regular
// file there; else why it is skipped, its commit's version kept: larger
// than MaxDiskFile, never read nor hashed, which says nothing when its
// size is the commit's; or another hard link to it. A size other than the
// commit's is a change without reading further; the same size, the bytes
// are compared with the commit's copy in snap.
func fromDisk(top, p string, e TipEntry, inTip bool, snap *os.Root) (b []byte, skipped string, gone bool, err error) {
	f, err := openIn(top, p)
	if errors.Is(err, errNested) {
		return nil, "", false, nil
	} else if err != nil {
		return nil, "", true, nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, "", true, nil
	}
	same := inTip && e.Size >= 0 && st.Size() == e.Size
	if st.Size() > MaxDiskFile {
		if same {
			return nil, "", false, nil
		}
		return nil, errLarge.Error(), false, nil
	}
	b, err = io.ReadAll(io.LimitReader(f, MaxDiskFile+1))
	if err != nil {
		return nil, "", false, fmt.Errorf("read %.100q: %w", p, err)
	} else if len(b) > MaxDiskFile {
		return nil, errLarge.Error(), false, nil
	}
	if same {
		if old, err := snap.ReadFile(filepath.FromSlash(p)); err == nil && bytes.Equal(old, b) {
			return nil, "", false, nil
		}
	}
	if linked(f) {
		return nil, "it has another hard link, which may be a file outside the folder", false, nil
	}
	return b, "", false, nil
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
	OnBranch bool   // the folder is on o.Branch: its working folder is read over o.Commit
	Where    string // else the branch it is on, or "a detached HEAD"
}

// OpenFolder opens repo, a project's folder mapped to branch, whose tip is
// commit, with pol, the policy at commit (LoadPolicy). env is git's
// environment. Close it when done.
func OpenFolder(ctx context.Context, repo, branch, commit string, pol Policy, env []string) (*Folder, error) {
	f := &Folder{o: Opts{Repo: repo, Branch: branch, Commit: commit, Include: pol.Include, Env: env}, deny: slices.Concat(DefaultDeny, pol.Deny)}
	f.OnBranch, f.Where = OnBranch(ctx, repo, branch, env)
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
	whyExport   = "the tip's attributes mark it export-ignore, and rapt's answering agents never read those"
	whyLinked   = "it has another hard link, which may be a file outside the folder, and it differs from the tip"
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

// tipEntry is rel's entry in the tip, ok false if the tip holds no file
// there.
func (f *Folder) tipEntry(ctx context.Context, rel string) (TipEntry, bool) {
	out, err := git(ctx, f.o, "--literal-pathspecs", "ls-tree", "-z", "-l", "--full-tree", f.o.Commit, "--", rel).Output()
	e, ok := ParseTree(string(out))[rel]
	return e, err == nil && ok
}

// exported is the paths of ps the tip's attributes mark export-ignore,
// which the snapshot leaves out.
func (f *Folder) exported(ctx context.Context, ps []string) map[string]bool {
	out := map[string]bool{}
	if len(ps) == 0 {
		return out
	}
	ignored, globs, _ := exportIgnored(ctx, f.o, f.o.Commit, lsTreeOf(ps))
	b := blobs{ignored: ignored, globs: globs}
	for _, p := range ps {
		if b.exportIgnored(p) {
			out[p] = true
		}
	}
	return out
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
	case f.exported(ctx, []string{rel})[rel]:
		return whyExport
	}
	st, err := f.root.Lstat(filepath.FromSlash(rel))
	file := err == nil && st.Mode().IsRegular()
	if !f.OnBranch {
		switch e, ok := f.tipEntry(ctx, rel); {
		case !f.inTip(ctx, rel):
			return f.offBranch("it is not in the tip of " + f.o.Branch)
		case file && st.Size() > MaxDiskFile:
			return "it is " + errLarge.Error()
		case file && (!ok || differs(f.o.Repo, rel, e, sha256Repo(f.o.Commit))):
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
		case f.linkedChange(rel, func(string) (TipEntry, bool) { return f.tipEntry(ctx, rel) }):
			return whyLinked
		}
	}
	if file {
		if fl, err := filtered(ctx, f.o, f.o.Commit, []string{rel}); err != nil || fl[rel] {
			return whyFilter
		}
	}
	return ""
}

// linkedChange reports whether the file rel has another hard link and is
// not, on disk, the tip's (tip gives its entry): one the snapshot would
// skip.
func (f *Folder) linkedChange(rel string, tip func(string) (TipEntry, bool)) bool {
	fl, err := openIn(f.o.Repo, rel)
	if err != nil {
		return false // nothing to read there
	}
	defer fl.Close()
	if !linked(fl) {
		return false
	}
	e, ok := tip(rel)
	st, err := fl.Stat()
	return !ok || err != nil || differsOpen(fl, st, e, sha256Repo(f.o.Commit))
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
// it would read all, is refused. tip gives a file's entry in the tip, ok
// false if the tip has none.
func (f *Folder) WhySearch(ctx context.Context, rel string, searched func(string) bool, tip func(string) (TipEntry, bool)) string {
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
			st, err := f.root.Lstat(filepath.FromSlash(p))
			switch e, ok := tip(p); {
			case !ok:
				return fmt.Sprintf("holds %.200q, which is not in the mapped branch's tip (untracked or changed since), and %s", p, OffBranch(f.o.Repo, f.Where, f.o.Branch))
			case e.Mode == "160000":
				return fmt.Sprintf("holds the submodule %.200q, whose files are not in the mapped branch's tip", p)
			case err != nil || st.Mode()&fs.ModeSymlink != 0: // gone, or a symlink Grep doesn't follow
				continue
			case differs(f.o.Repo, p, e, sha256Repo(f.o.Commit)):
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
		case f.linkedChange(p, tip):
			return fmt.Sprintf("holds %.200q: %s", p, whyLinked)
		default:
			read = append(read, p)
		}
	}
	fl, err := filtered(ctx, f.o, f.o.Commit, read)
	if err != nil {
		return "rapt could not read the files' git attributes there"
	}
	ex := f.exported(ctx, read)
	for _, p := range read {
		if fl[p] {
			return fmt.Sprintf("holds %.200q: %s", p, whyFilter)
		}
		if ex[p] {
			return fmt.Sprintf("holds %.200q: %s", p, whyExport)
		}
	}
	return ""
}
