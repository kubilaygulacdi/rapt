package hub

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/envvar"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/proctree"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

const (
	branch     = "main"                     // the hub's one branch
	tipRef     = "refs/remotes/origin/main" // the hub's main, last fetched and checked
	incoming   = "refs/rapt/incoming"       // a fetch lands here until it is checked
	maxPushes  = 5                          // push attempts per Add
	gitTimeout = 2 * time.Minute
)

// gitConfig goes on every git command. The user's own config stays in force
// (SSH, credential helpers, proxies), but nothing may run code, sign or
// recurse: no hooks, no gpg, no submodules, no ext:: transport. Auto gc
// runs inside the command, under rapt's lock, never detached. Every fetched
// object is checked, and malformed tree names (.git, ., .., a/b, empty) are
// errors, not warnings: read-tree would fold such a tree into another.
var gitConfig = []string{
	"-c", "core.hooksPath=/dev/null",
	"-c", "commit.gpgSign=false",
	"-c", "push.gpgSign=false",
	"-c", "merge.verifySignatures=false",
	"-c", "log.showSignature=false",
	"-c", "submodule.recurse=false",
	"-c", "protocol.ext.allow=never",
	"-c", "gc.autoDetach=false",
	"-c", "maintenance.autoDetach=false",
	"-c", "fetch.fsckObjects=true",
	"-c", "fetch.fsck.hasDotgit=error",
	"-c", "fetch.fsck.hasDot=error",
	"-c", "fetch.fsck.hasDotdot=error",
	"-c", "fetch.fsck.fullPathname=error",
	"-c", "fetch.fsck.emptyName=error",
}

// The most a git command may print, and the most entries List returns, so
// a hostile hub can't make rapt hold hundreds of MB. Tests lower them.
var (
	maxOutput  = 16 << 20
	maxEntries = 100_000
)

// MaxEntries and MaxOutput are the caps above, for messages.
func MaxEntries() int { return maxEntries }
func MaxOutput() int  { return maxOutput }

// repoEnv would point git at another repository or change how it reads one,
// as when rapt runs from a git hook: what `git rev-parse --local-env-vars`
// lists, plus GIT_NAMESPACE. It is dropped from git's environment.
var repoEnv = []string{"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS",
	"GIT_CONFIG_COUNT", "GIT_OBJECT_DIRECTORY", "GIT_DIR", "GIT_WORK_TREE", "GIT_IMPLICIT_WORK_TREE",
	"GIT_GRAFT_FILE", "GIT_INDEX_FILE", "GIT_NO_REPLACE_OBJECTS", "GIT_REPLACE_REF_BASE", "GIT_PREFIX",
	"GIT_SHALLOW_FILE", "GIT_COMMON_DIR", "GIT_NAMESPACE"}

// Opts says whose rapt home this is and how git runs.
type Opts struct {
	Paths  config.Paths
	Handle string   // commits are by "<handle> <handle@users.rapt.invalid>"
	Env    []string // git's environment: os.Environ() in production
}

// Git is the Transport over a git hub. Locally it is a bare repo at
// <data>/hub.git with no working tree: files only ever go into and come out
// of git's object store, so no attribute, filter, ignore rule, symlink or
// file-system quirk touches their bytes. Sync and Add take a lock on the
// repo, so processes and goroutines take turns; Read and List need none.
type Git struct {
	cfg     Local
	repo    string
	opts    Opts
	rejects atomic.Int64 // rejected pushes, for tests
	// rejected, if set, runs after each rejected push: tests make a
	// race there.
	rejected func()
}

// stuckPause is how long add waits, after a rejected push that left the
// hub's main where it was, before its one more try: a ref lock on the hub
// clears in a moment, a protected branch or a hook never does.
var stuckPause = time.Second

var _ Transport = (*Git)(nil)

func configFile(p config.Paths) string { return filepath.Join(p.Config, "hub.json") }

// Open returns the hub this rapt home is in, or ErrNotJoined.
func Open(o Opts) (*Git, error) {
	if err := identity.ValidHandle(o.Handle); err != nil {
		return nil, err
	}
	// As for identity: a directory others can write lets them edit the
	// repo's config, and git runs commands named there.
	for _, dir := range []string{o.Paths.Config, o.Paths.Data, filepath.Join(o.Paths.Data, "hub.git")} {
		if err := safefs.CheckDir(dir, os.Getuid(), 0o022, true); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	name := configFile(o.Paths)
	b, err := os.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotJoined
	} else if err != nil {
		return nil, fmt.Errorf("read hub config: %w", err)
	}
	g := &Git{repo: filepath.Join(o.Paths.Data, "hub.git"), opts: o}
	if err := decodeStrict(b, &g.cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", name, err)
	}
	if err := g.cfg.Pin.check(); err != nil {
		return nil, fmt.Errorf("%s: %w (a rapt home that joined before hubs were signed must join again)", name, err)
	}
	return g, nil
}

// Setup is the caller's part of hub init and join, run once hub.json is
// known and before anything is saved. signer is the admin whose signature
// hub.json carries. It returns files to publish (people cards), or an
// error that undoes the init or join.
type Setup func(g *Git, in Info, signer Admin) (map[string][]byte, error)

// Init makes the repository at url, which must have no commits, a new hub
// with id, the caller (o.Handle), as its one admin, and joins it. A local path that
// doesn't exist becomes a bare repository. name defaults to the repo's.
// The first commit holds hub.json, signed by id, and the files setup
// returns. The rapt home pins that hub.json.
func Init(ctx context.Context, o Opts, id identity.Identity, url, name string, setup Setup) (g *Git, err error) {
	if g, err = start(o, url); err != nil {
		return nil, err
	}
	if name == "" {
		name = defaultName(g.cfg.URL)
	}
	admin := Admin{Handle: id.Handle, PublicKey: id.PublicKey().String()}
	info := Info{Rapt: 1, ID: strings.ToLower(rand.Text()), Name: name, Created: now(), Admins: []Admin{admin}}
	if err := info.check(); err != nil {
		return nil, err
	}
	b := info.Marshal()
	sig, err := id.Sign(identity.Target{Hub: info.ID, Path: InfoFile, Purpose: identity.Author}, b)
	if err != nil {
		return nil, err
	}
	if isLocal(g.cfg.URL) {
		// A new local hub holds everyone's threads: private to the user, as
		// the rapt home's own repo, whatever the umask.
		if _, err := os.Stat(g.cfg.URL); errors.Is(err, fs.ErrNotExist) {
			if err := os.MkdirAll(g.cfg.URL, 0o700); err != nil {
				return nil, fmt.Errorf("create hub repo: %w", err)
			}
			if _, err := g.gitIn(ctx, g.cfg.URL, nil, nil, "init", "-q", "--bare", "--shared=0600", "--initial-branch="+branch); err != nil {
				return nil, err
			}
		}
	}
	if err := g.create(ctx); err != nil {
		return nil, err
	}
	defer g.removeOnError(&err)
	if refs, err := g.git(ctx, slices.Concat([]string{"ls-remote"}, g.pack("upload"), []string{g.cfg.URL})...); err != nil {
		return nil, err
	} else if refs != "" {
		return nil, fmt.Errorf("%s has commits: a new hub needs an empty repo (to use an existing hub, run rapt hub join)", Redact(g.cfg.URL))
	}
	files, more := map[string][]byte{}, map[string][]byte(nil)
	if more, err = setup(g, info, admin); err != nil {
		return nil, err
	}
	maps.Copy(files, more)
	files[InfoFile], files[InfoFile+".sig"] = b, sig
	if err := g.Add(ctx, files, "hub: init"); err != nil {
		return nil, err
	}
	g.cfg.Pin = pinOf(info, b)
	if err := g.save(); err != nil {
		return nil, err
	}
	return g, nil
}

