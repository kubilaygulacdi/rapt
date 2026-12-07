package responder

import (
	"archive/tar"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/kubilaygulacdi/rapt/internal/envvar"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// DefaultDeny are the paths no snapshot holds, whatever a project's policy
// adds. Deny globs follow .gitignore: a glob without a slash matches a file
// or directory name at any depth (so "*.pem" is "**/*.pem"), one with a
// slash is anchored at the repository root, and "**" matches any number of
// directories. Matching ignores case, and a directory that matches takes
// everything under it.
var DefaultDeny = []string{
	".env*", // .env, .env.local, .envrc
	"*.pem", "*.key", "*.p12", "*.pfx", "*.jks", "*.keystore", "*.kdbx",
	"id_rsa*", "id_dsa*", "id_ecdsa*", "id_ed25519*",
	".netrc", ".npmrc", ".pypirc", ".pgpass", ".htpasswd", ".git-credentials",
	"credentials.json", "application_default_credentials.json", "service-account*.json",
	".aws", ".ssh", ".gnupg", ".docker", ".dockercfg", ".kube", "kubeconfig",
	"*.ppk", "*.p8", "*.keytab", ".vault-token", ".s3cfg", ".boto", ".terraformrc",
	"*.tfstate", "*.tfstate.*", "*.tfvars", "*.tfvars.json",
	"secrets", ".secrets", "secrets.*", // secrets.* also takes config/secrets.yml
}

var shaRe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// git returns a git command on o.Repo (Command).
func git(ctx context.Context, o Opts, args ...string) *exec.Cmd {
	return Command(ctx, o.Repo, o.Env, args...)
}

// hardened are the settings every git command on a person's repo runs
// with. The repo's own config, which an agent working in it may be able to
// write, can name commands git runs as the user, outside any sandbox: the
// file system monitor (core.fsmonitor), hooks, and the fetch that a
// promisor remote starts for a missing object (its upload-pack or ssh
// command). These turn them off: no monitor, no hooks, and no transport
// at all, so no fetch can start; GIT_NO_LAZY_FETCH (git 2.45) says the
// same. A setting on the command line wins over every config file.
var hardened = []string{
	"-c", "core.fsmonitor=false",
	"-c", "core.hooksPath=/dev/null",
	"-c", "protocol.allow=never",
	"-c", "protocol.file.allow=never",
	"-c", "protocol.git.allow=never",
	"-c", "protocol.ssh.allow=never",
	"-c", "protocol.http.allow=never",
	"-c", "protocol.https.allow=never",
	"-c", "protocol.ext.allow=never",
}

// Command returns a git command on the repo at dir, with env, for reading
// it only: with the hardened settings, without the optional locks that let
// a reading command refresh the index (--no-optional-locks), and without
// the variables that would point git at another repository.
func Command(ctx context.Context, dir string, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", slices.Concat([]string{"-C", dir, "--no-optional-locks"}, hardened, args)...)
	cmd.Env = append([]string{"GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "GIT_OPTIONAL_LOCKS=0"}, slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		return envvar.Host.HasPrefix(kv, "GIT_") // git_dir is GIT_DIR on Windows
	})...)
	return cmd
}

// resolve returns the full id of the commit o.Commit names.
func resolve(ctx context.Context, o Opts) (string, error) {
	rev := o.Commit
	if rev == "" {
		rev = "HEAD"
	}
	out, err := git(ctx, o, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}").Output()
	sha := strings.TrimSpace(string(out))
	if err != nil || !shaRe.MatchString(sha) {
		return "", fmt.Errorf("%.80q is not a commit in %s", rev, o.Repo)
	}
	return sha, nil
}

// staleAfter is the age at which lockTmp removes a snapshot no run holds.
const staleAfter = time.Hour

