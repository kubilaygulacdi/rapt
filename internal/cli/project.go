package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/kubilaygulacdi/poke/internal/config"
	"github.com/kubilaygulacdi/poke/internal/identity"
	"github.com/kubilaygulacdi/poke/internal/message"
	"github.com/kubilaygulacdi/poke/internal/registry"
	"github.com/kubilaygulacdi/poke/internal/responder"
)

func registerProjectCmd() *command {
	var slug string
	var desc, allow, owners optional
	return &command{
		name:  "project",
		short: "Register the git repo you are in as a project on the hub",
		long: `Register the git repo you are in as a project: publish its project card to
the hub, and map the project to this repo in projects.json in the config
directory, which is never published. Only members can register projects.

A new project's card is pending until an admin approves it with 'poke project
approve'. Run again in the repo to change the card: as an owner, your new
version needs no approval. Flags you leave out keep the card's values (or
your pending claim's); the remote is read from the repo's origin and
published for display only, without any user or token in it.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&slug, "slug", "", "the project's slug; defaults to the repo directory's name")
			fs.Var(&desc, "description", "one line saying what the project is")
			fs.Var(&allow, "allow", "who may poke it: team, or handles as h1,h2")
			fs.Var(&owners, "owners", "the owners' handles, as h1,h2; you by default")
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
			top, err := repoGit(ctx, env, wd, "rev-parse", "--show-toplevel")
			if err != nil || !filepath.IsAbs(top) {
				return fmt.Errorf("%s is not in a git work tree: run 'poke register project' inside the project's repo", wd)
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
			// Flags left out keep the last card in use (approved, or stopped
			// by a key change), or your own pending claim above it.
			c := registry.ProjectCard{Slug: slug, Owners: []string{id.Handle}}
			for _, v := range p.Versions {
				if v.Status == registry.Approved || v.Status == registry.Stopped || v.Status == registry.Pending && v.N > p.Settled && v.Author == id.Handle {
					c = v.Card
				}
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
			remote, _ := repoGit(ctx, env, top, "remote", "get-url", "origin")
			c.Remote = normalizeRemote(remote)
			path, err := r.ProposeProject(ctx, id, c, time.Now().UTC().Truncate(time.Second))
			if err != nil {
				return err
			}
			card := fmt.Sprintf("owners %s, allow %s", strings.Join(c.Owners, ","), c.Allow)
			switch {
			case path == "":
				fmt.Fprintf(env.Stdout, "The card of %s on the hub already says this; nothing was published.\n", slug)
			case p.Current == nil:
				fmt.Fprintf(env.Stdout, "Proposed %s (%s). It is pending until an admin approves it with\n'poke project approve %s'; give them your fingerprint, %s.\n", path, card, slug, id.PublicKey().Fingerprint())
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
least the last 8 characters) on a terminal also works. Once a project has a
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
			if len(pending) == 0 {
				return fmt.Errorf("%.50q has no project card version pending (see 'poke project list')", args[0])
			}
			fmt.Fprintf(env.Stdout, "Pending card versions of %s:\n", p.Slug)
			tw := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
			var match []*registry.ProjectVersion
			for _, c := range pending {
				fmt.Fprintf(tw, "  v%d\tby %s\t%s\towners %s\tallow %s\t%q\n", c.N, c.Author, c.Key.Fingerprint(), strings.Join(c.Card.Owners, ","), c.Card.Allow, c.Card.Description)
				if (version == 0 || c.N == version) && (fp == "" || c.Key.Fingerprint() == fp) {
					match = append(match, c)
				}
			}
			tw.Flush()
			switch {
			case version == 0 && len(match) > 1:
				return usageError{"several versions are pending: pick one with --version, or --fingerprint if their authors differ"}
			case len(match) == 0:
				return errors.New("no pending version matches --version and --fingerprint; nothing was stored")
			}
			v := match[0]
			if err := confirm(env, "fingerprint", fp, v.Key.Fingerprint(), fmt.Sprintf("%s's key (%s v%d's author)", v.Author, p.Slug, v.N), false); err != nil {
				return err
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

// repoGit runs git in dir, without the caller's GIT_ variables, which could
// point it at another repository, and returns its output, trimmed.
func repoGit(ctx context.Context, env Env, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	if env.Environ != nil {
		cmd.Env = slices.DeleteFunc(env.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
	}
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// scpRe is git's scp form, [user@]host:path. A user holding : or @, or a
// path holding @, is ambiguous: where the host starts is a guess, and what
// comes before it may be a token.
var scpRe = regexp.MustCompile(`^(?:[^@:/]+@)?([A-Za-z0-9.-]+):([^@]+)$`)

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