// Join fetches the hub at url and verifies hub.json and its signature
// (VerifyInfo). setup, which must confirm the hub with the user, then
// decides: if it fails, Join stores nothing. Otherwise the rapt home pins
// hub.json, publishes setup's files and saves the hub as its one hub.
func Join(ctx context.Context, o Opts, url string, setup Setup) (g *Git, err error) {
	if g, err = start(o, url); err != nil {
		return nil, err
	}
	if err := g.create(ctx); err != nil {
		return nil, err
	}
	defer g.removeOnError(&err)
	if err := g.Sync(ctx); err != nil {
		return nil, err
	}
	b, err := g.Read(InfoFile)
	sig, serr := g.Read(InfoFile + ".sig")
	if err = errors.Join(err, serr); err != nil {
		return nil, fmt.Errorf("not a signed rapt hub: %w", err)
	}
	info, signer, err := VerifyInfo(b, sig)
	if err != nil {
		return nil, err
	}
	g.cfg.Pin = pinOf(info, b)
	files, err := setup(g, info, signer)
	if err == nil && len(files) > 0 {
		err = g.Add(ctx, files, "hub: join "+o.Handle)
	}
	if err == nil {
		err = g.save()
	}
	if err != nil {
		return nil, err
	}
	return g, nil
}

// start checks that this rapt home has no hub yet and that url is usable.
func start(o Opts, url string) (*Git, error) {
	if old, err := Open(o); err == nil {
		return nil, fmt.Errorf("%w at %s: rapt keeps one hub per rapt home (set RAPT_HOME for another)", ErrJoined, Redact(old.cfg.URL))
	} else if !errors.Is(err, ErrNotJoined) {
		return nil, err
	}
	if url == "" || url[0] == '-' || strings.ContainsFunc(url, unicode.IsControl) {
		return nil, fmt.Errorf("invalid hub url %q", Redact(url))
	}
	if hasCredential(url) {
		return nil, fmt.Errorf("hub url %s carries a password or token, and rapt stores no git secrets: use a git credential helper or SSH", Redact(url))
	}
	if isLocal(url) {
		abs, err := filepath.Abs(url)
		if err != nil {
			return nil, fmt.Errorf("hub path: %w", err)
		}
		url = abs
	}
	g := &Git{cfg: Local{URL: url}, repo: filepath.Join(o.Paths.Data, "hub.git"), opts: o}
	if _, err := os.Lstat(g.repo); err == nil {
		return nil, fmt.Errorf("%s exists, a leftover hub repo: remove it and try again", g.repo)
	}
	return g, nil
}

// create makes the local bare repo, private to the user whatever the umask.
func (g *Git) create(ctx context.Context) error {
	if err := os.MkdirAll(g.opts.Paths.Data, 0o700); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}
	_, err := g.git(ctx, "init", "-q", "--bare", "--shared=0600")
	return err
}

func (g *Git) removeOnError(err *error) {
	if *err != nil {
		os.RemoveAll(g.repo)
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
	if _, err = f.Write(append(b, '\n')); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(name)
		return fmt.Errorf("save hub config: %w", err)
	}
	return nil
}

func (g *Git) ID() string    { return g.cfg.ID }
func (g *Git) Config() Local { return g.cfg }
func (g *Git) Dir() string   { return g.repo }

// Info reads hub.json, which must be the pinned one.
func (g *Git) Info() (Info, error) {
	b, err := g.Read(InfoFile)
	if err == nil {
		err = g.cfg.Match(b)
	}
	if err != nil {
		return Info{}, err
	}
	return ParseInfo(b)
}

// Sync fetches the hub's main and makes it the local tip if it keeps the
// append-only rule (see fetch).
func (g *Git) Sync(ctx context.Context) error {
	unlock, err := g.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return g.fetch(ctx)
}

// Add publishes files other than messages: a path under threads/ is
// refused, since messages reach the hub only through AddMessage.
func (g *Git) Add(ctx context.Context, files map[string][]byte, msg string) error {
	for p := range files {
		if strings.HasPrefix(p, threads) {
			return fmt.Errorf("add %s: messages reach the hub only through the approval gate", p)
		}
	}
	return g.add(ctx, files, msg)
}

// AddMessage is Add for messages, the files under threads/. Only
// internal/flow's Approve calls it, once the author has typed the
// confirmation on a terminal; a test in internal/flow checks that.
func (g *Git) AddMessage(ctx context.Context, files map[string][]byte, msg string) error {
	for p := range files {
		if !strings.HasPrefix(p, threads) {
			return fmt.Errorf("add message %s: not under %s", p, threads)
		}
	}
	return g.add(ctx, files, msg)
}

// threads is the hub directory that holds the messages.
const threads = "threads/"

// add stores the files' exact bytes in git's object store, builds one
// commit adding them to the local tip and pushes it with a lease on that
// tip. A rejected push (another client pushed first) makes it fetch and
// build again on the new tip, up to maxPushes attempts; a path the tip
// already has is a *PathTakenError. Any other failure returns at once.
// Nothing is written outside the object store, so a failed Add leaves
// nothing behind.
func (g *Git) add(ctx context.Context, files map[string][]byte, msg string) error {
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
	unlock, err := g.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	blobs := make(map[string]string, len(paths))
	for _, p := range paths {
		blob, err := g.gitIn(ctx, g.repo, files[p], nil, "hash-object", "-w", "--no-filters", "--stdin")
		if err != nil {
			return err
		}
		blobs[p] = strings.TrimSpace(blob)
	}
	stuck := false // a push was refused with the hub's main where it was
	for attempt := 1; ; attempt++ {
		tip, err := g.tip(ctx)
		if err != nil {
			return err
		}
		commit, err := g.commit(ctx, tip, blobs, msg)
		if err != nil || commit == "" {
			return err // "": the hub has these exact files already
		}
		// The lease makes the push a compare-and-swap: it fails unless the
		// hub's main is still tip ("": no main yet). commit descends from
		// tip, so nothing is ever forced.
		args := []string{"push", "--porcelain", "--force-with-lease=refs/heads/" + branch + ":" + tip}
		args = append(args, g.pack("receive")...)
		out, err := g.git(ctx, append(args, g.cfg.URL, commit+":refs/heads/"+branch)...)
		if err == nil {
			_, err = g.git(ctx, "update-ref", tipRef, commit, tip)
			return err
		}
		// --porcelain marks each rejected ref with "!", in any language.
		_, line, rejected := strings.Cut("\n"+out, "\n!\t")
		if !rejected {
			return err
		}
		g.rejects.Add(1)
		if g.rejected != nil {
			g.rejected()
		}
		if err := g.fetch(ctx); err != nil {
			return err
		}
		// A retry is for another push landing first. It may come back as
		// [rejected] or, caught by the hub itself, as [remote rejected];
		// either way the hub's main moved. If it didn't, it is a ref lock
		// on the hub, which clears in a moment, or a refusal for good (a
		// protected branch, a hook): one more try after a pause, then no
		// more.
		if now, terr := g.tip(ctx); terr != nil {
			return terr
		} else if now == tip && stuck {
			line, _, _ = strings.Cut(line, "\n")
			why := strings.Map(dropControl, line[strings.LastIndex(line, "\t")+1:])
			return fmt.Errorf("the hub refused the push %.200s twice, and its main did not move, so rapt did not retry: %w", why, err)
		} else if now == tip {
			stuck = true
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(stuckPause):
			}
		}
		if attempt == maxPushes {
			return fmt.Errorf("the hub rejected %d pushes in a row, try again: %w", maxPushes, err)
		}
	}
}