// snapshot writes the files of commit, minus the denied ones, into a new
// private directory under <data>/tmp and returns its real path, the files
// it skipped, the files it took from the working folder that differ from
// commit (slash-separated), and release, which removes it. Of commit it
// holds what git archive gives: committed files only, no .git, the
// committed bytes. Only regular files are written, with their
// directories: symlinks, which could point out of the snapshot, and
// submodules are left out, and so is a directory whose files are all
// denied or skipped. A file is skipped, never written under another name,
// when this file system can't hold its name (see extract). With o.Branch,
// whose tip commit is, and o.Repo's checkout on it, what the working
// folder holds goes over commit's files (overlay); on another branch, a
// note says only commit's files were read. Until release, the run holds
// the snapshot lock; see lockTmp.
func snapshot(ctx context.Context, o Opts, commit string, deny []string) (string, []skip, map[string]bool, func(), error) {
	tmp := filepath.Join(o.Paths.Data, "tmp")
	if err := privateDir(tmp); err != nil {
		return "", nil, nil, nil, err
	}
	tmp, err := filepath.EvalSymlinks(tmp) // the agent reports real paths
	if err != nil {
		return "", nil, nil, nil, err
	}
	lock, err := lockTmp(tmp)
	if err != nil {
		return "", nil, nil, nil, err
	}
	var skipped, more []skip
	var changed map[string]bool
	dir, err := os.MkdirTemp(tmp, "snapshot-")
	if err != nil {
		err = fmt.Errorf("create snapshot: %w", err)
	} else if skipped, err = archive(ctx, o, commit, deny, dir); err != nil {
		err = fmt.Errorf("snapshot %.12s: %w", commit, err)
	} else if o.Branch != "" {
		if on, where := OnBranch(ctx, o.Repo, o.Branch, o.Env); !on {
			skipped = append([]skip{{Kind: "note", Why: OffBranch(o.Repo, where, o.Branch)}}, skipped...)
		} else if changed, more, err = overlay(ctx, o, commit, deny, dir); err != nil {
			err = fmt.Errorf("snapshot %s's working folder: %w", o.Repo, err)
		}
		skipped = append(skipped, more...)
	}
	release := func() { os.RemoveAll(dir); lock.Close() }
	if err != nil {
		release()
		return "", nil, nil, nil, err
	}
	return dir, skipped, changed, release, nil
}

// skip is a file the snapshot left out because this file system can't
// hold its name, or a file of the working folder it took from the commit
// for its size, or (Kind "note", no Path) a note on how the snapshot was
// made. Run writes each as a transcript line, before the
// agent's events; it never carries the file's contents.
type skip struct {
	Kind string `json:"kind"`           // "skipped" or "note"
	Path string `json:"path,omitempty"` // slash-separated, relative to the repository root; none for a note
	Why  string `json:"why"`
}

// lockTmp takes a shared flock on <data>/tmp/.lock, which a run holds while
// its snapshot exists. If no other run holds it, lockTmp first takes it
// exclusively and removes the snapshots older than staleAfter: with no run
// live, they are what crashed runs left, and they hold copies of a repo.
func lockTmp(tmp string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(tmp, ".lock"), os.O_RDWR|os.O_CREATE|safefs.NoFollow, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open snapshot lock: %w", err)
	}
	if safefs.Lock(f, safefs.LockEx|safefs.LockNB) == nil {
		entries, _ := os.ReadDir(tmp)
		for _, e := range entries {
			st, err := e.Info()
			if err == nil && e.IsDir() && strings.HasPrefix(e.Name(), "snapshot-") &&
				time.Since(st.ModTime()) > staleAfter && safefs.OwnedBy(st, os.Getuid()) {
				os.RemoveAll(filepath.Join(tmp, e.Name()))
			}
		}
	}
	if err := safefs.Lock(f, safefs.LockSh); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock snapshots: %w", err)
	}
	return f, nil
}

