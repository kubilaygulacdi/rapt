package hub

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	"github.com/kubilaygulacdi/poke/internal/config"
	"github.com/kubilaygulacdi/poke/internal/identity"
)

const (
	branch     = "main" // the hub's one branch
	remoteMain = "refs/remotes/origin/" + branch
	maxPushes  = 5 // push attempts per Add
	gitTimeout = 2 * time.Minute
)

// gitConfig goes on every git command. The user's own config stays in force
// (SSH, credential helpers, proxies), but nothing may run code or change
// bytes in the checkout: no hooks, no symlinks, no line-ending conversion,
// no commit signing.
var gitConfig = []string{
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.symlinks=false",
	"-c", "core.autocrlf=false",
	"-c", "commit.gpgSign=false",
}

// repoEnv would point git at another repository, as when poke runs from a
// git hook; it is dropped from git's environment.
var repoEnv = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_NAMESPACE", "GIT_PREFIX"}

// Opts says whose poke home this is and how git runs.
type Opts struct {
	Paths  config.Paths
	Handle string   // commits are by "<handle> <handle@users.poke.invalid>"
	Env    []string // git's environment: os.Environ() in production
}

// Git is the Transport over a git hub. Its checkout is <data>/hub; Sync
// and Add take a lock on it, so processes and goroutines take turns.
type Git struct {
	cfg     Local
	dir     string
	opts    Opts
	rejects atomic.Int64 // rejected pushes, for tests
}

var _ Transport = (*Git)(nil)

func configFile(p config.Paths) string { return filepath.Join(p.Config, "hub.json") }

// Open returns the hub this poke home is in, or ErrNotJoined.
func Open(o Opts) (*Git, error) {
	if err := identity.ValidHandle(o.Handle); err != nil {
		return nil, err
	}
	name := configFile(o.Paths)
	b, err := os.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotJoined
	} else if err != nil {
		return nil, fmt.Errorf("read hub config: %w", err)
	}
	g := &Git{dir: filepath.Join(o.Paths.Data, "hub"), opts: o}
	if err := decodeStrict(b, &g.cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", name, err)
	}
	if err := identity.ValidHubID(g.cfg.ID); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return g, nil
}

// Init makes the repository at url, which must have no commits, a new hub
// with the caller as its first admin, and joins it. A local path that
// doesn't exist becomes a bare repository. name defaults to the repo's.
func Init(ctx context.Context, o Opts, url, name string) (g *Git, err error) {
	if g, err = start(o, url); err != nil {
		return nil, err
	}
	if name == "" {
		name = defaultName(g.cfg.URL)
	}
	info := Info{Poke: 1, ID: strings.ToLower(rand.Text()), Name: name, Admins: []string{o.Handle}, Created: now()}
	if err := info.check(); err != nil {
		return nil, err
	}
	if isLocal(g.cfg.URL) {
		if _, err := os.Stat(g.cfg.URL); errors.Is(err, fs.ErrNotExist) {
			if _, err := g.git(ctx, "", "init", "-q", "--bare", "--initial-branch="+branch, g.cfg.URL); err != nil {
				return nil, err
			}
		}
	}
	if refs, err := g.git(ctx, "", "ls-remote", g.cfg.URL); err != nil {
		return nil, err
	} else if refs != "" {
		return nil, fmt.Errorf("%s has commits: a new hub needs an empty repo (to use an existing hub, run poke hub join)", Redact(g.cfg.URL))
	}
	if err := g.clone(ctx); err != nil {
		return nil, err
	}
	defer g.removeOnError(&err)
	if _, err := g.git(ctx, g.dir, "symbolic-ref", "HEAD", "refs/heads/"+branch); err != nil {
		return nil, err
	}
	// Unsigned until slice 5, which signs hub.json and pins the admins.
	if err := g.Add(ctx, map[string][]byte{"hub.json": info.Marshal()}, "hub: init"); err != nil {
		return nil, err
	}
	g.cfg.ID = info.ID
	if err := g.save(); err != nil {
		return nil, err
	}
	return g, nil
}