// commit builds, in a temporary index, a commit adding the blobs to tip
// ("" for the first commit). A path tip has with other content is taken,
// and so is a message's seq and version in its thread folder.
// One it has with the same content is done already, as when an earlier
// push landed but its reply was lost; if all are, commit returns "".
func (g *Git) commit(ctx context.Context, tip string, blobs map[string]string, msg string) (string, error) {
	index := filepath.Join(g.repo, "rapt-index")
	os.Remove(index)
	defer os.Remove(index)
	env := []string{"GIT_INDEX_FILE=" + index}
	paths := slices.Sorted(maps.Keys(blobs))
	args := []string{"commit-tree", "", "-m", msg}
	done := map[string]bool{}
	if tip != "" {
		out, err := g.git(ctx, append([]string{"ls-tree", "-z", tip, "--"}, paths...)...)
		if err != nil {
			return "", err
		}
		for rec := range strings.SplitSeq(out, "\x00") {
			if meta, name, ok := strings.Cut(rec, "\t"); ok && meta != "100644 blob "+blobs[name] {
				return "", &PathTakenError{Path: name}
			} else if ok {
				done[name] = true
			}
		}
		// A message's place in its thread folder is its seq and version: a
		// name there under another kind, whatever its mode, takes it too, a
		// kind a newer rapt wrote as well.
		// Names lists the same names, so the flow never picks such a seq.
		for _, p := range paths {
			l, err := message.ParsePath(p)
			if err != nil {
				continue
			}
			names, err := g.names(ctx, tip, path.Dir(p))
			if err != nil {
				return "", err
			}
			for _, n := range names {
				n = path.Dir(p) + "/" + n
				if o, err := message.ParsePath(n); (err == nil || errors.Is(err, message.ErrNewer)) && n != p && o.Seq == l.Seq && o.Version == l.Version {
					return "", &PathTakenError{Path: n}
				}
			}
		}
		if _, err := g.gitIn(ctx, g.repo, nil, env, "read-tree", tip); err != nil {
			return "", err
		}
		args = append(args, "-p", tip)
	}
	update := []string{"update-index", "--add"}
	for _, p := range paths {
		if !done[p] {
			update = append(update, "--cacheinfo", "100644,"+blobs[p]+","+p)
		}
	}
	if len(update) == 2 {
		return "", nil
	}
	if _, err := g.gitIn(ctx, g.repo, nil, env, update...); err != nil {
		return "", err
	}
	tree, err := g.gitIn(ctx, g.repo, nil, env, "write-tree")
	if args[1] = strings.TrimSpace(tree); err != nil {
		return "", err
	}
	if tip != "" {
		// read-tree folds a malformed tree, say one with a name twice, into
		// a valid one, so the commit could change a file. fetch's fsck keeps
		// such trees out; this is the second line.
		changed, err := g.git(ctx, "diff-tree", "-r", "-z", "--no-renames", "--name-only", "--diff-filter=DMT", tip, args[1])
		if err != nil {
			return "", err
		} else if changed != "" {
			return "", historyError("the local hub tip is malformed: adding to it would change " + pathList(changed))
		}
	}
	commit, err := g.git(ctx, args...)
	return strings.TrimSpace(commit), err
}

// fetch fetches the hub's main and makes it the local tip, unless it breaks
// the hub's append-only rule: it must descend from the old tip, in one
// chain, and no commit since, on a first fetch none at all, may change,
// delete or retype a file (firstChange). Once the rapt home has pinned
// hub.json, the new tip's must also match the pin. Such a tip is never
// adopted.
func (g *Git) fetch(ctx context.Context) error {
	old, err := g.tip(ctx)
	if err != nil {
		return err
	}
	if _, err := g.git(ctx, slices.Concat([]string{"fetch", "-q", "--no-tags"}, g.pack("upload"), []string{g.cfg.URL, "+refs/heads/" + branch + ":" + incoming})...); err != nil {
		if _, lerr := g.git(ctx, slices.Concat([]string{"ls-remote", "--exit-code"}, g.pack("upload"), []string{g.cfg.URL, "refs/heads/" + branch})...); old != "" && exitCode(lerr) == 2 {
			return errRewritten // the branch is gone
		}
		return err
	}
	out, err := g.git(ctx, "rev-parse", "--verify", incoming+"^{commit}")
	tip := strings.TrimSpace(out)
	if err != nil || tip == old {
		return err
	}
	if old != "" {
		if _, err := g.git(ctx, "merge-base", "--is-ancestor", old, tip); exitCode(err) == 1 {
			return errRewritten
		} else if err != nil {
			return err
		}
	}
	// One chain: a merge could bring in a side branch whose files a walk of
	// the history lists before older ones (FirstAdded). rapt's own commits
	// have one parent.
	rng := tip
	if old != "" {
		rng = old + ".." + tip
	}
	if out, err := g.git(ctx, "rev-list", "--min-parents=2", "-n", "1", rng); err != nil {
		return err
	} else if merge := strings.TrimSpace(out); merge != "" {
		return historyError(fmt.Sprintf("hub history has a merge commit %.12s; a rapt hub is written only by rapt", merge))
	}
	if err := g.checkLayout(ctx, old, tip); err != nil {
		return err
	}
	if c, p, err := g.firstChange(ctx, old, tip); err != nil {
		return err
	} else if c != "" {
		return historyError(fmt.Sprintf("hub commit %.12s changed or deleted an existing file: %s; a rapt hub only ever gets new files, so rapt does not adopt it. %s", c, pathList(p), dropCommit(c)))
	}
	if g.cfg.SHA256 != "" {
		b, err := g.readAt(tip, InfoFile)
		if err == nil {
			err = g.cfg.Match(b)
		}
		if err != nil {
			return err
		}
	}
	_, err = g.git(ctx, "update-ref", tipRef, tip, old)
	return err
}

// checkLayout refuses a tip that, since old ("" for none), adds a file,
// symlink or submodule where rapt's layout needs a folder (layoutDir):
// one at threads/2026 would make every later add under it fail, and since
// nothing on the hub is ever deleted, for good. The error names the first
// commit in the range that puts one there, and how an admin drops it.
func (g *Git) checkLayout(ctx context.Context, old, tip string) error {
	args, rng := []string{"ls-tree", "-r", "-z", "--name-only", tip}, tip
	if old != "" {
		args, rng = []string{"diff-tree", "-r", "-z", "--no-renames", "--name-only", "--diff-filter=A", old, tip}, old+".."+tip
	}
	out, err := g.gitTo(ctx, g.repo, nil, nil, &capped{max: maxOutput, keep: layoutDir}, args...)
	if err != nil || out == "" {
		return err
	}
	bad := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	c, p := g.firstNonDir(ctx, rng, bad[:min(len(bad), 100)])
	if c == "" {
		return historyError(fmt.Sprintf("the hub's new history puts a file at %s, where rapt needs a folder, so nothing could be added there again; rapt does not adopt it. "+
			"An admin drops it by setting the hub's main back to the commit before the one that added it", pathList(bad[0])))
	}
	return historyError(fmt.Sprintf("hub commit %.12s puts a file at %s, where rapt needs a folder, so nothing could be added there again; rapt does not adopt it. %s", c, pathList(p), dropCommit(c)))
}

// dropCommit is how an admin takes commit c, and all after it, off the hub.
func dropCommit(c string) string {
	return fmt.Sprintf("An admin drops it by setting the hub's main back to the commit before it, in the hub repo of a rapt home that fetched it ('rapt hub status' shows it): "+
		"git --git-dir=<repo> push --force <hub URL> %.12s~1:main", c)
}