// archive writes the regular files of commit, minus the denied ones, into
// dir. It reads them as git stores them, never as a checkout would: the
// tree from ls-tree, each file's bytes from cat-file --batch. So no
// conversion touches them, nor a command the repo's config or attributes
// name: no smudge or clean filter (git-crypt, transcrypt), no line-ending
// change (Git for Windows' autocrlf), no ident or working-tree-encoding,
// no export-subst. Files marked export-ignore stay out, as git archive
// left them out (exportIgnored).
func archive(ctx context.Context, o Opts, commit string, deny []string, dir string) ([]skip, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	tree, err := git(ctx, o, "ls-tree", "-r", "-t", "-z", "--full-tree", commit).Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-tree: %w", err)
	}
	ignored, globs, fallback := exportIgnored(ctx, o, commit, string(tree))
	cmd := git(ctx, o, "cat-file", "--batch")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	var out io.ReadCloser
	if err == nil {
		out, err = cmd.StdoutPipe()
	}
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		return nil, fmt.Errorf("git cat-file: %w", err)
	}
	b := blobs{commit: commit, tree: string(tree), ignored: ignored, globs: globs, in: in, out: bufio.NewReader(out)}
	skipped, xerr := extractFrom(b.next, dir, deny, runtime.GOOS)
	in.Close()
	if xerr != nil {
		cancel()
	}
	if werr := cmd.Wait(); xerr == nil && werr != nil {
		xerr = fmt.Errorf("git cat-file: %w: %.300s", werr, stderr.String())
	}
	if fallback {
		skipped = append([]skip{{Kind: "note", Why: exportNote}}, skipped...)
	}
	if xerr == nil && gitDirLayout(dir) {
		xerr = errors.New("the commit's root has a HEAD file with objects/ and refs/ (or a commondir file): " +
			"git would take the snapshot for a repository and could run commands its config names; refusing it")
	}
	return skipped, xerr
}

// exportIgnored is the paths, files and directories, of tree (ls-tree -r
// -t -z of commit) the export-ignore attribute is set on, as git archive
// left them out: read from the commit's .gitattributes, and the repo's own
// info/attributes and the user's attributes file, with git check-attr
// --source (git 2.40). Where that fails (an older git), it is globs
// instead: the patterns the commit's root .gitattributes marks
// export-ignore, with fallback true.
func exportIgnored(ctx context.Context, o Opts, commit, tree string) (ignored map[string]bool, globs []string, fallback bool) {
	var paths strings.Builder
	for rec := range strings.SplitSeq(tree, "\x00") {
		if _, name, ok := strings.Cut(rec, "\t"); ok {
			paths.WriteString(name + "\x00")
		}
	}
	cmd := git(ctx, o, "check-attr", "-z", "--stdin", attrSource+commit, "export-ignore")
	cmd.Stdin = strings.NewReader(paths.String())
	out, err := cmd.Output()
	ignored = map[string]bool{}
	if err != nil {
		return ignored, rootAttr(ctx, o, commit, "export-ignore"), true
	}
	f := strings.Split(string(out), "\x00") // <path> NUL <attribute> NUL <value> NUL
	for i := 0; i+2 < len(f); i += 3 {
		if f[i+2] == "set" {
			ignored[f[i]] = true
		}
	}
	return ignored, nil, false
}

// attrSource is check-attr's flag for the commit to read attributes from;
// tests make it one git refuses, as an older git does.
var attrSource = "--source="

// rootAttr is the patterns the root .gitattributes of commit sets attr on
// (attr or attr=<value>), matched as deny globs are (a directory takes
// what is below it): none if it has none or can't be read.
func rootAttr(ctx context.Context, o Opts, commit, attr string) []string {
	text, err := policyFile(ctx, o, commit, ".gitattributes", 1<<20)
	if err != nil {
		return nil
	}
	var globs []string
	for line := range strings.Lines(text) {
		f := strings.Fields(line)
		if len(f) > 1 && !strings.HasPrefix(f[0], "#") && !strings.HasPrefix(f[0], `"`) && slices.ContainsFunc(f[1:], func(a string) bool {
			return a == attr || strings.HasPrefix(a, attr+"=")
		}) {
			globs = append(globs, f[0])
		}
	}
	return globs
}

// exportNote is the transcript's line when export-ignore came from the
// root .gitattributes only.
const exportNote = "export-ignore was applied from the commit's root .gitattributes only: this git can't read attributes from a commit (git check-attr --source needs git 2.40)"

// exportIgnored reports whether p, or a directory above it, is
// export-ignore.
func (b *blobs) exportIgnored(p string) bool {
	if denied(p, b.globs) {
		return true
	}
	for ; p != "."; p = path.Dir(p) {
		if b.ignored[p] {
			return true
		}
	}
	return false
}

