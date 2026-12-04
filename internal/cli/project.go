package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/registry"
	"github.com/kubilaygulacdi/rapt/internal/responder"
)

func registerProjectCmd() *command {
	var slug string
	var desc, allow, owners, origin optional
	return &command{
		name:  "project",
		short: "Register the git repo you are in as a project on the hub",
		long: `Register the git repo you are in as a project: publish its project card to
the hub, and map the project to this repo in projects.json in the config
directory, which is never published. A teammate who joined the hub can
register a project before an admin approved them: the admin approves them
first, then the project.

A new project's card is pending until an admin approves it with 'rapt project
approve'. Run again in the repo to change the card: as an owner, your new
version needs no approval. Flags you leave out keep the values of the last
card in use (or of your pending claim); a project with versions on the hub
but no card in use needs --owners and --allow. The remote is read from the
repo's origin and published for display only, without any user or token;
with --expect-origin, only if it is that one, as a person was shown it.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&slug, "slug", "", "the project's slug; defaults to the repo directory's name")
			fs.Var(&desc, "description", "one line saying what the project is")
			fs.Var(&allow, "allow", "who may ask it: team, or handles as h1,h2")
			fs.Var(&owners, "owners", "the owners' handles, as h1,h2; you by default")
			fs.Var(&origin, "expect-origin", "register only if the card publishes this origin, as a person was shown it (\"\" for none)")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			if env.Getwd == nil {
				return errors.New("no working directory")
			}
			wd, err := env.Getwd()
			if err == nil && !filepath.IsAbs(wd) {
				err = fmt.Errorf("%q is not absolute", wd)
			}
			if err != nil {
				return fmt.Errorf("find the working directory: %w", err)
			}
			top, err := repoTop(ctx, env, wd)
			if err != nil || !filepath.IsAbs(top) {
				return fmt.Errorf("%s is not in a git work tree: run 'rapt register project' inside the project's repo", wd)
			}
			if slug == "" {
				slug = filepath.Base(top)
			}
			if !message.ValidSlug(slug) {
				return usageError{fmt.Sprintf("invalid project slug %.50q: use 2-39 characters from a-z, 0-9 and -, starting with a letter, without a trailing or doubled - (see --slug)", slug)}
			}
			o, id, err := hubOpts(env)
			if err != nil {
				return err
			}
			_, r, err := loadTeam(ctx, env)
			if err != nil {
				return err
			}
			p, err := r.Project(slug)
			if err != nil {
				return err
			}
			// Flags left out keep the baseline, the last card the walk
			// accepted (never a stopped version, whose fields anyone may have
			// written), or your own pending claim above it.
			base := p.Baseline()
			for _, v := range append(p.Pending(), p.Waiting()...) {
				if v.Author == id.Handle && v.Key == id.PublicKey() && (base == nil || v.N > base.N) {
					base = v
				}
			}
			c := registry.ProjectCard{Slug: slug, Owners: []string{id.Handle}}
			if base != nil {
				c = base.Card
			} else if len(p.Versions) > 0 && !(owners.set && allow.set) {
				return usageError{fmt.Sprintf("%s has versions on the hub but no card in use to start from: pass --owners and --allow", slug)}
			}
			if desc.set {
				c.Description = strings.TrimSpace(desc.s)
			}
			if owners.set {
				c.Owners, err = handleList("owners", owners.s)
			}
			if allow.set && allow.s == "team" {
				c.Allow = nil
			} else if allow.set && err == nil {
				c.Allow, err = handleList("allow", allow.s)
			}
			if err != nil {
				return err
			}
			k, member, err := r.Member(id.Handle)
			if err != nil {
				return err
			}
			member = member && k == id.PublicKey()
			remote, _ := repoGit(ctx, env, top, "remote", "get-url", "origin")
			c.Remote = normalizeRemote(strings.TrimSpace(remote))
			if origin.set && c.Remote != origin.s {
				return errors.New("the repo's origin URL changed since it was shown: nothing was registered")
			}
			path, err := r.ProposeProject(ctx, id, c, time.Now().UTC().Truncate(time.Second))
			if err != nil {
				return err
			}
			card := fmt.Sprintf("owners %s, allow %s", strings.Join(c.Owners, ","), c.Allow)
			switch {
			case path == "":
				fmt.Fprintf(env.Stdout, "The card of %s on the hub already says this; nothing was published.\n", slug)
			case p.Current == nil && !member:
				fmt.Fprintf(env.Stdout, "Proposed %s (%s). An admin approves you first, with 'rapt team approve %s',\nthen it, with 'rapt project approve %s'; give them your fingerprint, %s.\n", path, card, id.Handle, slug, id.PublicKey().Fingerprint())
			case p.Current == nil:
				fmt.Fprintf(env.Stdout, "Proposed %s (%s). It is pending until an admin approves it with\n'rapt project approve %s'; give them your fingerprint, %s.\n", path, card, slug, id.PublicKey().Fingerprint())
			default:
				fmt.Fprintf(env.Stdout, "Published %s (%s); it is valid now, since you own the project.\n", path, card)
			}
			return saveMapping(ctx, env, o.Paths, slug, top)
		},
	}
}

// saveMapping maps slug to the repo at top, with its default branch: the
// one origin's HEAD names, else the branch checked out.
func saveMapping(ctx context.Context, env Env, p config.Paths, slug, top string) error {
	branch, err := repoGit(ctx, env, top, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	if b, ok := strings.CutPrefix(branch, "origin/"); err == nil && ok {
		branch = b
	} else {
		branch, _ = repoGit(ctx, env, top, "symbolic-ref", "--quiet", "--short", "HEAD")
	}
	if err := responder.SaveProject(p, slug, responder.LocalProject{Path: top, Branch: branch}); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Mapped %s to %s (branch %q) in %s; this file stays on this machine.\n", slug, top, branch, responder.ProjectsFile(p))
	if env.Environ != nil {
		if _, err := responder.BranchTip(ctx, top, branch, env.Environ()); err != nil {
			fmt.Fprintf(env.Stderr, "rapt register project: warning: 'rapt reply --agent' answers only from a local branch's tip, and %v\n", err)
		}
	}
	return nil
}

func projectCmd() *command {
	c := &command{name: "project", short: "See the hub's projects and approve new ones"}
	c.add(projectApproveCmd(), projectListCmd())
	return c
}

func projectApproveCmd() *command {
	var fp string
	var version int
	return &command{
		name:  "approve",
		args:  "<slug>",
		short: "Approve a pending project card (admins only)",
		long: `Approve a pending version of a project's card: a claim to a project that has
no valid card yet. Pick it with --fingerprint, the key fingerprint of the
member who wrote it, which they gave you by a channel you already trust, or
--version; with one pending version, typing its author's fingerprint (at
least the last 16 characters) on a terminal also works. Once a project has a
valid card, its owners change it without approval.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&fp, "fingerprint", "", "the author's key fingerprint, SHA256:..., as they gave it to you")
			fs.IntVar(&version, "version", 0, "the pending version to approve")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 1 {
				return usageError{"want one argument, the project's <slug>"}
			}
			_, id, err := hubOpts(env)
			if err != nil {
				return err
			}
			g, r, err := loadTeam(ctx, env)
			if err != nil {
				return err
			}
			if !r.IsAdmin(id.Handle) {
				return errors.New("only an admin of this hub can approve project cards")
			}
			p, err := r.Project(args[0])
			if err != nil {
				return err
			}
			pending := p.Pending()
			if w := p.Waiting(); len(pending) == 0 && len(w) > 0 {
				by := w[len(w)-1].Author
				return fmt.Errorf("%s's claim to %s waits for you to approve %s first, with 'rapt team approve %s'", by, p.Slug, by, by)
			}
			if len(pending) == 0 {
				return fmt.Errorf("%.50q has no project card version pending (see 'rapt project list')", args[0])
			}
			fmt.Fprintf(env.Stdout, "Pending card versions of %s:\n", p.Slug)
			tw := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
			var match []*registry.ProjectVersion
			for _, c := range pending {
				fmt.Fprintf(tw, "  v%d\tby %s\towners %s\tallow %s\t%q\n", c.N, c.Author, strings.Join(c.Card.Owners, ","), c.Card.Allow, c.Card.Description) // no fingerprint: the admin has it from the author alone
				if (version == 0 || c.N == version) && (fp == "" || c.Key.Fingerprint() == fp) {
					match = append(match, c)
				}
			}
			tw.Flush()
			printChanges(env.Stdout, p.Baseline(), pending)
			switch {
			case version == 0 && len(match) > 1:
				return usageError{"several versions are pending: pick one with --version, or --fingerprint if their authors differ"}
			case len(match) == 0:
				return errors.New("no pending version matches --version and --fingerprint; nothing was stored")
			}
			v := match[0]
			after, err := r.ProjectIfApproved(p.Slug, v.N)
			if err != nil {
				return err
			}
			if c := after.Current; c == nil {
				fmt.Fprintf(env.Stdout, "Approving v%d puts no card in use: a version above it stops the card.\n", v.N)
			} else if c.N != v.N {
				fmt.Fprintf(env.Stdout, "Approving v%d also puts v%d in use, written by %s above it: owners %s, allow %s.\n", v.N, c.N, c.Author, strings.Join(c.Card.Owners, ","), c.Card.Allow)
				if b := p.Baseline(); b != nil {
					printChanges(env.Stdout, b, []*registry.ProjectVersion{c})
				}
			}
			if !ownKey(env, id, v.Key, fmt.Sprintf("%s v%d", p.Slug, v.N)) {
				if err := confirm(env, "fingerprint", fp, v.Key.Fingerprint(), fmt.Sprintf("%s's key (%s v%d's author)", v.Author, p.Slug, v.N), false); err != nil {
					return err
				}
			}
			files, err := r.CountersignProject(id, p, v.N)
			if err == nil {
				err = g.Add(ctx, files, fmt.Sprintf("projects: approve %s v%d", p.Slug, v.N))
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(env.Stdout, "Approved %s v%d.\n", p.Slug, v.N)
			return nil
		},
	}
}