// firstChange is the oldest commit after old ("" for the history's start)
// up to tip that changes, deletes or retypes a file, and that file; "" if
// none does. Every commit counts, not only what tip has in the end: what
// rapt reads from the history, which file came first and the documents'
// numbers, looks at each commit's own files. No rapt ever wrote such a
// commit: Add only adds.
func (g *Git) firstChange(ctx context.Context, old, tip string) (commit, path string, err error) {
	err = g.eachChange(ctx, old, tip, "DMT", "", func(c string, f Addition) {
		if commit == "" {
			commit, path = c, f.Path
		}
	})
	return commit, path, err
}

// changeBatch is how many commits eachChange hands one git diff-tree. Tests
// lower it.
var changeBatch = 4096

// eachChange calls each for every file that a commit after old ("" for the
// history's start) up to tip changed in a way filter, a --diff-filter,
// names, below dir if not "": oldest commit first. The file is as that
// commit has it. Only plumbing runs, rev-list and diff-tree, which take
// nothing from the person's own log and diff settings, so every client
// gets the same; and both are read as they come, so no number of commits
// or files makes it fail.
func (g *Git) eachChange(ctx context.Context, old, tip, filter, dir string, each func(commit string, f Addition)) error {
	args := []string{"diff-tree", "--stdin", "--root", "-r", "-z", "--raw", "--no-abbrev", "--no-renames", "--ignore-submodules=none", "--diff-filter=" + filter}
	if dir != "" {
		args = append(args, "--", dir+"/")
	}
	var batch []byte
	diff := func() error {
		if len(batch) == 0 {
			return nil
		}
		// "<commit>", then per file ":<old mode> <mode> <old> <oid> A" and
		// its path, each ended by NUL.
		commit, next := "", Addition{}
		stdout := &capped{max: maxOutput, keep: func(rec string) bool {
			if next.Mode != "" {
				next.Path = rec
				each(commit, next)
				next = Addition{}
			} else if f := strings.Fields(rec); len(f) == 5 && rec[0] == ':' {
				next = Addition{Mode: f[1], OID: f[3]}
			} else {
				commit = rec
			}
			return false
		}}
		_, err := g.gitTo(ctx, g.repo, batch, []string{"GIT_LITERAL_PATHSPECS=1"}, stdout, args...)
		batch = nil
		return err
	}
	rng := tip
	if old != "" {
		rng = old + ".." + tip
	}
	n := 0
	var derr error
	commits := &capped{max: maxOutput, sep: '\n', keep: func(c string) bool {
		if derr != nil {
			return false
		}
		batch = append(append(batch, c...), '\n')
		if n++; n%changeBatch == 0 {
			derr = diff()
		}
		return false
	}}
	_, err := g.gitTo(ctx, g.repo, nil, nil, commits, "rev-list", "--reverse", "--topo-order", rng)
	if err = cmp.Or(derr, err); err != nil {
		return err
	}
	return diff()
}

// MaxCardVersions is the most versions a card folder (people/<handle>/,
// projects/<slug>/) may hold: the registry reads none of a folder with more
// (it is flooded, and its member or project has no card).
const MaxCardVersions = 256

// CardVersion is n for a card version's name, v<n>.json, n from 1 to 2^20
// written without leading zeros, else 0.
func CardVersion(name string) int {
	s, ok := strings.CutPrefix(name, "v")
	s, ok2 := strings.CutSuffix(s, ".json")
	if n, err := strconv.Atoi(s); ok && ok2 && err == nil && n >= 1 && n <= 1<<20 && strconv.Itoa(n) == s {
		return n
	}
	return 0
}

// firstNonDir is the oldest commit in rng, and its path, whose own change
// leaves one of paths as something other than a folder; "" if git can't
// tell. History is one chain, so each commit's change is against its one
// parent. The paths are hub content: git reads them literally.
func (g *Git) firstNonDir(ctx context.Context, rng string, paths []string) (commit, path string) {
	out, err := g.gitIn(ctx, g.repo, nil, []string{"GIT_LITERAL_PATHSPECS=1"},
		append([]string{"log", "--reverse", "--format=%H", "-z", "--raw", "--no-renames", "--no-abbrev", rng, "--"}, paths...)...)
	if err != nil {
		return "", ""
	}
	// %H\x00, then per change "\n:<old mode> <new mode> <old> <new> <status>\x00<path>\x00"
	f := strings.Split(out, "\x00")
	for i := 0; i < len(f); i++ {
		tok := strings.TrimPrefix(f[i], "\n")
		if !strings.HasPrefix(tok, ":") {
			commit = tok
			continue
		}
		if i++; i >= len(f) {
			break
		}
		if m := strings.Fields(tok); len(m) == 5 && m[1] != "000000" && m[1] != "040000" && slices.Contains(paths, f[i]) {
			return commit, f[i]
		}
	}
	return "", ""
}

// layoutDir reports whether rapt's layout (docs/design.md §3.1) needs hub
// path p to be a folder: people, projects and threads; a handle in people
// and a slug in projects; a year in threads, and a thread id in a year;
// and a signature's countersignature folder, <file>.sig.d.
func layoutDir(p string) bool {
	s := strings.Split(p, "/")
	switch {
	case strings.HasSuffix(s[len(s)-1], ".sig.d"):
		return true
	case len(s) == 1:
		return p == "people" || p == "projects" || p == "threads"
	case len(s) == 2 && s[0] == "people":
		return identity.ValidHandle(s[1]) == nil
	case len(s) == 2 && s[0] == "projects":
		return message.ValidSlug(s[1])
	case len(s) <= 3 && s[0] == "threads" && len(s[1]) == 4 && strings.Trim(s[1], "0123456789") == "":
		return len(s) == 2 || message.ValidThreadID(s[2])
	}
	return false
}

// Read returns a regular file's bytes at the local tip, exactly as stored.
func (g *Git) Read(p string) ([]byte, error) { return g.readAt(tipRef, p) }

// readAt returns a regular file's bytes at commit rev.
func (g *Git) readAt(rev, p string) ([]byte, error) {
	if err := CheckPath(p); err != nil {
		return nil, err
	}
	ctx := context.Background()
	out, err := g.git(ctx, "ls-tree", "-z", "--long", rev, "--", p) // <mode> <type> <object> <size>\t<path>
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, fmt.Errorf("read hub file %s: %w", p, fs.ErrNotExist)
	}
	recs := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	meta, name, _ := strings.Cut(recs[0], "\t")
	f := strings.Fields(meta)
	if len(recs) != 1 || name != p || len(f) != 4 {
		return nil, fmt.Errorf("read hub file %s: unexpected ls-tree output", p)
	}
	if f[0] != "100644" && f[0] != "100755" {
		return nil, fmt.Errorf("read hub file %s: %w", p, ErrNotRegular)
	}
	if size, err := strconv.Atoi(f[3]); err != nil || size > MaxFileSize {
		return nil, fmt.Errorf("read hub file %s: larger than %d bytes: %w", p, MaxFileSize, ErrTooLarge)
	}
	b, err := g.git(ctx, "cat-file", "blob", f[2])
	return []byte(b), err
}