// Join clones the hub at url, checks that its hub.json parses, and saves
// the hub as this poke home's one hub.
func Join(ctx context.Context, o Opts, url string) (g *Git, err error) {
	if g, err = start(o, url); err != nil {
		return nil, err
	}
	if err := g.clone(ctx, "--branch", branch, "--single-branch"); err != nil {
		return nil, err
	}
	defer g.removeOnError(&err)
	info, err := g.Info()
	if err != nil {
		return nil, fmt.Errorf("not a poke hub: %w", err)
	}
	g.cfg.ID = info.ID
	if err := g.save(); err != nil {
		return nil, err
	}
	return g, nil
}

// start checks that this poke home has no hub yet and no leftover checkout.
func start(o Opts, url string) (*Git, error) {
	if old, err := Open(o); err == nil {
		return nil, fmt.Errorf("%w at %s: poke keeps one hub per poke home (set POKE_HOME for another)", ErrJoined, Redact(old.cfg.URL))
	} else if !errors.Is(err, ErrNotJoined) {
		return nil, err
	}
	if url == "" || url[0] == '-' || strings.ContainsFunc(url, unicode.IsControl) {
		return nil, fmt.Errorf("invalid hub url %q", Redact(url))
	}
	if isLocal(url) {
		abs, err := filepath.Abs(url)
		if err != nil {
			return nil, fmt.Errorf("hub path: %w", err)
		}
		url = abs
	}
	g := &Git{cfg: Local{URL: url}, dir: filepath.Join(o.Paths.Data, "hub"), opts: o}
	if _, err := os.Lstat(g.dir); err == nil {
		return nil, fmt.Errorf("%s exists, a leftover hub checkout: remove it and try again", g.dir)
	}
	return g, nil
}

func (g *Git) clone(ctx context.Context, args ...string) error {
	if err := os.MkdirAll(g.opts.Paths.Data, 0o700); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}
	_, err := g.git(ctx, "", append(append([]string{"clone", "-q"}, args...), "--", g.cfg.URL, g.dir)...)
	return err
}

func (g *Git) removeOnError(err *error) {
	if *err != nil {
		os.RemoveAll(g.dir)
	}
}

// save writes <config>/hub.json, 0600, failing if it exists.
func (g *Git) save() error {
	g.cfg.Joined = now()
	name := configFile(g.opts.Paths)
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return ErrJoined
	} else if err != nil {
		return fmt.Errorf("save hub config: %w", err)
	}
	b, _ := json.MarshalIndent(g.cfg, "", "  ")
	_, err = f.Write(append(b, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(name)
		return fmt.Errorf("save hub config: %w", err)
	}
	return nil
}

func (g *Git) ID() string     { return g.cfg.ID }
func (g *Git) Config() Local  { return g.cfg }
func (g *Git) Dir() string    { return g.dir }
func (g *Git) gitDir() string { return filepath.Join(g.dir, ".git") }

// Info reads hub.json from the checkout. Once joined, it must name the hub
// id pinned then.
func (g *Git) Info() (Info, error) {
	b, err := g.Read("hub.json")
	if err != nil {
		return Info{}, err
	}
	in, err := ParseInfo(b)
	if err == nil && g.cfg.ID != "" && in.ID != g.cfg.ID {
		err = fmt.Errorf("hub.json names hub %s, but this poke home joined %s", in.ID, g.cfg.ID)
	}
	return in, err
}

// Sync fetches the hub and fast-forwards the checkout. History rewritten on
// the hub, as by an admin purge, makes every fetch fail until that is
// handled (a later slice); it is never merged or silently adopted.
func (g *Git) Sync(ctx context.Context) error {
	end, err := g.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	if err := g.fetch(ctx); err != nil {
		return err
	}
	_, err = g.git(ctx, g.dir, "merge", "-q", "--ff-only", remoteMain)
	return err
}