func projectListCmd() *command {
	return &command{
		name:  "list",
		short: "List the hub's projects: approved, pending and invalid cards",
		long: `Sync the hub and list every project's card: the version in use, or the
version that stopped it until an admin approves a re-claim, and the pending
or invalid versions above it.`,
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			_, r, err := loadTeam(ctx, env)
			if err != nil {
				return err
			}
			projects, more, err := r.Projects()
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "SLUG\tSTATUS\tOWNERS\tALLOW\tDESCRIPTION\tREMOTE")
			for _, p := range projects {
				if p.Flooded {
					fmt.Fprintf(tw, "%s\tflooded: more than %d files, none read\t-\t-\t-\t-\n", p.Slug, registry.MaxPersonFiles)
				}
				for _, v := range p.Versions {
					switch {
					case v.N < p.Settled: // history
					case v.Status == registry.Invalid || v.Status == registry.Stopped:
						fmt.Fprintf(tw, "%s\t%s v%d: %s\t-\t-\t-\t-\n", p.Slug, v.Status, v.N, v.Reason)
					default:
						fmt.Fprintf(tw, "%s\t%s v%d\t%s\t%s\t%q\t%q\n", p.Slug, v.Status, v.N, strings.Join(v.Card.Owners, ","), v.Card.Allow, v.Card.Description, v.Card.Remote)
					}
				}
			}
			if more > 0 {
				fmt.Fprintf(tw, "%d more projects not shown\n", more)
			}
			return tw.Flush()
		},
	}
}