// List returns the sorted names of the regular files and directories in dir
// at the local tip. Symlinks, submodules and names CheckPath refuses are
// left out.
func (g *Git) List(dir string) ([]string, error) {
	if err := CheckPath(dir); err != nil {
		return nil, err
	}
	out, err := g.git(context.Background(), "ls-tree", "-z", tipRef, "--", dir+"/")
	if err != nil {
		return nil, err
	}
	var names []string
	for entry := range strings.SplitSeq(out, "\x00") {
		meta, full, _ := strings.Cut(entry, "\t")
		mode, _, _ := strings.Cut(meta, " ")
		name, ok := strings.CutPrefix(full, dir+"/")
		if ok && (mode == "100644" || mode == "100755" || mode == "040000") && CheckPath(full) == nil {
			names = append(names, name)
		}
	}
	if len(names) > maxEntries {
		return nil, fmt.Errorf("list hub directory %s: more than %d entries: %w", dir, maxEntries, ErrTooLarge)
	}
	slices.Sort(names)
	return names, nil
}

// Names returns the name of every entry in dir at the local tip, whatever
// its mode: unlike List, symlinks and submodules too. Names CheckPath
// refuses are left out. commit counts the same names when it refuses a
// message whose seq is taken.
func (g *Git) Names(dir string) ([]string, error) { return g.names(context.Background(), tipRef, dir) }

func (g *Git) names(ctx context.Context, rev, dir string) ([]string, error) {
	if err := CheckPath(dir); err != nil {
		return nil, err
	}
	out, err := g.git(ctx, "ls-tree", "-z", "--name-only", rev, "--", dir+"/")
	var names []string
	for full := range strings.SplitSeq(out, "\x00") {
		if n, ok := strings.CutPrefix(full, dir+"/"); ok && n != "" && CheckPath(full) == nil {
			names = append(names, n)
		}
	}
	if err == nil && len(names) > maxEntries {
		err = fmt.Errorf("list hub directory %s: more than %d entries: %w", dir, maxEntries, ErrTooLarge)
	}
	if err != nil {
		return nil, err
	}
	return names, nil
}

// ListDirs returns the directories in dir at the local tip whose names keep
// accepts, as full paths CheckPath accepts. Unlike List, dir may hold any
// amount of other names: git's listing is read as it comes, and only what
// keep accepts is held, at most maxOutput bytes and maxEntries names.
func (g *Git) ListDirs(dir string, keep func(name string) bool) ([]string, error) {
	if err := CheckPath(dir); err != nil {
		return nil, err
	}
	stdout := &capped{max: maxOutput, keep: func(p string) bool {
		name, ok := strings.CutPrefix(p, dir+"/")
		return ok && keep(name) && CheckPath(p) == nil
	}}
	out, err := g.gitTo(context.Background(), g.repo, nil, nil, stdout, "ls-tree", "-d", "-z", "--name-only", tipRef, "--", dir+"/")
	dirs := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	if out == "" {
		dirs = nil
	}
	if err == nil && len(dirs) > maxEntries {
		err = fmt.Errorf("list hub directory %s: more than %d entries: %w", dir, maxEntries, ErrTooLarge)
	}
	if err != nil {
		return nil, err
	}
	return dirs, nil
}

// Trees returns, for each of paths at the local tip, the size of its tree
// object, or -1 if it is no directory. It makes one cat-file --batch-check
// call, whose output is a few bytes per path, whatever the trees hold.
// Paths CheckPath refuses are -1.
func (g *Git) Trees(paths []string) ([]int, error) { return g.treesAt(tipRef, paths) }

func (g *Git) treesAt(rev string, paths []string) ([]int, error) {
	sizes, valid := make([]int, len(paths)), []int{}
	var in bytes.Buffer
	for i, p := range paths {
		if sizes[i] = -1; CheckPath(p) == nil {
			valid = append(valid, i)
			in.WriteString(rev + ":" + p + "\n")
		}
	}
	if len(valid) == 0 {
		return sizes, nil
	}
	out, err := g.gitIn(context.Background(), g.repo, in.Bytes(), nil, "cat-file", "--batch-check=%(objecttype) %(objectsize)")
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if err == nil && len(lines) != len(valid) {
		err = errors.New("check hub directories: unexpected cat-file output")
	}
	if err != nil {
		return nil, err
	}
	for j, i := range valid {
		if kind, size, _ := strings.Cut(lines[j], " "); kind == "tree" {
			sizes[i], _ = strconv.Atoi(size)
		}
	}
	return sizes, nil
}

// Subdirs returns the directories in each of dirs at the local tip, as full
// paths CheckPath accepts, never reading below them: Folders, keeping
// directories whose names keep accepts.
func (g *Git) Subdirs(dirs []string, keep func(name string) bool) (subs, tooLarge []string, err error) {
	return g.SubdirsCounted(dirs, keep, nil)
}

// SubdirsCounted is Subdirs where only the directories counts accepts (nil:
// all) count toward a folder's cap of maxEntries.
func (g *Git) SubdirsCounted(dirs []string, keep, counts func(name string) bool) (subs, tooLarge []string, err error) {
	var c func(Entry) bool
	if counts != nil {
		c = func(e Entry) bool { return counts(e.Name) }
	}
	found, tooLarge, err := g.folders(dirs, func(e Entry) bool { return e.Dir() && keep(e.Name) }, c)
	for _, d := range dirs {
		for _, e := range found[d] {
			subs = append(subs, d+"/"+e.Name)
		}
	}
	return subs, tooLarge, err
}

// Entry is a name in a hub folder as its tree lists it.
type Entry struct {
	Name string
	Mode string // as a tree writes it: 100644, 100755, 40000, 120000, 160000
	OID  string // hex
}

// Regular reports whether e is a regular file, Dir whether a directory.
func (e Entry) Regular() bool { return e.Mode == "100644" || e.Mode == "100755" }
func (e Entry) Dir() bool     { return e.Mode == "40000" }

// Folders returns the entries of each of dirs at the local tip that keep
// accepts and whose paths CheckPath accepts, in tree order, never reading
// below them; a dir that is no directory has none. Each of dirs is read on
// its own budget: one whose tree is over maxOutput bytes, or has more than
// maxEntries entries keep accepts, is in tooLarge instead, and the rest goes
// on. Other names cost only the parsing. Its git calls: Trees, then cat-file
// --batch reads of at most maxOutput bytes each, one for a hub of ordinary
// size, however many dirs there are.
func (g *Git) Folders(dirs []string, keep func(Entry) bool) (found map[string][]Entry, tooLarge []string, err error) {
	return g.folders(dirs, keep, nil)
}

// folders is Folders where only the entries counts accepts (nil: all kept)
// count toward maxEntries.
func (g *Git) folders(dirs []string, keep, counts func(Entry) bool) (found map[string][]Entry, tooLarge []string, err error) {
	return g.foldersAt(tipRef, dirs, keep, counts)
}

// foldersAt is folders at commit rev.
func (g *Git) foldersAt(rev string, dirs []string, keep, counts func(Entry) bool) (found map[string][]Entry, tooLarge []string, err error) {
	sizes, err := g.treesAt(rev, dirs)
	if err != nil {
		return nil, nil, err
	}
	found = map[string][]Entry{}
	const header = 128 // a cat-file --batch header line, with room to spare
	var chunk []string
	used, seen := 0, map[string]bool{}
	read := func() error {
		large, err := g.readTrees(rev, chunk, keep, counts, found)
		tooLarge, chunk, used = append(tooLarge, large...), nil, 0
		return err
	}
	for i, d := range dirs {
		switch {
		case sizes[i] < 0 || seen[d]:
		case sizes[i]+header > maxOutput:
			tooLarge, seen[d] = append(tooLarge, d), true
		default:
			if used+sizes[i]+header > maxOutput {
				if err := read(); err != nil {
					return nil, nil, err
				}
			}
			chunk, used, seen[d] = append(chunk, d), used+sizes[i]+header, true
		}
	}
	if err := read(); err != nil {
		return nil, nil, err
	}
	return found, tooLarge, nil
}