// blobs reads the regular files ls-tree -r -z listed (tree), each through
// a cat-file --batch that reads object ids from in and writes the objects
// to out.
type blobs struct {
	commit, tree string
	ignored      map[string]bool // export-ignore paths: files, and directories whose files all are
	globs        []string        // or export-ignore patterns (exportIgnored's fallback)
	in           io.Writer
	out          *bufio.Reader
	left         *io.LimitedReader // the last file's bytes, then its LF
}

// next is the next regular file: its path and its bytes, valid until the
// next call. Symlinks and submodules are passed over. io.EOF ends it.
func (b *blobs) next() (string, io.Reader, error) {
	if b.left != nil {
		if _, err := io.Copy(io.Discard, b.left); err != nil {
			return "", nil, fmt.Errorf("read the commit's files: %w", err)
		}
		if c, err := b.out.ReadByte(); err != nil || c != '\n' {
			return "", nil, errors.New("read the commit's files: git cat-file's output is malformed")
		}
		b.left = nil
	}
	for b.tree != "" {
		rec, rest, _ := strings.Cut(b.tree, "\x00")
		b.tree = rest
		meta, name, ok := strings.Cut(rec, "\t") // <mode> SP <type> SP <object> TAB <path>
		f := strings.Fields(meta)
		if !ok || len(f) != 3 {
			return "", nil, fmt.Errorf("read the commit's tree: malformed entry %.100q", rec)
		}
		if f[1] != "blob" || f[0] != "100644" && f[0] != "100755" {
			continue // a directory, a symlink (120000) or a submodule (commit)
		}
		if b.exportIgnored(name) {
			continue
		}
		if !shaRe.MatchString(f[2]) {
			return "", nil, fmt.Errorf("read the commit's tree: malformed object id %.100q", f[2])
		}
		if _, err := io.WriteString(b.in, f[2]+"\n"); err != nil {
			return "", nil, fmt.Errorf("read the commit's files: %w", err)
		}
		head, err := b.out.ReadString('\n') // <object> SP blob SP <size> LF
		h := strings.Fields(head)
		if err == nil && len(h) == 2 && h[0] == f[2] && h[1] == "missing" { // not here, and no fetch may get it
			return "", nil, fmt.Errorf("this repo is a partial clone and lacks some files of commit %.12s (%.100q first): "+
				"fetch them first (git fetch --refetch, or git backfill)", b.commit, name)
		}
		if err != nil || len(h) != 3 || h[0] != f[2] || h[1] != "blob" {
			return "", nil, fmt.Errorf("read %.100q: git cat-file answered %.100q: %v", name, strings.TrimSpace(head), err)
		}
		size, err := strconv.ParseInt(h[2], 10, 64)
		if err != nil || size < 0 {
			return "", nil, fmt.Errorf("read %.100q: git cat-file answered %.100q", name, strings.TrimSpace(head))
		}
		b.left = &io.LimitedReader{R: b.out, N: size}
		return name, b.left, nil
	}
	return "", nil, io.EOF
}

// gitDirLayout reports whether git would take dir for a bare repository:
// a HEAD file with objects/ and refs/ directories, or with a commondir file
// that points to them elsewhere.
func gitDirLayout(dir string) bool {
	isDir := func(name string) bool { st, err := os.Lstat(filepath.Join(dir, name)); return err == nil && st.IsDir() }
	exists := func(name string) bool { _, err := os.Lstat(filepath.Join(dir, name)); return err == nil }
	return exists("HEAD") && (exists("commondir") || isDir("objects") && isDir("refs"))
}

// gitName reports whether a path segment names a git directory: ".git" in
// any case, also with the code points HFS+ ignores in names, which macOS
// would fold to .git.
func gitName(seg string) bool {
	return strings.EqualFold(strings.Map(func(r rune) rune {
		if r >= 0x200c && r <= 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x206a && r <= 0x206f || r == 0xfeff {
			return -1
		}
		return r
	}, seg), ".git")
}