// printChanges shows what each pending version changes from b, the last
// card in use, so an admin sees a claim that widens who owns or may ask
// the project.
func printChanges(w io.Writer, b *registry.ProjectVersion, pending []*registry.ProjectVersion) {
	if b == nil {
		fmt.Fprintln(w, "No card was in use before: each is a first claim.")
		return
	}
	fmt.Fprintf(w, "Changes from v%d, the last card in use (! widens who owns or may ask it):\n", b.N)
	for _, v := range pending {
		lines, head := changes(b.Card, v.Card), fmt.Sprintf("  v%d  ", v.N)
		if len(lines) == 0 {
			lines = []string{"  no change"}
		}
		for _, l := range lines {
			fmt.Fprintf(w, "%s%s\n", head, l)
			head = strings.Repeat(" ", len(head))
		}
	}
}

// changes lists what c changes from b; a line that widens who owns or may
// ask the project starts with "!".
func changes(b, c registry.ProjectCard) []string {
	minus := func(x, y []string) []string {
		return slices.DeleteFunc(slices.Clone(x), func(h string) bool { return slices.Contains(y, h) })
	}
	names := func(hs []string) string { return cmp.Or(strings.Join(hs, ","), "none") }
	mark := map[bool]string{true: "! ", false: "  "}
	var out []string
	if add, rm := minus(c.Owners, b.Owners), minus(b.Owners, c.Owners); len(add)+len(rm) > 0 {
		out = append(out, fmt.Sprintf("%sowners: adds %s, removes %s", mark[len(add) > 0], names(add), names(rm)))
	}
	if b.Allow.String() != c.Allow.String() {
		wider := b.Allow != nil && (c.Allow == nil || len(minus(c.Allow, b.Allow)) > 0)
		out = append(out, fmt.Sprintf("%sallow: %s -> %s", mark[wider], b.Allow, c.Allow))
	}
	if b.Description != c.Description {
		out = append(out, fmt.Sprintf("  description: %q -> %q", b.Description, c.Description))
	}
	return out
}