// readTrees reads the trees at dirs with one cat-file --batch into found;
// a tree with more than maxEntries entries keep (and counts, if set)
// accepts is in tooLarge instead.
func (g *Git) readTrees(rev string, dirs []string, keep, counts func(Entry) bool, found map[string][]Entry) (tooLarge []string, err error) {
	if len(dirs) == 0 {
		return nil, nil
	}
	var batch bytes.Buffer
	for _, d := range dirs {
		batch.WriteString(rev + ":" + d + "\n")
	}
	raw, err := g.gitIn(context.Background(), g.repo, batch.Bytes(), nil, "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	for _, p := range dirs {
		header, rest, _ := strings.Cut(raw, "\n")
		f := strings.Fields(header) // <oid> tree <size>
		size, serr := -1, error(nil)
		if len(f) == 3 {
			size, serr = strconv.Atoi(f[2])
		}
		if len(f) != 3 || f[1] != "tree" || serr != nil || size < 0 || size >= len(rest) {
			return nil, fmt.Errorf("list hub directory %s: unexpected cat-file output", p)
		}
		tree, ents, oidLen, n := rest[:size], []Entry{}, len(f[0])/2, 0
		for tree != "" {
			meta, after, ok := strings.Cut(tree, "\x00") // <mode> <name>\0<binary oid>
			mode, name, _ := strings.Cut(meta, " ")
			if !ok || len(after) < oidLen {
				return nil, fmt.Errorf("list hub directory %s: malformed tree", p)
			}
			e := Entry{Name: name, Mode: mode, OID: hex.EncodeToString([]byte(after[:oidLen]))}
			if tree = after[oidLen:]; keep(e) && CheckPath(p+"/"+name) == nil {
				ents = append(ents, e)
				if counts == nil || counts(e) {
					n++
				}
			}
		}
		if n > maxEntries {
			tooLarge = append(tooLarge, p)
		} else {
			found[p] = ents
		}
		raw = rest[size+1:]
	}
	return tooLarge, nil
}

// File is what Read returns for one path: its bytes, or an error wrapping
// fs.ErrNotExist, ErrNotRegular or ErrTooLarge. Size is the file's size in
// bytes, also for one too large to read, and Sum the hex SHA-256 of its
// bytes for any file of at most MaxFileSize, also one too large to keep.
type File struct {
	Data []byte
	Size int
	Sum  string
	Err  error
}