// extract is extractFrom for the regular files of the tar stream r.
func extract(r io.Reader, dir string, deny []string, goos string) ([]skip, error) {
	tr := tar.NewReader(r)
	return extractFrom(func() (string, io.Reader, error) {
		for {
			h, err := tr.Next()
			if err != nil {
				if err != io.EOF {
					err = fmt.Errorf("read archive: %w", err)
				}
				return "", nil, err
			}
			if h.Typeflag == tar.TypeReg { // directories come with their files; no symlinks or headers
				return h.Name, tr, nil
			}
		}
	}, dir, deny, goos)
}

// extractFrom writes the files next gives, until io.EOF, into dir, minus
// the denied ones, and returns the ones it skipped: those whose names goos
// can't hold (see unportable) or the file system refused (see refused).
// An unsafe or .git path fails it.
func extractFrom(next func() (string, io.Reader, error), dir string, deny []string, goos string) ([]skip, error) {
	var skipped []skip
	written := map[string]bool{} // each path written: true for a file, false for a directory
	for {
		name, r, err := next()
		if err == io.EOF {
			return skipped, nil
		} else if err != nil {
			return nil, err
		}
		if !fs.ValidPath(name) || name == "." { // no a/../b: deny globs match clean paths
			return nil, fmt.Errorf("unsafe path %.100q in the commit", name)
		}
		if slices.ContainsFunc(strings.Split(name, "/"), gitName) {
			return nil, fmt.Errorf("the commit holds a .git path (%.100q), which git would read as a repository; refusing it", name)
		}
		if denied(name, deny) {
			continue
		}
		why := unportable(goos, name)
		if why == "" && !filepath.IsLocal(name) { // whatever unportable missed fails, as before
			return nil, fmt.Errorf("unsafe path %.100q in the commit", name)
		}
		if why == "" {
			if why, err = refused(writeFile(filepath.Join(dir, name), r), name, written); err != nil {
				return nil, err
			}
		}
		if why != "" {
			skipped = append(skipped, skip{Kind: "skipped", Path: name, Why: why})
			continue
		}
		for p, file := name, true; p != "."; p, file = path.Dir(p), false {
			written[p] = file
		}
	}
}

// reservedName matches the device names Windows reserves, with or without
// an extension: what is left of a name before its first dot, less trailing
// spaces.
var reservedName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|conin\$|conout\$|(com|lpt)[1-9¹²³])$`)

// unportable says why goos can't hold the clean slash-separated path p
// under that name, or "" if it can. Only Windows has such rules; there
// Go's filepath.IsLocal refuses part of what they skip. Names another file
// system can't hold are found when written (see refused).
func unportable(goos, p string) string {
	if goos != "windows" {
		return ""
	}
	for seg := range strings.SplitSeq(p, "/") {
		base, _, _ := strings.Cut(seg, ".")
		switch {
		case !utf8.ValidString(seg):
			return "a Windows name must be valid Unicode"
		case strings.ContainsFunc(seg, func(r rune) bool { return r < ' ' || strings.ContainsRune(`<>:"\|?*`, r) }):
			return `a Windows name can't hold a control character or any of < > : " \ | ? *`
		case strings.HasSuffix(seg, " ") || strings.HasSuffix(seg, "."):
			return "Windows drops a trailing space or dot from a name"
		case reservedName.MatchString(strings.TrimRight(base, " ")):
			return "a device name Windows reserves"
		case len(utf16.Encode([]rune(seg))) > 255:
			return "longer than a Windows name can be"
		}
	}
	return ""
}

// refused says why the file system refused to write p, when it refused
// it for its name, and returns any other error err, the write's. A name
// already taken, the file's or one of its directories', is a twin of a
// path written before, which this file system takes for the same name: in
// another case (Windows, default macOS), Unicode form (macOS) or a short
// name (Windows). The first one written stays. The same name twice, or a
// file and a directory of one name, is a malformed tree: that fails.
func refused(err error, p string, written map[string]bool) (string, error) {
	switch {
	case err == nil:
		return "", nil
	case errors.Is(err, syscall.ENAMETOOLONG) || errors.Is(err, syscall.EILSEQ):
		return "the file system can't hold this name", nil
	case !errors.Is(err, fs.ErrExist) && !errors.Is(err, syscall.ENOTDIR) && !errors.Is(err, syscall.EISDIR):
		return "", err
	}
	if _, ok := written[p]; ok {
		return "", err
	}
	for d := path.Dir(p); d != "."; d = path.Dir(d) {
		if written[d] {
			return "", err
		}
	}
	return "the file system takes it for a path already written (another case, Unicode form or short name)", nil
}