// optional is a string flag that knows whether it was given.
type optional struct {
	s   string
	set bool
}

func (o *optional) String() string     { return o.s }
func (o *optional) Set(s string) error { o.s, o.set = s, true; return nil }

// handleList parses --name's comma-separated handles, sorted, without
// duplicates.
func handleList(name, s string) ([]string, error) {
	var hs []string
	for h := range strings.SplitSeq(s, ",") {
		if err := identity.ValidHandle(strings.TrimSpace(h)); err != nil {
			return nil, usageError{fmt.Sprintf("--%s: %v", name, err)}
		}
		hs = append(hs, strings.TrimSpace(h))
	}
	slices.Sort(hs)
	return slices.Compact(hs), nil
}

// repoGit runs git in dir, for reading it only, and returns its output,
// trimmed: with responder.Command's settings, so nothing the repo's config
// names runs (an agent working in the repo may be able to write it), and
// without the caller's GIT_ variables, which could point it at another
// repository.
func repoGit(ctx context.Context, env Env, dir string, args ...string) (string, error) {
	environ := os.Environ()
	if env.Environ != nil {
		environ = env.Environ()
	}
	out, err := responder.Command(ctx, dir, environ, args...).Output()
	return strings.TrimSpace(string(out)), err
}

// repoTop is the top of the git work tree dir is in, as a path of this OS:
// git prints C:/… even on Windows, where Go's paths are C:\….
// The top must hold dir and its .git must be the git directory git uses
// there: the repo's own config, which an agent can write, may name any
// directory as the work tree (core.worktree).
func repoTop(ctx context.Context, env Env, dir string) (string, error) {
	top, err := repoGit(ctx, env, dir, "rev-parse", "--show-toplevel")
	if err != nil || top == "" {
		return "", cmp.Or(err, errors.New("git names no work tree"))
	}
	top = filepath.Clean(filepath.FromSlash(top))
	gd, err := repoGit(ctx, env, dir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	dotgit := filepath.Join(top, ".git")
	if b, err := os.ReadFile(dotgit); err == nil { // a linked work tree's or a submodule's: gitdir: <dir>
		if d, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: "); ok {
			dotgit = filepath.FromSlash(d)
			if !filepath.IsAbs(dotgit) {
				dotgit = filepath.Join(top, dotgit)
			}
		}
	}
	if !samePlace(dotgit, filepath.FromSlash(gd)) || !below(dir, top) {
		return "", fmt.Errorf("git names %s as this repo's work tree, which is not where it runs: its config's core.worktree?", top)
	}
	return top, nil
}

// samePlace reports whether a and b are one file, through symlinks.
func samePlace(a, b string) bool {
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(sa, sb)
}

// below reports whether dir is top or below it, through symlinks.
func below(dir, top string) bool {
	d, err1 := filepath.EvalSymlinks(dir)
	t, err2 := filepath.EvalSymlinks(top)
	if err1 != nil || err2 != nil {
		return false
	}
	r, err := filepath.Rel(t, d)
	return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) && !filepath.IsAbs(r)
}

// scpRe is git's scp form, [user@]host:path. A user holding : or @, or a
// path holding @, is ambiguous: where the host starts is a guess, and what
// comes before it may be a token. A one-character host is a drive letter
// (C:/Users/…), a local path to Git for Windows, and a backslash is
// Windows' path separator: neither is a remote.
var scpRe = regexp.MustCompile(`^(?:[^@:/\\]+@)?([A-Za-z0-9.-]{2,}):([^@\\]+)$`)

// normalizeRemote is a git remote as a project card shows it: no user,
// password or token (a URL's userinfo runs to the last @ before the host;
// an ambiguous scp form gives ""), no query, no trailing / or .git. Local paths, which
// would publish where a repo is on someone's disk, and anything but
// printable ASCII give "".
func normalizeRemote(s string) string {
	if u, err := url.Parse(s); err == nil && u.Scheme != "" && u.Scheme != "file" && u.Host != "" {
		u.User, u.RawQuery, u.Fragment = nil, "", ""
		s = u.String()
	} else if m := scpRe.FindStringSubmatch(s); m != nil && !strings.Contains(s, "://") {
		s = m[1] + ":" + m[2]
	} else {
		return ""
	}
	s = strings.TrimSuffix(strings.TrimRight(s, "/"), ".git")
	if len(s) > registry.MaxRemote || strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return ""
	}
	return s
}