// Blobs reads the blobs oids with one cat-file --batch-check and cat-file
// --batch reads of at most maxOutput bytes each: one for a few MiB, however
// many there are. One over max bytes comes back with ErrTooLarge and no
// bytes, but its Sum if it is at most MaxFileSize; one that is missing, or
// no blob, is fs.ErrNotExist.
func (g *Git) Blobs(oids []string, max int) (map[string]File, error) {
	out := make(map[string]File, len(oids))
	err := g.EachBlob(oids, MaxFileSize, func(oid string, f File) {
		if f.Data != nil {
			sum := sha256.Sum256(f.Data)
			f.Data, f.Sum = bytes.Clone(f.Data), hex.EncodeToString(sum[:])
		}
		if f.Size > max {
			f.Data, f.Err = nil, tooLarge(max)
		}
		out[oid] = f
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func tooLarge(max int) error { return fmt.Errorf("larger than %d bytes: %w", max, ErrTooLarge) }

// EachBlob calls each with every blob of oids once, as Blobs reads them,
// but with no Sum, and one over max bytes not read at all: Data is good
// only during the call, so it holds at most maxOutput bytes of them,
// however many there are. They are read in the order given: the history's
// is several times faster than any other, since git, which packs files of
// like content as changes to one another, then unpacks each only once.
func (g *Git) EachBlob(oids []string, max int, each func(oid string, f File)) error {
	seen := make(map[string]bool, len(oids))
	oids = slices.DeleteFunc(slices.Clone(oids), func(oid string) bool {
		again := seen[oid]
		seen[oid] = true
		return again
	})
	if len(oids) == 0 {
		return nil
	}
	ctx := context.Background()
	check, err := g.gitIn(ctx, g.repo, []byte(strings.Join(oids, "\n")+"\n"), nil, "cat-file", "--batch-check=%(objecttype) %(objectsize)")
	lines := strings.Split(strings.TrimSuffix(check, "\n"), "\n")
	if err == nil && len(lines) != len(oids) {
		err = errors.New("read hub files: unexpected cat-file output")
	}
	if err != nil {
		return err
	}
	var chunk []string
	sizes, used := map[string]int{}, 0
	read := func() error {
		if len(chunk) == 0 {
			return nil
		}
		stdout := &capped{max: maxOutput}
		if _, err := g.gitTo(ctx, g.repo, []byte(strings.Join(chunk, "\n")+"\n"), nil, stdout, "cat-file", "--batch"); err != nil {
			return err
		}
		raw := stdout.buf.Bytes()
		for _, oid := range chunk {
			header, rest, _ := bytes.Cut(raw, []byte("\n"))
			size := sizes[oid]
			if string(header) != oid+" blob "+strconv.Itoa(size) || len(rest) <= size {
				return errors.New("read hub files: unexpected cat-file output")
			}
			each(oid, File{Data: rest[:size:size], Size: size})
			raw = rest[size+1:]
		}
		chunk, used = nil, 0
		clear(sizes)
		return nil
	}
	for i, oid := range oids {
		kind, n, _ := strings.Cut(lines[i], " ")
		size, serr := strconv.Atoi(n)
		switch {
		case kind != "blob" || serr != nil:
			each(oid, File{Err: fs.ErrNotExist})
		case size > max:
			each(oid, File{Size: size, Err: tooLarge(max)})
		default:
			if used+size+128 > maxOutput {
				if err := read(); err != nil {
					return err
				}
			}
			chunk, sizes[oid], used = append(chunk, oid), size, used+size+128
		}
	}
	return read()
}

// ReadDir reads the files below dir at the local tip that keep accepts, by
// their paths relative to dir, and returns what Read would for each, by
// full path, at most max bytes each. It goes down only into the folders
// keep accepts (isDir set), one level at a time, each level with one git
// ls-tree whose output is read as it comes, holding only what keep
// accepts, and reads every file with one Blobs: a few git calls, however
// many files there are. Other names cost only the reading: no number of
// them reaches a cap. A path keep accepts that isn't a regular file is
// ErrNotRegular. More than maxEntries of what keep accepts is an error
// wrapping ErrTooLarge.
func (g *Git) ReadDir(dir string, keep func(rel string, isDir bool) bool, max int) (map[string]File, error) {
	if err := CheckPath(dir); err != nil {
		return nil, err
	}
	files, byOID, kept := map[string]File{}, map[string][]string{}, 0
	for level := []string{dir}; len(level) > 0; {
		var next []string
		err := g.listLevel(level, func(full string, e Entry) bool {
			rel := strings.TrimPrefix(full, dir+"/")
			switch {
			case e.Dir() && keep(rel, true):
				next = append(next, full)
			case !keep(rel, false):
				return false
			case e.Regular():
				byOID[e.OID] = append(byOID[e.OID], full)
			default:
				files[full] = File{Err: fmt.Errorf("read hub file %s: %w", full, ErrNotRegular)}
			}
			kept++
			return true
		})
		if err == nil && kept > maxEntries {
			err = fmt.Errorf("list hub directory %s: more than %d entries: %w", dir, maxEntries, ErrTooLarge)
		}
		if err != nil {
			return nil, err
		}
		level = next
	}
	blobs, err := g.Blobs(slices.Collect(maps.Keys(byOID)), max)
	if err != nil {
		return nil, err
	}
	for oid, paths := range byOID {
		for _, p := range paths {
			if f := blobs[oid]; f.Err != nil {
				files[p] = File{Size: f.Size, Sum: f.Sum, Err: fmt.Errorf("read hub file %s: %w", p, f.Err)}
			} else {
				files[p] = f
			}
		}
	}
	return files, nil
}

// listLevel lists the entries right in dirs at the local tip with git
// ls-tree, a few dirs per call, and calls keep on each whose path CheckPath
// accepts, as git's output comes: only what keep accepts is held, at most
// maxOutput bytes of it.
func (g *Git) listLevel(dirs []string, keep func(full string, e Entry) bool) error {
	for len(dirs) > 0 {
		args, size := []string{"ls-tree", "-z", tipRef, "--"}, 0
		for len(dirs) > 0 && (size == 0 || size+len(dirs[0]) < 8<<10) { // well under Windows' command line
			args, size, dirs = append(args, dirs[0]+"/"), size+len(dirs[0])+2, dirs[1:]
		}
		parents := map[string]bool{}
		for _, d := range args[4:] {
			parents[strings.TrimSuffix(d, "/")] = true
		}
		stdout := &capped{max: maxOutput, keep: func(rec string) bool {
			meta, full, _ := strings.Cut(rec, "\t") // <mode> <type> <oid>\t<path>
			f := strings.Fields(meta)
			if len(f) != 3 || !parents[path.Dir(full)] || CheckPath(full) != nil {
				return false
			}
			return keep(full, Entry{Name: path.Base(full), Mode: strings.TrimPrefix(f[0], "0"), OID: f[2]})
		}}
		if _, err := g.gitTo(context.Background(), g.repo, nil, []string{"GIT_LITERAL_PATHSPECS=1"}, stdout, args...); err != nil {
			return err
		}
	}
	return nil
}

// FirstAdded returns those of paths the local tip has, in the order its
// history added them, oldest first. The order is safe because fetch adopts
// only linear, append-only history: no later push can put a file before one
// already there.
func (g *Git) FirstAdded(paths ...string) ([]string, error) {
	for _, p := range paths {
		if err := CheckPath(p); err != nil {
			return nil, err
		}
	}
	out, err := g.git(context.Background(), append([]string{"log", "--reverse", "--topo-order", "--diff-filter=A", "--no-renames", "--name-only", "-z", "--format=", tipRef, "--"}, paths...)...)
	var order []string
	for p := range strings.SplitSeq(out, "\x00") {
		if p = strings.Trim(p, "\n"); slices.Contains(paths, p) && !slices.Contains(order, p) {
			order = append(order, p)
		}
	}
	return order, err
}

// AddedOrder returns the paths below dir that keep accepts, in the order
// the local tip's history added them, oldest first: FirstAdded for any
// number of paths, with one git call whose output is read as it comes,
// holding only the paths keep accepts.
func (g *Git) AddedOrder(dir string, keep func(path string) bool) ([]string, error) {
	if err := CheckPath(dir); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	stdout := &capped{max: maxOutput, keep: func(rec string) bool {
		p := strings.Trim(rec, "\n")
		if seen[p] || !keep(p) {
			return false
		}
		seen[p] = true
		return true
	}}
	out, err := g.gitTo(context.Background(), g.repo, nil, []string{"GIT_LITERAL_PATHSPECS=1"}, stdout,
		"log", "--reverse", "--topo-order", "--diff-filter=A", "--no-renames", "--name-only", "-z", "--format=", tipRef, "--", dir+"/")
	if err != nil {
		return nil, err
	}
	var order []string
	for p := range strings.SplitSeq(out, "\x00") {
		if p = strings.Trim(p, "\n"); p != "" {
			order = append(order, p)
		}
	}
	return order, nil
}

// Addition is a file a commit of the hub's history added: its path, git
// mode ("100644" for a regular file) and object id, as that commit has them.
type Addition struct{ Path, Mode, OID string }

// Tip is the commit the local tip is at, in full, "" before the first.
func (g *Git) Tip() (string, error) { return g.tip(context.Background()) }

// Descends reports whether commit tip has commit old in its history: false
// if either is not in this repo.
func (g *Git) Descends(old, tip string) bool {
	_, err := g.git(context.Background(), "merge-base", "--is-ancestor", old, tip)
	return err == nil
}

// AddedIn calls each, for each commit after from ("" for the history's
// start) up to tip, oldest first, with the files below dir it added whose
// paths keep accepts, sorted by path, if any. Like FirstAdded's, the order
// is one no later push can change, nor a person's own git config
// (eachChange). It holds one commit's accepted files at a time.
func (g *Git) AddedIn(from, tip, dir string, keep func(path string) bool, each func([]Addition)) error {
	if err := CheckPath(dir); err != nil {
		return err
	}
	var in []Addition // the commit's so far
	at := ""
	flush := func() {
		if len(in) > 0 {
			slices.SortFunc(in, func(a, b Addition) int { return strings.Compare(a.Path, b.Path) })
			each(in)
			in = nil
		}
	}
	err := g.eachChange(context.Background(), from, tip, "A", dir, func(commit string, f Addition) {
		if commit != at {
			flush()
			at = commit
		}
		if keep(f.Path) {
			in = append(in, f)
		}
	})
	if err == nil {
		flush()
	}
	return err
}

// Head is the local tip, abbreviated.
func (g *Git) Head(ctx context.Context) (string, error) {
	out, err := g.git(ctx, "rev-parse", "--short=12", tipRef)
	return strings.TrimSpace(out), err
}

// Remote is the commit the hub's main is at on the remote now, "" if it
// has none: a cheap look whether a Sync would bring anything. It takes no
// lock and writes nothing.
func (g *Git) Remote(ctx context.Context) (string, error) {
	out, err := g.git(ctx, slices.Concat([]string{"ls-remote"}, g.pack("upload"), []string{g.cfg.URL, "refs/heads/" + branch})...)
	tip, _, _ := strings.Cut(out, "\t")
	return strings.TrimSpace(tip), err
}

// Added counts the files the local tip has gained since commit from.
func (g *Git) Added(ctx context.Context, from string) (int, error) {
	out, err := g.git(ctx, "diff-tree", "-r", "-z", "--name-only", "--no-renames", "--diff-filter=A", from, tipRef)
	return strings.Count(out, "\x00"), err
}

// LastSync is when the hub was last fetched, or else joined.
func (g *Git) LastSync() time.Time {
	if st, err := os.Stat(filepath.Join(g.repo, "FETCH_HEAD")); err == nil {
		return st.ModTime().UTC().Truncate(time.Second)
	}
	return g.cfg.Joined
}

// tip is the local tip, "" before the first commit.
func (g *Git) tip(ctx context.Context) (string, error) {
	out, err := g.git(ctx, "for-each-ref", "--format=%(objectname)", tipRef)
	return strings.TrimSpace(out), err
}

// lock takes rapt's lock on the repo. While rapt holds it, no other rapt git
// command runs on the repo, and auto gc never runs detached, so a git lock
// file in the repo is stale, left by a killed git: lock removes them.
func (g *Git) lock(ctx context.Context) (unlock func(), err error) {
	f, err := os.OpenFile(filepath.Join(g.repo, "rapt.flock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("lock hub repo: %w", err)
	}
	for {
		err = safefs.Lock(f, safefs.LockEx|safefs.LockNB)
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
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("lock hub repo: %w", err)
	}
	stale, _ := filepath.Glob(filepath.Join(g.repo, "*.lock"))
	filepath.WalkDir(filepath.Join(g.repo, "refs"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".lock") {
			stale = append(stale, p)
		}
		return nil
	})
	for _, p := range stale {
		os.Remove(p)
	}
	return func() { f.Close() }, nil
}

func (g *Git) git(ctx context.Context, args ...string) (string, error) {
	return g.gitIn(ctx, g.repo, nil, nil, args...)
}

// gitIn runs git on the repo at dir, with stdin and extra environment, and
// returns stdout. Errors carry git's messages, redacted and without control
// characters, but never the arguments, which may hold the URL.
func (g *Git) gitIn(ctx context.Context, dir string, stdin []byte, extra []string, args ...string) (string, error) {
	return g.gitTo(ctx, dir, stdin, extra, &capped{max: maxOutput}, args...)
}

// gitCalls counts the git commands run, for GitCalls.
var gitCalls atomic.Int64

// GitCalls is how many git commands this process has run, so tests can
// check that a listing's git calls don't grow with what is on the hub.
func GitCalls() int64 { return gitCalls.Load() }

// gitTo is gitIn with stdout written to stdout.
func (g *Git) gitTo(ctx context.Context, dir string, stdin []byte, extra []string, stdout *capped, args ...string) (string, error) {
	gitCalls.Add(1)
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append(slices.Clone(gitConfig), args...)...)
	cmd.Stdin = bytes.NewReader(stdin)
	h := g.opts.Handle
	cmd.Env = append(slices.DeleteFunc(slices.Clone(g.opts.Env), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.ContainsFunc(repoEnv, func(n string) bool { return envvar.Host.Same(k, n) }) // git_dir is GIT_DIR on Windows
	}), append([]string{"GIT_DIR=" + dir, "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=" + h, "GIT_AUTHOR_EMAIL=" + h + "@users.rapt.invalid",
		"GIT_COMMITTER_NAME=" + h, "GIT_COMMITTER_EMAIL=" + h + "@users.rapt.invalid"}, extra...)...)
	stderr := &capped{max: 64 << 10, drop: true}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// SIGTERM lets git remove its lock files; it is killed after 5 seconds
	// if it hangs. On Windows git, and the ssh or git-remote-https it
	// starts, are in a job, ended after those 5 seconds.
	tree, err := proctree.Start(cmd, proctree.Options{Grace: 5 * time.Second})
	if err == nil {
		err = cmd.Wait()
		tree.Close()
	}
	if stdout.over {
		return "", fmt.Errorf("git %s: output larger than %d bytes: %w", args[0], maxOutput, ErrTooLarge)
	} else if err == nil {
		return stdout.String(), nil
	}
	if ctx.Err() != nil {
		err = fmt.Errorf("%w (%w)", ctx.Err(), err)
	}
	var msg []string
	for line := range strings.Lines(stderr.String() + stdout.String()) {
		if line = strings.TrimSpace(strings.Map(dropControl, line)); line != "" && !strings.HasPrefix(line, "hint:") {
			msg = append(msg, line)
		}
	}
	if len(msg) == 0 {
		return stdout.String(), fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.String(), fmt.Errorf("git %s: %w: %s", args[0], err, Redact(strings.Join(msg, "; ")))
}

// capped keeps the first max bytes written to it. A longer Write fails,
// which stops git, unless drop is set: then the rest is dropped. The buffer
// is a field, not embedded, so io.Copy can't bypass Write with ReadFrom.
type capped struct {
	buf        bytes.Buffer
	max        int
	drop, over bool
	keep       func(string) bool // if set, only the records it keeps are held, each ended by sep
	sep        byte              // what ends a record: NUL, unless set
	part       []byte            // keep's record being read
	skip       bool              // the record being read is over max: dropped
}

func (c *capped) Write(p []byte) (int, error) {
	n := len(p)
	for c.keep != nil {
		rec, rest, done := bytes.Cut(p, []byte{c.sep})
		if !c.skip && len(c.part)+len(rec) > c.max {
			c.skip, c.part = true, c.part[:0]
		}
		if !c.skip {
			c.part = append(c.part, rec...)
		}
		if !done {
			return n, nil
		}
		if !c.skip && c.keep(string(c.part)) {
			if c.buf.Len()+len(c.part)+1 > c.max {
				c.over = true
				return 0, errors.New("output too large")
			}
			c.buf.Write(append(c.part, c.sep))
		}
		c.part, c.skip, p = c.part[:0], false, rest
	}
	if room := c.max - c.buf.Len(); n > room {
		c.over = true
		if !c.drop {
			return 0, errors.New("output too large")
		}
		p = p[:room]
	}
	c.buf.Write(p)
	return n, nil
}

func (c *capped) String() string { return c.buf.String() }

// pathList shows the NUL-separated paths from git -z output, for an error:
// each quoted, as anyone who can push to the hub names them, so a line end,
// an escape or a format character in one shows escaped; at most 300 bytes.
func pathList(z string) string {
	var q []string
	for _, p := range strings.Split(strings.TrimSuffix(z, "\x00"), "\x00") {
		q = append(q, strconv.Quote(p))
	}
	return fmt.Sprintf("%.300s", strings.Join(q, ", "))
}

// exitCode is git's exit status in err, or -1 for none (err nil, or git
// didn't exit).
func exitCode(err error) int {
	var e *exec.ExitError
	if errors.As(err, &e) {
		return e.ExitCode()
	}
	return -1
}

// localPack runs git on a local hub's repo. There git runs the hub's
// receive-pack (a push) or upload-pack (a fetch, ls-remote) as the user,
// reading the hub repo's config, which any member who can push there can
// write. So nothing it names runs: no hooks, no auto gc, no command for an
// alternate's refs (true: none), no file system monitor, and no update of
// a checked-out work tree.
const localPack = "git -c core.hooksPath=/dev/null -c receive.autogc=false" +
	" -c core.alternateRefsCommand=true -c core.fsmonitor=false -c receive.denyCurrentBranch=refuse "

// pack is the flag that runs the hub's side, op-pack (receive or upload),
// with localPack's settings, for a local hub; none for another.
func (g *Git) pack(op string) []string {
	if isLocal(g.cfg.URL) || strings.HasPrefix(g.cfg.URL, "file://") {
		return []string{"--" + op + "-pack=" + localPack + op + "-pack"}
	}
	return nil
}

// isLocal distinguishes filesystem paths from scheme URLs and scp's host:path.
// A Windows drive also has a colon before its first slash.
func isLocal(u string) bool {
	if filepath.VolumeName(u) != "" && filepath.IsAbs(u) {
		return true
	}
	colon, slash := strings.IndexByte(u, ':'), strings.IndexByte(u, '/')
	return !strings.Contains(u, "://") && (colon < 0 || slash >= 0 && slash < colon)
}

// hasCredential reports whether a scheme://user@host URL carries a secret:
// a password in any scheme, or any user part at all in http(s), where it
// may be a token. ssh://git@host is fine.
func hasCredential(u string) bool {
	scheme, rest, ok := strings.Cut(u, "://")
	authority, _, _ := strings.Cut(rest, "/")
	at := strings.LastIndexByte(authority, '@')
	return ok && at >= 0 && (strings.Contains(authority[:at], ":") || strings.HasPrefix(strings.ToLower(scheme), "http"))
}

// defaultName is the repo's name: "team" for git@example.com:org/team.git.
func defaultName(u string) string {
	u = strings.TrimSuffix(strings.TrimRight(filepath.ToSlash(u), "/"), ".git")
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
