package cli

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/registry"
	"github.com/kubilaygulacdi/rapt/internal/responder"
	"github.com/kubilaygulacdi/rapt/internal/tui/wizard"
)

// status is what 'rapt setup' shows once setup is done: who I am, my hub
// (with the line teammates join with, for an admin), my projects on this
// machine and where each stands, and, for an admin, the people and
// project card versions waiting for their approval, with the claims of
// people they approve first, from the hub as it is now.
func (s *setupSteps) status(ctx context.Context) (wizard.Status, error) {
	env := s.env
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return wizard.Status{}, fmt.Errorf("resolve paths: %w", err)
	}
	f, err := openFlow(ctx, env)
	if err != nil {
		return wizard.Status{}, err
	}
	me, r := f.Me, f.Reg
	mine := me.PublicKey()
	st := wizard.Status{Name: me.Name, Nick: me.Handle, Fingerprint: mine.Fingerprint(), Admin: r.IsAdmin(me.Handle), Claude: "connected"}
	if in, err := f.Hub.Info(); err == nil {
		st.Team = in.Name
	}
	if st.Admin {
		st.Join = joinCmd(st.Fingerprint, f.Hub.Config().URL)
	}
	person, err := r.Person(me.Handle)
	if err != nil {
		return st, err
	}
	st.Waiting = person.Current == nil || person.Current.Key != mine
	st.Joining = person.Current == nil // a claim of mine waits for the admin with me (registry.Waiting)
	if !st.Waiting && person.Current.Card.Name != me.Name {
		st.Name, st.NameWaiting = person.Current.Card.Name, me.Name // teammates see the first until an admin approves
	}
	if _, err := exec.LookPath("claude"); err != nil {
		st.Claude = "not installed"
	} else if c, _, ok, err := isConnected(ctx, env); err != nil || !ok {
		st.Claude = "not connected: rapt setup connects it"
		if err == nil && c.Installed() { // rapt's own record: no foreign MCP server named rapt counts
			st.Claude = "connected, not up to date: rapt setup updates it"
		}
	}

	projects, err := responder.LoadProjects(p)
	if err != nil {
		return st, err
	}
	paths := map[string]bool{}
	for slug, lp := range projects {
		paths[lp.Path] = true
		state := "not on the hub"
		switch pr, err := r.Project(slug); {
		case err != nil:
		case pr.Current != nil && slices.Contains(pr.Current.Card.Owners, me.Handle):
			state = "approved"
		case pr.Current != nil:
			state = "someone else's"
		case slices.ContainsFunc(pr.Pending(), func(v *registry.ProjectVersion) bool { return v.Key == mine }) && st.Admin:
			state = "waiting for you"
		case slices.ContainsFunc(pr.Pending(), func(v *registry.ProjectVersion) bool { return v.Key == mine }),
			slices.ContainsFunc(pr.Waiting(), func(v *registry.ProjectVersion) bool { return v.Key == mine }):
			state = "waiting for an admin"
		}
		st.Repos = append(st.Repos, wizard.Repo{Slug: slug, Path: tilde(env, lp.Path), State: state})
	}
	slices.SortFunc(st.Repos, func(a, b wizard.Repo) int { return strings.Compare(a.Slug, b.Slug) })
	if env.Getwd != nil {
		if wd, err := env.Getwd(); err == nil {
			if top, err := repoTop(ctx, env, wd); err == nil && !paths[top] && !sameDir(top, env.Getenv(config.HomeVar())) {
				st.Here = top
			}
		}
	}

	if !st.Admin {
		return st, nil
	}
	people, _, err := r.People()
	if err != nil {
		return st, err
	}
	for _, pp := range people {
		for _, v := range pp.Pending() {
			st.People = append(st.People, wizard.Person{Handle: pp.Handle, Name: v.Card.Name, Fingerprint: v.Key.Fingerprint(), Version: v.N,
				Own: v.Key == mine, Replaces: pp.Current != nil && pp.Current.Key != v.Key})
		}
	}
	all, _, err := r.Projects()
	if err != nil {
		return st, err
	}
	for _, pr := range all {
		for _, v := range pr.Pending() {
			st.Projects = append(st.Projects, wizard.Claim{Slug: pr.Slug, Author: v.Author, Fingerprint: v.Key.Fingerprint(),
				Owners: strings.Join(v.Card.Owners, ","), Allow: v.Card.Allow.String(), Description: v.Card.Description, Version: v.N, Own: v.Key == mine})
		}
		// A claim whose author waits for my approval: shown, approved
		// only once its author is.
		for _, v := range pr.Waiting() {
			st.Projects = append(st.Projects, wizard.Claim{Slug: pr.Slug, Author: v.Author, Fingerprint: v.Key.Fingerprint(),
				Owners: strings.Join(v.Card.Owners, ","), Allow: v.Card.Allow.String(), Description: v.Card.Description, Version: v.N, AuthorWaits: true})
		}
	}
	return st, nil
}