// Add writes the files, commits them and pushes. A rejected push (another
// client pushed first) makes it
// fetch, give up with a *PathTakenError if the hub now has one of the
// paths, else rebase and push again, up to maxPushes attempts. Any other
// failure returns at once. On error the checkout is put back, so nothing
// was published.
func (g *Git) Add(ctx context.Context, files map[string][]byte, msg string) (err error) {
	paths := slices.Sorted(maps.Keys(files))
	if len(paths) == 0 || msg == "" {
		return errors.New("add: no files or no commit message")
	}
	for _, p := range paths {
		if err := CheckPath(p); err != nil {
			return err
		}
		if len(files[p]) > MaxFileSize {
			return fmt.Errorf("add %s: larger than %d bytes", p, MaxFileSize)
		}
	}
	end, err := g.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	defer func() {
		if err != nil {
			_ = g.reset(context.WithoutCancel(ctx)) // best effort; the next begin retries
		}
	}()
	if err := g.write(paths, files); err != nil {
		return err
	}
	if _, err := g.git(ctx, g.dir, append([]string{"add", "--"}, paths...)...); err != nil {
		return err
	}
	if _, err := g.git(ctx, g.dir, "commit", "-q", "-m", msg); err != nil {
		return err
	}
	for attempt := 1; ; attempt++ {
		// The lease makes the push a compare-and-swap: it fails unless the
		// hub's main is still the tip this commit sits on ("" means none
		// yet), so a stale checkout can't bring back history rewritten on
		// the hub. The commit always descends from that tip: nothing forced.
		tip, err := g.tip(ctx)
		if err != nil {
			return err
		}
		out, err := g.git(ctx, g.dir, "push", "--porcelain", "--force-with-lease=refs/heads/"+branch+":"+tip,
			"origin", "HEAD:refs/heads/"+branch)
		if err == nil {
			return nil
		}
		// --porcelain marks each rejected ref with "!", in any language.
		if !strings.Contains("\n"+out, "\n!\t") {
			return err
		}
		g.rejects.Add(1)
		if attempt == maxPushes {
			return fmt.Errorf("the hub rejected %d pushes in a row, try again: %w", maxPushes, err)
		}
		if err := g.fetch(ctx); err != nil {
			return err
		}
		out, err = g.git(ctx, g.dir, append([]string{"ls-tree", "-z", "--name-only", remoteMain, "--"}, paths...)...)
		if err != nil {
			return err
		}
		if taken, _, _ := strings.Cut(out, "\x00"); taken != "" {
			return &PathTakenError{Path: taken}
		}
		if _, err := g.git(ctx, g.dir, "rebase", "-q", remoteMain); err != nil {
			return err
		}
	}
}

// write creates the files in the checkout, never replacing one.
func (g *Git) write(paths []string, files map[string][]byte) error {
	root, err := os.OpenRoot(g.dir)
	if err != nil {
		return fmt.Errorf("open hub checkout: %w", err)
	}
	defer root.Close()
	for _, p := range paths {
		if err := root.MkdirAll(path.Dir(p), 0o700); err != nil {
			return fmt.Errorf("add %s: %w", p, err)
		}
		f, err := root.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			return &PathTakenError{Path: p}
		} else if err != nil {
			return fmt.Errorf("add %s: %w", p, err)
		}
		_, err = f.Write(files[p])
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fmt.Errorf("add %s: %w", p, err)
		}
	}
	return nil
}

// Read returns a file from the checkout. git checks out no symlinks here
// (core.symlinks=false), and os.Root keeps the read inside the checkout.
func (g *Git) Read(p string) ([]byte, error) {
	if err := CheckPath(p); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(g.dir)
	if err != nil {
		return nil, fmt.Errorf("open hub checkout: %w", err)
	}
	defer root.Close()
	f, err := root.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("read hub file: %w", err)
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("read hub file: %s is not a regular file", p)
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err == nil && len(b) > MaxFileSize {
		err = fmt.Errorf("hub file %s is larger than %d bytes", p, MaxFileSize)
	}
	return b, err
}

