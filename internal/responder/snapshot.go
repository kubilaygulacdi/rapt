package responder

import (
	"archive/tar"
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

// git returns a git command on o.Repo. Variables that would point git at
// another repository are dropped from its environment.
func git(ctx context.Context, o Opts, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", o.Repo, "-c", "core.fsmonitor=false"}, args...)...)
	cmd.Env = append([]string{"GIT_TERMINAL_PROMPT=0"}, slices.DeleteFunc(slices.Clone(o.Env), func(kv string) bool {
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
// it skipped, and release, which removes it. That is what git archive
// gives: committed files only, no .git, the committed bytes. Only regular
// files are written, with their directories: symlinks, which could point
// out of the snapshot, and submodules are left out, and so is a directory
// whose files are all denied or skipped. A file is skipped, never written
// under another name, when this file system can't hold its name (see
// extract). Until release, the run holds the snapshot lock; see lockTmp.
func snapshot(ctx context.Context, o Opts, commit string, deny []string) (string, []skip, func(), error) {
	tmp := filepath.Join(o.Paths.Data, "tmp")
	if err := privateDir(tmp); err != nil {
		return "", nil, nil, err
	}
	tmp, err := filepath.EvalSymlinks(tmp) // the agent reports real paths
	if err != nil {
		return "", nil, nil, err
	}
	lock, err := lockTmp(tmp)
	if err != nil {
		return "", nil, nil, err
	}
	var skipped []skip
	dir, err := os.MkdirTemp(tmp, "snapshot-")
	if err != nil {
		err = fmt.Errorf("create snapshot: %w", err)
	} else if skipped, err = archive(ctx, o, commit, deny, dir); err != nil {
		err = fmt.Errorf("snapshot %.12s: %w", commit, err)
	}
	release := func() { os.RemoveAll(dir); lock.Close() }
	if err != nil {
		release()
		return "", nil, nil, err
	}
	return dir, skipped, release, nil
}

// skip is a committed file the snapshot left out because this file system
// can't hold its name. Run writes each as a transcript line, before the
// agent's events; it never carries the file's contents.
type skip struct {
	Kind string `json:"kind"` // "skipped"
	Path string `json:"path"` // slash-separated, relative to the repository root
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

func archive(ctx context.Context, o Opts, commit string, deny []string, dir string) ([]skip, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The committed bytes on every OS: no CRLF for autocrlf (Git for Windows
	// sets it), nor for core.eol, which is CRLF there and applies to the
	// files .gitattributes marks text.
	cmd := git(ctx, o, "-c", "core.autocrlf=false", "-c", "core.eol=lf", "archive", "--format=tar", commit)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		return nil, fmt.Errorf("git archive: %w", err)
	}
	skipped, xerr := extract(out, dir, deny, runtime.GOOS)
	if xerr == nil {
		_, xerr = io.Copy(io.Discard, out) // the archive's padding
	} else {
		cancel()
	}
	if werr := cmd.Wait(); xerr == nil && werr != nil {
		xerr = fmt.Errorf("git archive: %w: %.300s", werr, stderr.String())
	}
	if xerr == nil && gitDirLayout(dir) {
		xerr = errors.New("the commit's root has a HEAD file with objects/ and refs/ (or a commondir file): " +
			"git would take the snapshot for a repository and could run commands its config names; refusing it")
	}
	return skipped, xerr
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

// extract writes the regular files of the tar stream r into dir, minus the
// denied ones, and returns the ones it skipped: those whose names goos
// can't hold (see unportable) or the file system refused (see refused).
// An unsafe or .git path fails it.
func extract(r io.Reader, dir string, deny []string, goos string) ([]skip, error) {
	tr := tar.NewReader(r)
	var skipped []skip
	written := map[string]bool{} // each path written: true for a file, false for a directory
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return skipped, nil
		} else if err != nil {
			return nil, fmt.Errorf("read archive: %w", err)
		}
		if h.Typeflag != tar.TypeReg {
			continue // directories come with their files; symlinks, submodules, git's pax header
		}
		if !fs.ValidPath(h.Name) || h.Name == "." { // no a/../b: deny globs match clean paths
			return nil, fmt.Errorf("unsafe path %.100q in the archive", h.Name)
		}
		if slices.ContainsFunc(strings.Split(h.Name, "/"), gitName) {
			return nil, fmt.Errorf("the commit holds a .git path (%.100q), which git would read as a repository; refusing it", h.Name)
		}
		if denied(h.Name, deny) {
			continue
		}
		why := unportable(goos, h.Name)
		if why == "" && !filepath.IsLocal(h.Name) { // whatever unportable missed fails, as before
			return nil, fmt.Errorf("unsafe path %.100q in the archive", h.Name)
		}
		if why == "" {
			if why, err = refused(writeFile(filepath.Join(dir, h.Name), tr), h.Name, written); err != nil {
				return nil, err
			}
		}
		if why != "" {
			skipped = append(skipped, skip{Kind: "skipped", Path: h.Name, Why: why})
			continue
		}
		for p, file := h.Name, true; p != "."; p, file = path.Dir(p), false {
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
	ok, _ := path.Match(g[0], s[0])
	return ok && match(g[1:], s[1:])
}

// checkGlobs rejects a deny glob that is empty or malformed.
func checkGlobs(globs []string) error {
	for _, g := range globs {
		for seg := range strings.SplitSeq(strings.Trim(g, "/"), "/") {
			if _, err := path.Match(seg, ""); err != nil || seg == "" {
				return fmt.Errorf("deny glob %q is malformed", g)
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