// tilde is path with the home folder as ~, as named or with its links
// resolved.
func tilde(env Env, path string) string {
	home := env.Getenv(config.HomeVar())
	if !filepath.IsAbs(home) {
		return path
	}
	for _, h := range []string{home, evalPath(home)} {
		if rel, err := filepath.Rel(h, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.Join("~", rel)
		}
	}
	return path
}

// act does what the person asked for on the management screen, under
// setup's lock, and says what it did. An approval runs 'rapt team
// approve' or 'rapt project approve' with the fingerprint the screen had
// the admin check, so their own checks hold.
func (s *setupSteps) act(ctx context.Context, a wizard.Action) (string, error) {
	unlock, err := s.lock()
	if err != nil {
		return "", err
	}
	defer unlock()
	f, err := openFlow(ctx, s.env)
	if err != nil {
		return "", err
	}
	me := f.Me
	admin := f.Reg.IsAdmin(me.Handle)
	switch a.Kind {
	case "repo":
		dir := a.Dir
		if rest, ok := strings.CutPrefix(dir, "~/"); ok || dir == "~" {
			dir = filepath.Join(s.env.Getenv(config.HomeVar()), rest)
		}
		if !filepath.IsAbs(dir) {
			return "", errors.New("give the repo's folder as a full path, such as ~/code/core-api")
		}
		top, err := repoTop(ctx, s.env, dir)
		if err != nil {
			return "", fmt.Errorf("%s is not in a git repo", dir)
		}
		return s.register(ctx, top, me.Handle, me.PublicKey().Fingerprint(), admin, true, a.Slug, a.Description, a.Allow, nil)
	case "name":
		return s.setName(ctx, a.Name, admin)
	case "person":
		out, err := s.output(ctx, "", "team", "approve", "--fingerprint", a.Fingerprint, "--version", strconv.Itoa(a.Version), a.Handle)
		if err != nil {
			return "", err
		}
		return withNotices(fmt.Sprintf("rapt: approved %s.", a.Handle), out), nil
	case "project":
		out, err := s.output(ctx, "", "project", "approve", "--fingerprint", a.Fingerprint, "--version", strconv.Itoa(a.Version), a.Slug)
		if err != nil {
			return "", err
		}
		return withNotices(fmt.Sprintf("rapt: approved the project %s.", a.Slug), out), nil
	}
	return "", fmt.Errorf("no such action: %q", a.Kind)
}

// withNotices is done, then what an approve command printed beyond what
// the screen showed before: what approving also did (another version put
// in use, or none) and the list of changes, without the list of pending
// versions, the fingerprint match and the command's own last line.
func withNotices(done, out string) string {
	var keep []string
	table := false
	for _, l := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		switch {
		case strings.HasPrefix(l, "Pending card versions of ") || strings.HasPrefix(l, "People card versions of "):
			table = true
			continue
		case table && strings.HasPrefix(l, "  v"):
			continue
		}
		table = false
		if l == "" || strings.HasPrefix(l, "--fingerprint matches ") || strings.HasPrefix(l, "Approved ") ||
			strings.HasSuffix(l, "(your own key): no fingerprint to check.") {
			continue
		}
		keep = append(keep, l)
	}
	return strings.Join(append([]string{done}, keep...), "\n")
}

// setName gives me the name: first in a new version of my people card on
// the hub, which an admin approves, then in my identity, so the screen
// never shows a name waiting that the hub doesn't have. admin, the hub's
// admin, approves their own at once: their own key, nothing to check.
func (s *setupSteps) setName(ctx context.Context, name string, admin bool) (string, error) {
	if err := identity.ValidName(name); err != nil {
		return "", err
	}
	p, err := config.Resolve(s.env.Getenv)
	if err != nil {
		return "", fmt.Errorf("resolve paths: %w", err)
	}
	f, err := openFlow(ctx, s.env)
	if err != nil {
		return "", err
	}
	id := f.Me
	id.Name = name
	path, err := f.Reg.Propose(ctx, id, time.Now().UTC().Truncate(time.Second))
	if err != nil {
		return "", fmt.Errorf("your name did not change: publishing your card failed: %w", err)
	}
	if _, err := identity.SetName(identity.Dir(p), name); err != nil {
		return "", fmt.Errorf("your card with the name %s is on the hub, but writing it here failed: %w", name, err)
	}
	switch {
	case path == "":
		return "rapt: your hub has the name " + name + " for you already.", nil
	case !admin:
		return "rapt: your name is " + name + " now; an admin approves it before teammates see it.", nil
	}
	if f, err = openFlow(ctx, s.env); err != nil {
		return "", err
	}
	pp, err := f.Reg.Person(id.Handle)
	if err != nil {
		return "", err
	}
	n := 0
	for _, v := range pp.Pending() {
		if v.Key == id.PublicKey() && v.Card.Name == name {
			n = max(n, v.N)
		}
	}
	if n == 0 {
		return "", errors.New("your new card is not on the hub")
	}
	if err := s.run(ctx, "team", "approve", "--version", strconv.Itoa(n), id.Handle); err != nil {
		return "", fmt.Errorf("proposed your new name, but approving it failed: %w", err)
	}
	return "rapt: your name is " + name + " now.", nil
}
