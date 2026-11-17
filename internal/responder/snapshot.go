package responder

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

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
// private directory under <data>/tmp and returns its real path, and release,
// which removes it. That is what git archive gives: committed files only, no
// .git. Only regular files are written, with their directories: symlinks,
// which could point out of the snapshot, and submodules are left out, and so
// is a directory whose files are all denied. Until release, the run holds
// the snapshot lock; see lockTmp.
func snapshot(ctx context.Context, o Opts, commit string, deny []string) (string, func(), error) {
	tmp := filepath.Join(o.Paths.Data, "tmp")
	if err := privateDir(tmp); err != nil {
		return "", nil, err
	}
	tmp, err := filepath.EvalSymlinks(tmp) // the agent reports real paths
	if err != nil {
		return "", nil, err
	}
	lock, err := lockTmp(tmp)
	if err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp(tmp, "snapshot-")
	if err != nil {
		err = fmt.Errorf("create snapshot: %w", err)
	} else if err = archive(ctx, o, commit, deny, dir); err != nil {
		err = fmt.Errorf("snapshot %.12s: %w", commit, err)
	}
	release := func() { os.RemoveAll(dir); lock.Close() }
	if err != nil {
		release()
		return "", nil, err
	}
	return dir, release, nil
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

func archive(ctx context.Context, o Opts, commit string, deny []string, dir string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := git(ctx, o, "archive", "--format=tar", commit)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		return fmt.Errorf("git archive: %w", err)
	}
	xerr := extract(out, dir, deny)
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
	return xerr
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

func extract(r io.Reader, dir string, deny []string) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		} else if err != nil {
			return fmt.Errorf("read archive: %w", err)
		}
		if h.Typeflag != tar.TypeReg {
			continue // directories come with their files; symlinks, submodules, git's pax header
		}
		if !filepath.IsLocal(h.Name) || path.Clean(h.Name) != h.Name { // no a/../b: deny globs match clean paths
			return fmt.Errorf("unsafe path %.100q in the archive", h.Name)
		}
		if slices.ContainsFunc(strings.Split(h.Name, "/"), gitName) {
			return fmt.Errorf("the commit holds a .git path (%.100q), which git would read as a repository; refusing it", h.Name)
		}
		if denied(h.Name, deny) {
			continue
		}
		if err := writeFile(filepath.Join(dir, h.Name), tr); err != nil {
			return err
		}
	}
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
