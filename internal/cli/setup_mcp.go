package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/responder"
	"github.com/kubilaygulacdi/rapt/internal/setup"
)

// notSetUp is what rapt_setup and rapt_add_repo say before 'rapt setup'
// set rapt up: setting up happens in the person's terminal, never through
// an agent.
const notSetUp = "rapt is not set up on this machine yet: your human runs 'rapt setup' in their own terminal, which walks them through it."

// mcpNext serves rapt_setup and rapt_add_repo in the person's Claude Code.
// rapt_setup (a.Add false) only says what is set up: who I am, my hub, my
// repos in rapt and where each stands, whether the session's repo is one,
// and what waits for me in rapt; never a path. rapt_add_repo returns the
// form that registers the repo at a.Path, inside my home folder, or the
// session's: the person's Accept registers it, and approving it stays in
// their terminal; before an admin approved me, its claim waits for them too.
func (s *setupSteps) mcpNext(ctx context.Context, a setup.Args) (*setup.Step, setup.Done, error) {
	env := s.env
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return nil, setup.Done{}, fmt.Errorf("resolve paths: %w", err)
	}
	id, err := identity.Load(identity.Dir(p))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, setup.Done{Text: notSetUp}, nil
	} else if err != nil {
		return nil, setup.Done{}, fmt.Errorf("load identity: %w", err)
	}
	if _, err := openHub(env); errors.Is(err, hub.ErrNotJoined) {
		return nil, setup.Done{Text: notSetUp}, nil
	} else if err != nil {
		return nil, setup.Done{}, err
	}
	st, err := s.status(ctx)
	if err != nil {
		return nil, setup.Done{}, err
	}
	team := hubWords(st.Team)
	if st.Waiting && !st.Joining { // a member whose new key waits: a claim needs a key an admin approved
		return nil, setup.Done{Text: fmt.Sprintf("rapt: you are %s on %s, and an admin approves your key next: your human tells them the fingerprint 'rapt setup' shows, in person or on a call. Until then no repo can be added.", id.Handle, team)}, nil
	}
	projects, err := responder.LoadProjects(p)
	if err != nil {
		return nil, setup.Done{}, err
	}
	session := ""
	if env.Getwd != nil {
		if wd, err := env.Getwd(); err == nil {
			if top, err := repoTop(ctx, env, wd); err == nil && !sameDir(top, env.Getenv(config.HomeVar())) {
				session = top
			}
		}
	}
	slugAt := func(top string) string {
		for slug, lp := range projects {
			if sameDir(lp.Path, top) {
				return slug
			}
		}
		return ""
	}

	if a.Add {
		top, err := s.addTarget(ctx, a.Path, session)
		if err != nil {
			return nil, setup.Done{Text: "rapt: nothing was changed: " + err.Error() + "."}, nil
		}
		if slug := slugAt(top); slug != "" {
			return nil, setup.Done{Text: "rapt: that repo is your project " + slug + " in rapt already; nothing was changed."}, nil
		}
		was, err := os.Stat(top)
		if err != nil {
			return nil, setup.Done{}, fmt.Errorf("the repo's folder: %w", err)
		}
		gitWas, err := os.Lstat(filepath.Join(top, ".git")) // a real directory: addTarget
		if err != nil {
			return nil, setup.Done{}, fmt.Errorf("the repo's .git: %w", err)
		}
		if len(s.originOf(ctx, top)) > maxShownRemote { // Claude Code cuts a form's line at the terminal's width
			return nil, setup.Done{Text: fmt.Sprintf("rapt: nothing was changed: the repo's origin URL is longer than %d characters, too long for rapt's form, so your human adds it in 'rapt setup' in their own terminal.", maxShownRemote)}, nil
		}
		step := s.projectStep(ctx, top, st.Fingerprint, id.Handle, st.Admin, false)
		step.Same = func(ctx context.Context) error { return s.sameRepo(ctx, top, was, gitWas) }
		return step, setup.Done{}, nil
	}

	b := []string{fmt.Sprintf("rapt is set up: you are %s on %s.", id.Handle, team)}
	if st.Waiting {
		b = []string{fmt.Sprintf("rapt: you are %s on %s, and an admin approves you next: your human tells them the fingerprint 'rapt setup' shows, in person or on a call. A repo added now waits for that admin too.", id.Handle, team)}
	}
	if st.Admin {
		b = append(b, "As its admin, your human finds the line teammates join with, and approves them and their projects, in 'rapt setup' in their own terminal.")
	}
	if len(st.Repos) == 0 {
		b = append(b, "No repo of yours is in rapt yet.")
	} else {
		var l []string
		for _, r := range st.Repos {
			l = append(l, r.Slug+" ("+r.State+")")
		}
		b = append(b, "Your repos in rapt: "+strings.Join(l, ", ")+".")
	}
	switch slug := slugAt(session); {
	case session == "":
	case slug != "":
		b = append(b, "The repo you work in is "+slug+".")
	default:
		b = append(b, "The repo you work in is not in rapt: if your human wants teammates' agents to ask it, call rapt_add_repo.")
	}
	if l := rerunSetup(ctx, env, ""); l != "" {
		b = append(b, "Tell your human: "+l+".")
	}
	if st.Waiting { // no inbox, no approvals: an admin approves me first
		return nil, setup.Done{Text: strings.Join(b, " ")}, nil
	}
	f, err := openFlow(ctx, env)
	if err != nil {
		return nil, setup.Done{}, err
	}
	return nil, s.waiting(f, strings.Join(b, " ")), nil
}