func writeFile(p string, r io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL|safefs.NoFollow, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// denied reports whether p, a slash-separated path relative to the
// repository root, or a directory above it matches one of globs.
func denied(p string, globs []string) bool {
	segs := strings.Split(strings.ToLower(p), "/")
	for _, g := range globs {
		anchored := strings.Contains(strings.TrimSuffix(g, "/"), "/")
		gs := strings.Split(strings.ToLower(strings.Trim(g, "/")), "/")
		if !anchored {
			gs = append([]string{"**"}, gs...)
		}
		for i := range segs {
			if match(gs, segs[:i+1]) {
				return true
			}
		}
	}
	return false
}

// match matches path segments s against glob segments g.
func match(g, s []string) bool {
	switch {
	case len(g) == 0:
		return len(s) == 0
	case g[0] == "**":
		return match(g[1:], s) || len(s) > 0 && match(g, s[1:])
	case len(s) == 0:
		return false
	}
	pat, _ := bracket(g[0])
	ok, _ := path.Match(pat, s[0])
	return ok && match(g[1:], s[1:])
}

// classes are the POSIX character classes .gitignore's brackets take, as
// path.Match ranges. Both sides are lower case when they are matched, so
// upper and lower take either.
var classes = map[string]string{
	"alnum": "0-9A-Za-z", "alpha": "A-Za-z", "blank": " \t", "cntrl": "\x00-\x1f\x7f",
	"digit": "0-9", "graph": "!-~", "lower": "A-Za-z", "print": " -~",
	"punct": "!-/:-@\\[-`{-~", "space": " \t\n\v\f\r", "upper": "A-Za-z", "xdigit": "0-9A-Fa-f",
}

// bracket is the glob segment seg, in .gitignore syntax, for path.Match:
// a bracket that starts with ! is negated, as one that starts with ^, and
// a POSIX class ([:digit:]) is its ranges. path.Match reads [!e] as ! or
// e, and [[:digit:]] as one of [:digt followed by ]. An unknown class is
// an error.
func bracket(seg string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(seg); i++ {
		switch c := seg[i]; {
		case c == '\\' && i+1 < len(seg):
			b.WriteString(seg[i : i+2])
			i++
		case c != '[':
			b.WriteByte(c)
		default:
			b.WriteByte('[')
			j := i + 1
			if j < len(seg) && (seg[j] == '!' || seg[j] == '^') {
				b.WriteByte('^')
				j++
			}
			first := true
			for ; j < len(seg) && (seg[j] != ']' || first); j++ {
				first = false
				switch {
				case strings.HasPrefix(seg[j:], "[:"):
					end := strings.Index(seg[j+2:], ":]")
					r, ok := classes[seg[j+2:j+2+max(end, 0)]]
					if end < 0 || !ok {
						return seg, fmt.Errorf("unknown character class in %q", seg)
					}
					b.WriteString(r)
					j += 2 + end + 1
				case seg[j] == '\\' && j+1 < len(seg):
					b.WriteString(seg[j : j+2])
					j++
				case seg[j] == ']': // a ] first in a bracket is one
					b.WriteString("\\]")
				default:
					b.WriteByte(seg[j])
				}
			}
			if j < len(seg) {
				b.WriteByte(']')
			}
			i = j
		}
	}
	return b.String(), nil
}

// checkGlobs rejects a deny or include glob that is empty or malformed.
func checkGlobs(globs []string) error {
	for _, g := range globs {
		for seg := range strings.SplitSeq(strings.Trim(g, "/"), "/") {
			pat, err := bracket(seg)
			if _, merr := path.Match(pat, ""); err != nil || merr != nil || seg == "" {
				return fmt.Errorf("glob %q is malformed", g)
			}
		}
	}
	return nil
}

// privateDir creates dir, 0700, if needed and refuses it unless it is a
// directory, not a symlink, that only the user can use.
func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	return safefs.CheckDir(dir, os.Getuid(), 0o077, false)
}