// List returns the sorted names in a directory of the checkout.
func (g *Git) List(dir string) ([]string, error) {
	if err := CheckPath(dir); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(g.dir)
	if err != nil {
		return nil, fmt.Errorf("open hub checkout: %w", err)
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("list hub directory: %w", err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names, nil
}

// Head is the checkout's commit, abbreviated.
func (g *Git) Head(ctx context.Context) (string, error) {
	out, err := g.git(ctx, g.dir, "rev-parse", "--short=12", "HEAD")
	return strings.TrimSpace(out), err
}

// Added counts the files the checkout has gained since commit from.
func (g *Git) Added(ctx context.Context, from string) (int, error) {
	out, err := g.git(ctx, g.dir, "diff-tree", "-r", "-z", "--name-only", "--no-renames", "--diff-filter=A", from, "HEAD")
	return strings.Count(out, "\x00"), err
}

// LastSync is when the checkout last fetched the hub, or else joined it.
func (g *Git) LastSync() time.Time {
	if st, err := os.Stat(filepath.Join(g.gitDir(), "FETCH_HEAD")); err == nil {
		return st.ModTime().UTC().Truncate(time.Second)
	}
	return g.cfg.Joined
}

// begin locks the checkout and resets it to the hub tip last fetched, which
// is where every finished Sync or Add leaves it. That undoes what an
// interrupted Add left: a rebase, a lock file, a commit or loose files.
func (g *Git) begin(ctx context.Context) (end func(), err error) {
	f, err := os.OpenFile(filepath.Join(g.gitDir(), "poke.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("lock hub checkout: %w", err)
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			break
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	if err == nil {
		err = g.reset(ctx)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// reset puts the checkout at the hub tip last fetched, with nothing else in
// it. With no tip yet (hub init's first commit) it does nothing. Only poke
// works in the checkout, under the lock, so a git lock file here is stale.
func (g *Git) reset(ctx context.Context) error {
	tip, err := g.tip(ctx)
	if err != nil || tip == "" {
		return err
	}
	for _, name := range []string{"rebase-merge", "rebase-apply", "index.lock"} {
		os.RemoveAll(filepath.Join(g.gitDir(), name))
	}
	if _, err := g.git(ctx, g.dir, "reset", "-q", "--hard", tip); err != nil {
		return err
	}
	_, err = g.git(ctx, g.dir, "clean", "-q", "-ffd")
	return err
}

// tip is the hub's main as last fetched or pushed, "" if there is none.
func (g *Git) tip(ctx context.Context) (string, error) {
	out, err := g.git(ctx, g.dir, "for-each-ref", "--format=%(objectname)", remoteMain)
	return strings.TrimSpace(out), err
}

func (g *Git) fetch(ctx context.Context) error {
	_, err := g.git(ctx, g.dir, "fetch", "-q", "--no-tags", "origin", "refs/heads/"+branch+":"+remoteMain)
	return err
}

// git runs git in dir ("" for the current directory) and returns stdout.
// Errors carry git's messages, redacted and without control characters,
// but never the arguments, which may hold the URL.
func (g *Git) git(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append(slices.Clone(gitConfig), args...)...)
	cmd.Dir = dir
	cmd.WaitDelay = 5 * time.Second
	h := g.opts.Handle
	cmd.Env = append(slices.DeleteFunc(slices.Clone(g.opts.Env), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(repoEnv, k)
	}), "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME="+h, "GIT_AUTHOR_EMAIL="+h+"@users.poke.invalid",
		"GIT_COMMITTER_NAME="+h, "GIT_COMMITTER_EMAIL="+h+"@users.poke.invalid")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.String(), nil
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	var msg []string
	for line := range strings.Lines(stderr.String() + stdout.String()) {
		line = strings.TrimSpace(strings.Map(dropControl, line))
		if line != "" && !strings.HasPrefix(line, "hint:") {
			msg = append(msg, line)
		}
	}
	if len(msg) == 0 {
		return stdout.String(), fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.String(), fmt.Errorf("git %s: %w: %s", args[0], err, Redact(strings.Join(msg, "; ")))
}

// isLocal reports whether git reads u as a local path: not scheme://…, and
// not the scp-like host:path form, which has a colon before any slash.
func isLocal(u string) bool {
	colon, slash := strings.IndexByte(u, ':'), strings.IndexByte(u, '/')
	return !strings.Contains(u, "://") && (colon < 0 || slash >= 0 && slash < colon)
}

// defaultName is the repo's name: "team" for git@example.com:org/team.git.
func defaultName(u string) string {
	u = strings.TrimSuffix(strings.TrimRight(u, "/"), ".git")
	if name := u[strings.LastIndexAny(u, "/:")+1:]; identity.ValidName(name) == nil {
		return name
	}
	return "hub"
}

func dropControl(r rune) rune {
	if unicode.IsControl(r) {
		return -1
	}
	return r
}

func now() time.Time { return time.Now().UTC().Truncate(time.Second) }