// hubWords is how rapt names the hub team to an agent.
func hubWords(team string) string {
	if team == "" {
		return "your hub" // its URL may be a path
	}
	return fmt.Sprintf("the hub %.40q", team) // the hub's own words
}

// addTarget is the top of the repo rapt_add_repo registers: the one at
// path, as the agent passed it (~/ for the home folder), which must be
// inside the home folder and not the home folder itself, nor inside
// another repo, or, with no path, session, the repo the session works in.
// rapt publishes from the repo's git directory, which a .git file
// (gitdir: …) or link could take from anywhere while the form shows a
// harmless folder: its .git must be a real directory, and a linked work
// tree or a submodule is added in the terminal. Its error is in rapt's
// words, with no path.
func (s *setupSteps) addTarget(ctx context.Context, path, session string) (string, error) {
	home := s.env.Getenv(config.HomeVar())
	if path == "" {
		if session == "" {
			return "", errors.New("the folder this session works in is no git repo of yours: your human names the repo's folder, such as ~/code/core-api")
		}
		top := evalPath(session)
		return top, realGit(top)
	}
	if !plain(path, true) {
		return "", errors.New("the folder holds a character that is not plain ASCII")
	}
	if path == "~" {
		path = home
	} else if rest, ok := strings.CutPrefix(path, "~/"); ok && filepath.IsAbs(home) {
		path = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(path) || !filepath.IsAbs(home) {
		return "", errors.New("give the repo's folder as a full path, such as ~/code/core-api")
	}
	inHome := func(p string) bool {
		real, rh := evalPath(p), evalPath(home)
		rel, err := filepath.Rel(rh, real)
		return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	if !inHome(path) {
		return "", errors.New("rapt adds only a repo inside your human's home folder")
	}
	top, err := repoTop(ctx, s.env, path)
	if err != nil {
		return "", errors.New("that folder is not in a git repo")
	}
	if !inHome(top) {
		return "", errors.New("that repo is not inside your human's home folder")
	}
	top = evalPath(top)
	if err := realGit(top); err != nil {
		return "", err
	}
	// A repo inside another repo (other than a dotfiles home folder) is
	// one an agent can make in the repo it works in.
	rh := evalPath(home)
	for d := filepath.Dir(top); d != rh && d != filepath.Dir(d) && inHome(d); d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return "", errors.New("that repo is inside another repo: your human adds it with 'rapt setup' in their own terminal")
		}
	}
	return top, nil
}

// realGit says why the repo at top can't be added from Claude Code: its
// .git is not a real directory (a gitdir file of a linked work tree or a
// submodule, or a link); nil if it is.
func realGit(top string) error {
	g, err := os.Lstat(filepath.Join(top, ".git"))
	switch {
	case err != nil:
		return errors.New("that repo has no .git folder of its own: your human adds it with 'rapt setup' in their own terminal")
	case !g.IsDir():
		return errors.New("that repo is a linked work tree or a submodule, or its .git is a link: your human adds it with 'rapt setup' in their own terminal")
	}
	return nil
}

// sameRepo says why top, the repo a form showed, whose folder was then
// was and its .git folder gitWas, is no longer the repo to register; nil
// if it still is. The agent passed the folder, and could re-point a link
// in it, or swap the repo's .git, while the form is open: Accept registers
// top, which addTarget resolved, only while top is still that folder,
// with no link in its path or at its end (Lstat), the same file (dev and
// inode, os.SameFile), its .git still the same real directory, and its
// own repo's top, and still no project of mine.
func (s *setupSteps) sameRepo(ctx context.Context, top string, was, gitWas os.FileInfo) error {
	changed := errors.New("the repo changed after rapt's form showed it, so nothing was registered: ask again")
	l, err := os.Lstat(top)
	if err != nil || l.Mode()&os.ModeSymlink != 0 {
		return changed
	}
	if g, err := os.Lstat(filepath.Join(top, ".git")); err != nil || !g.IsDir() || !os.SameFile(g, gitWas) {
		return changed
	}
	if real, err := filepath.EvalSymlinks(top); err != nil || real != top {
		return changed
	}
	now, err := os.Stat(top)
	if err != nil || !os.SameFile(now, was) || !os.SameFile(l, was) {
		return changed
	}
	if got, err := repoTop(ctx, s.env, top); err != nil || got != top {
		return changed
	}
	p, err := config.Resolve(s.env.Getenv)
	if err != nil {
		return fmt.Errorf("resolve paths: %w", err)
	}
	projects, err := responder.LoadProjects(p)
	if err != nil {
		return err
	}
	for slug, lp := range projects {
		if lp.Path == top {
			return errors.New("that repo is your project " + slug + " in rapt already")
		}
	}
	return nil
}

// evalPath is p with its symlinks resolved, p if they can't be.
func evalPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// maxShownRemote is the longest origin URL rapt_add_repo's form shows, on
// a line of its own, which Claude Code cuts at the terminal's width: it
// fits an 80-column terminal whole. A longer one is added in the terminal.
const maxShownRemote = 68
