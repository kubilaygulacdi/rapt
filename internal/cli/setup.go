package cli

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/integration"
	raptmcp "github.com/kubilaygulacdi/rapt/internal/mcp"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/projects"
	"github.com/kubilaygulacdi/rapt/internal/registry"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
	"github.com/kubilaygulacdi/rapt/internal/setup"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
)

// setupSteps is rapt's setup for this machine and the repo env works in.
// Next is 'rapt setup”s next step, in the person's terminal: connect rapt
// to Claude Code (with it on PATH), the identity, the hub, then this repo
// as a project, unless the person said not now: before an admin approved
// me too, its claim then waiting on the hub until they have. mcpNext
// serves the person's Claude Code: rapt_setup says what is set up, and
// rapt_add_repo registers a repo on the person's Accept in rapt's form. Each step but connecting runs the command a person would run, in
// this process, with no terminal and no stdin, so it does and checks
// exactly what that command does. What an agent learns is rapt's own short
// outcome, with no path, never the command's output.
type setupSteps struct {
	env  Env
	pane bool // a rapt ui pane's claude: its inbox is in this window

	mu       sync.Mutex
	declined bool // the person said not now to registering this repo
	noClaude bool // the person said not now to connecting Claude Code, or to updating it
	update   bool // that step was an update: rapt was in Claude Code already
	updated  bool // this run updated rapt in Claude Code
	renameOK bool // the last join was refused for a taken nick, with no card of mine under it
	share    bool // this process started the hub, and the person hasn't seen its share screen yet
	sawFP    bool // the person saw their fingerprint on rapt's screen
}

// Next is 'rapt setup”s next step; register asks to register this repo.
func (s *setupSteps) Next(ctx context.Context, register bool) (*setup.Step, setup.Done, error) {
	env := s.env
	s.mu.Lock()
	share, sawFP, noClaude, update, updated := s.share, s.sawFP, s.noClaude, s.update, s.updated
	s.mu.Unlock()
	facts := map[string]string{"claude": "connected"}
	_, lookErr := exec.LookPath("claude")
	switch {
	case lookErr != nil:
		facts["claude"] = "not installed"
	case noClaude && update:
		facts["claude"] = "not updated"
	case noClaude:
		facts["claude"] = "not now"
	default:
		if updated {
			facts["claude"] = "updated"
		}
		c, _, done, err := isConnected(ctx, env)
		if err != nil {
			return nil, setup.Done{}, err
		}
		if !done {
			return s.connectStep(c)
		}
		// Optional hardening, said with its exact commands: rapt never
		// runs them.
		if c.GOOS != "windows" {
			if r := c.Ready(); r != nil {
				facts["sandbox_fix"] = c.Fix(r)
			}
		}
	}
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return nil, setup.Done{}, fmt.Errorf("resolve paths: %w", err)
	}
	id, err := identity.Load(identity.Dir(p))
	if errors.Is(err, fs.ErrNotExist) {
		return s.identityStep(), setup.Done{}, nil
	} else if err != nil {
		return nil, setup.Done{}, fmt.Errorf("load identity: %w", err)
	}
	fp := id.PublicKey().Fingerprint()
	facts["name"], facts["nick"], facts["fingerprint"] = id.Name, id.Handle, fp
	if _, err := openHub(env); errors.Is(err, hub.ErrNotJoined) {
		return s.hubStep(id.Handle), setup.Done{}, nil
	} else if err != nil {
		return nil, setup.Done{}, err
	}
	f, err := openFlow(ctx, env)
	if err != nil {
		return nil, setup.Done{}, err
	}
	g, r := f.Hub, f.Reg
	team := "your hub" // its URL may be a path
	if in, err := g.Info(); err == nil && in.Name != "" {
		team = fmt.Sprintf("the hub %.40q", in.Name) // the hub's own words
		facts["team"] = in.Name
	}
	if r.IsAdmin(id.Handle) {
		facts["admin"] = "yes"
		facts["join"] = joinCmd(fp, g.Config().URL)
	}
	_, ok, err := r.Member(id.Handle)
	if err != nil {
		return nil, setup.Done{}, err
	}
	// Waiting for an admin, with no approved card yet, the person still
	// registers this repo: its claim waits on the hub until the admin
	// approved them.
	waiting := !ok
	switch {
	case waiting && !sawFP:
		return s.fingerprintStep(team, "you", facts), setup.Done{}, nil
	case waiting:
		facts["member"] = "waiting"
	case share:
		facts["member"] = "yes"
		return s.shareStep(facts), setup.Done{}, nil
	default:
		facts["member"] = "yes"
	}
	mapped, err := projects.LoadProjects(p)
	if err != nil {
		return nil, setup.Done{}, err
	}
	top := ""
	if env.Getwd != nil {
		if wd, err := env.Getwd(); err == nil {
			top, _ = repoTop(ctx, env, wd)
		}
	}
	// A home folder that is a git repo (dotfiles) is no repo to offer:
	// 'rapt setup' often runs there, as the installer's.
	if home := env.Getenv(config.HomeVar()); top != "" && home != "" && sameDir(top, home) {
		top, facts["repo_home"] = "", "yes"
	}
	facts["repo"] = top
	finish := func() setup.Done {
		if waiting { // no inbox, no approvals: an admin approves me first
			return setup.Done{Facts: facts}
		}
		d := s.waiting(f, "")
		d.Facts = facts
		return d
	}
	for slug, lp := range mapped {
		if top == "" || lp.Path != top {
			continue
		}
		facts["project"], facts["project_state"] = slug, "approved"
		switch pr, err := r.Project(slug); {
		case err != nil || pr.Current != nil:
		case waiting:
			facts["project_state"] = "waiting with you"
		case r.IsAdmin(id.Handle):
			facts["project_state"] = "waiting for you"
		case !sawFP:
			return s.fingerprintStep(team, "your project "+slug, facts), setup.Done{}, nil
		default:
			facts["project_state"] = "waiting"
		}
		return nil, finish(), nil
	}
	s.mu.Lock()
	declined := s.declined
	s.mu.Unlock()
	switch {
	case top == "":
		return nil, finish(), nil
	case !register && len(mapped) > 0 || declined:
		facts["project_state"] = "not registered"
		return nil, finish(), nil
	}
	st := s.projectStep(ctx, top, fp, id.Handle, r.IsAdmin(id.Handle), true)
	if waiting {
		st.Facts["waiting"] = "yes"
	}
	return st, setup.Done{}, nil
}

// waiting is done, then what waits for me in rapt: the inbox's rows that
// need me (inbox.NeedsMe) and where I act on them, and, if I am an admin,
// the people and projects waiting for my approval. It names documents by
// their numbers, drafts by their threads' ids, projects and handles only, never text another person wrote. Approving
// is a terminal's alone, so its commands are the ones the agent passes on.
func (s *setupSteps) waiting(f *flow.Flow, done string) setup.Done {
	b := []string{done}
	rows, err := inbox.NeedsMe(f, now())
	switch {
	case err != nil:
		b = append(b, "rapt could not read what waits for you in its inbox now.")
	case len(rows) == 0:
		b = append(b, "Nothing waits for you in rapt's inbox.")
	default:
		var l []string
		for _, w := range rows {
			to := "to your " + w.Project
			if w.Outbox {
				to = "to " + w.Project
			}
			l = append(l, fmt.Sprintf("%s %s: %s", cmp.Or(w.Ref, w.Thread), to, strings.TrimSuffix(setup.Scrub(w.What), "."))) // rapt's words, with an error's at times
		}
		where := "rapt's window, which running rapt in a terminal opens"
		if s.pane {
			where = "this rapt window's inbox"
		}
		b = append(b, fmt.Sprintf("Waiting for you in rapt's inbox (%d): %s. Your human acts on them in %s; no tool of yours can.", len(rows), strings.Join(l, "; "), where))
	}
	// Teammates' joins and projects are approved after checking their
	// fingerprints; my own projects need no such check.
	var names, mine, cmds []string
	if f.Reg.IsAdmin(f.Me.Handle) {
		people, _, _ := f.Reg.Pending()
		for _, p := range people {
			names, cmds = append(names, p.Handle), append(cmds, "rapt team approve "+p.Handle)
		}
		projects, _, _ := f.Reg.Projects()
		for _, p := range projects {
			pending := p.Pending()
			if len(pending) == 0 {
				continue
			}
			cmds = append(cmds, "rapt project approve "+p.Slug)
			if slices.ContainsFunc(pending, func(v *registry.ProjectVersion) bool { return v.Author != f.Me.Handle }) {
				names = append(names, "the project "+p.Slug)
			} else {
				mine = append(mine, p.Slug)
			}
		}
	}
	if len(names) > 0 {
		b = append(b, fmt.Sprintf("As an admin, your human approves %s in 'rapt setup' in their own terminal, after checking each fingerprint in person or on a call.", and(names)))
	}
	if len(mine) > 0 {
		own := "their own project"
		if len(mine) > 1 {
			own += "s"
		}
		say := "As an admin, your human approves %s %s in 'rapt setup' in their own terminal."
		if len(names) > 0 {
			say = "They approve %s %s there too."
		}
		b = append(b, fmt.Sprintf(say, own, and(mine)))
	}
	return setup.Done{Text: strings.Join(b, " "), Commands: cmds}
}

// and is l as words: a, b and c.
func and(l []string) string {
	if len(l) < 2 {
		return strings.Join(l, "")
	}
	return strings.Join(l[:len(l)-1], ", ") + " and " + l[len(l)-1]
}

// lock is setup.Setup's Lock: an flock on <config>/setup.lock, so two
// sessions never run a step at once.
func (s *setupSteps) lock() (func(), error) {
	p, err := config.Resolve(s.env.Getenv)
	if err != nil {
		return nil, fmt.Errorf("resolve paths: %w", err)
	}
	if err := os.MkdirAll(p.Config, 0o700); err != nil {
		return nil, err
	}
	l, err := os.OpenFile(filepath.Join(p.Config, "setup.lock"), os.O_RDWR|os.O_CREATE|safefs.NoFollow, 0o600)
	if err != nil {
		return nil, err
	}
	if err := safefs.Lock(l, safefs.LockEx|safefs.LockNB); err != nil {
		l.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = errors.New("another session runs a step of rapt's setup now")
		}
		return nil, err
	}
	return func() { l.Close() }, nil
}

// isConnected is rapt's install into Claude Code at user scope, whether
// it, or the one for this repo, has nothing left to add, and when that one
// last added rapt's rules. A user install that still holds the sandbox an
// earlier rapt turned on for every session is not connected, whatever
// this repo's: the update takes it out.
func isConnected(ctx context.Context, env Env) (integration.Claude, time.Time, bool, error) {
	c, err := claudeAt(ctx, env, "user", "")
	if err != nil {
		return c, time.Time{}, false, err
	}
	p, err := c.Install()
	if err == nil && p.Empty() {
		return c, c.RulesAt(), true, nil
	}
	if err == nil && p.Notice != "" {
		return c, time.Time{}, false, nil
	}
	if pc, err := claudeAt(ctx, env, "project", ""); err == nil {
		if p, err := pc.Install(); err == nil && p.Empty() {
			return c, pc.RulesAt(), true, nil
		}
	}
	return c, time.Time{}, false, nil
}

// connectStep connects rapt to Claude Code at user scope, c; or, when rapt
// is there already (c.Installed) and only this rapt's install has more to
// add, updates it: facts update "yes", with what changes, in one line.
func (s *setupSteps) connectStep(c integration.Claude) (*setup.Step, setup.Done, error) {
	facts := map[string]string{"sandbox": map[bool]string{true: "yes"}[c.GOOS != "windows"]}
	update := c.Installed()
	if update {
		facts["update"] = "yes"
		if p, err := c.Install(); err == nil { // an error shows when the person picks Update
			facts["changes"] = p.Changes()
			facts["notice"] = p.Notice
		}
	}
	s.mu.Lock()
	s.update = update
	s.mu.Unlock()
	return &setup.Step{
		Name:  "connect",
		Facts: facts,
		Do: func(ctx context.Context, in map[string]any) (string, error) {
			if setup.Text(in, "choice") != "yes" {
				s.mu.Lock()
				s.noClaude = true
				s.mu.Unlock()
				if update {
					return "rapt in Claude Code is not updated; 'rapt setup' updates it later.", nil
				}
				return "rapt is not connected to Claude Code; 'rapt setup' connects it later.", nil
			}
			p, err := c.Install()
			if err == nil && !p.Empty() {
				err = p.Apply(ctx)
			}
			if err != nil {
				return "", err
			}
			if update {
				s.mu.Lock()
				s.updated = true
				s.mu.Unlock()
				if p.Notice != "" {
					return "rapt: updated in Claude Code; " + p.Notice + ".", nil
				}
				return "rapt: updated in Claude Code, for every session on this machine.", nil
			}
			return "rapt: connected to Claude Code, for every session on this machine.", nil
		},
	}, setup.Done{}, nil
}

// identityStep asks the person's name: the field starts empty, nothing
// taken from git or the OS; the nick is made of the name (setup.Nick)
// unless they type their own.
func (s *setupSteps) identityStep() *setup.Step {
	return &setup.Step{
		Name:  "identity",
		Facts: map[string]string{},
		Do: func(ctx context.Context, in map[string]any) (string, error) {
			name := setup.Text(in, "name")
			h := cmp.Or(setup.Text(in, "nick"), setup.Nick(name))
			if h == "" {
				return "", errors.New("choose a nick: 2-32 characters from a-z, 0-9 and -, starting with a letter")
			}
			if err := s.run(ctx, "register", "user", "--handle", h, "--name", name); err != nil {
				// The person's word for a handle is nick.
				return "", errors.New(strings.NewReplacer("invalid handle", "invalid nick", "--handle and --name are", "your name and nick are").Replace(err.Error()))
			}
			return "rapt: you are " + h + " now, with a signing key that stays on this machine.", nil
		},
	}
}

var notHandle = regexp.MustCompile(`[^a-z0-9]+`)

// toHandle makes a handle out of s, an email's local part: lower case,
// runs of anything but a-z and 0-9 as one -; "" if that is no handle.
func toHandle(s string) string {
	h := strings.Trim(notHandle.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(h) > 32 {
		h = strings.TrimRight(h[:32], "-")
	}
	if identity.ValidHandle(h) != nil {
		return ""
	}
	return h
}

func (s *setupSteps) hubStep(nick string) *setup.Step {
	return &setup.Step{
		Facts: map[string]string{"nick": nick},
		Name:  "hub",
		Do: func(ctx context.Context, in map[string]any) (string, error) {
			where := setup.Text(in, "where")
			if setup.Text(in, "how") == "start" {
				return s.started(ctx, where)
			}
			fp, url, err := joinLine(where)
			if err == nil {
				url, err = hubPlace(ctx, s.env, url)
			}
			if err == nil {
				err = s.join(ctx, url, fp)
			}
			if err != nil {
				return "", err
			}
			return "rapt: joined the hub; an admin approves you next.", nil
		},
	}
}

// started starts a hub at where, with me as its admin. My fingerprint and
// the join line for teammates come on the next screen (shareStep).
func (s *setupSteps) started(ctx context.Context, where string) (string, error) {
	where, err := hubPlace(ctx, s.env, where)
	if err != nil {
		return "", err
	}
	if err := s.run(ctx, "hub", "init", where); err != nil {
		return "", err
	}
	s.mu.Lock()
	s.share = true
	s.mu.Unlock()
	return "rapt: started the hub, with you as its admin.", nil
}

// joinCmd is the line teammates join the hub at url with, whose admin's
// fingerprint is fp.
func joinCmd(fp, url string) string {
	return "rapt hub join --admin-fingerprint " + fp + " " + hub.Redact(url)
}

// shareStep shows the admin who just started the hub, on rapt's screen,
// the line teammates join with and their fingerprint (facts).
func (s *setupSteps) shareStep(facts map[string]string) *setup.Step {
	return &setup.Step{
		Name:  "share",
		Facts: facts,
		Do: func(context.Context, map[string]any) (string, error) {
			s.mu.Lock()
			s.share, s.sawFP = false, true
			s.mu.Unlock()
			return "", nil
		},
	}
}

// fingerprintStep shows the person their fingerprint, on rapt's screen,
// for the admin of team who approves who, "you" or their project.
func (s *setupSteps) fingerprintStep(team, who string, facts map[string]string) *setup.Step {
	return &setup.Step{
		Name:  "fingerprint",
		Facts: withFact(facts, "who", who),
		Do: func(context.Context, map[string]any) (string, error) {
			s.mu.Lock()
			s.sawFP = true
			s.mu.Unlock()
			return "", nil
		},
	}
}

var (
	fingerprint = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
	// scpLike is git's [user@]host:path, the host starting with a letter or
	// digit (never an option) and longer than a drive letter.
	scpLike = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*@)?[A-Za-z0-9][A-Za-z0-9.-]+:[^:]`)
	// urlLike is an https:// or ssh:// URL whose host, after any user,
	// starts with a letter or digit (never an option).
	urlLike = regexp.MustCompile(`^(https|ssh)://([^@/]*@)?[A-Za-z0-9][A-Za-z0-9.-]*(:[0-9]*)?(/|$)`)
)

// plain reports whether s holds only printable ASCII, spaces allowed or not.
func plain(s string, spaces bool) bool {
	return strings.IndexFunc(s, func(r rune) bool {
		return r > unicode.MaxASCII || unicode.IsControl(r) || !spaces && unicode.IsSpace(r)
	}) < 0
}

// hubPlace is where, a hub's place as the person gave it, checked: an
// https:// or ssh:// URL, git's user@host:path, or a folder as a full path
// (~/ for the home directory) that the agent can't write: not in the repo
// or the directory it runs in, nor in a temp directory, where it could
// change the hub's git config, which rapt's git commands then follow.
func hubPlace(ctx context.Context, env Env, where string) (string, error) {
	if where == "" || !plain(where, false) {
		return "", errors.New("the hub's URL or folder holds a space or a character that is not plain ASCII")
	}
	if urlLike.MatchString(where) || !strings.Contains(where, "://") && scpLike.MatchString(where) {
		return where, nil
	}
	if rest, ok := strings.CutPrefix(where, "~/"); ok {
		if home := env.Getenv(config.HomeVar()); filepath.IsAbs(home) {
			where = filepath.Join(home, rest)
		}
	}
	if !filepath.IsAbs(where) || strings.Contains(where, "://") {
		return "", errors.New("give the hub as an https:// or ssh:// URL, or a folder as a full path, such as ~/rapt-hub")
	}
	c, err := claudeAt(ctx, env, "user", "")
	if err != nil {
		return "", err
	}
	if c.Writable(where) != "" {
		return "", errors.New("the hub's folder is in this repo, the directory rapt or Claude Code runs in, or a temp directory, where an agent could change it: pick a folder outside them, such as ~/rapt-hub")
	}
	return filepath.Clean(where), nil
}

// joinLine is the admin's fingerprint and the hub's URL in s, the line
// 'rapt hub init' printed for teammates: [rapt hub join]
// --admin-fingerprint SHA256:… <url>, the flag's = form too, each once.
func joinLine(s string) (fp, url string, err error) {
	if !plain(s, true) {
		return "", "", errors.New("the join line holds a character that is not plain ASCII: paste it as your admin sent it")
	}
	f := strings.Fields(s)
	for len(f) > 0 && (f[0] == "rapt" || f[0] == "hub" || f[0] == "join") {
		f = f[1:]
	}
	wrong := errors.New("that is not the join line your admin sent: paste it whole")
	for i := 0; i < len(f); i++ {
		a := strings.TrimLeft(f[i], "-")
		v, isFlag := "", strings.HasPrefix(f[i], "-")
		switch {
		case a == "admin-fingerprint" && i+1 < len(f):
			v, i = f[i+1], i+1
		case strings.HasPrefix(a, "admin-fingerprint="):
			v = strings.TrimPrefix(a, "admin-fingerprint=")
		case url == "" && !isFlag:
			url = f[i]
			continue
		default:
			return "", "", wrong
		}
		if fp != "" {
			return "", "", wrong
		}
		fp = v
	}
	if fp == "" || url == "" {
		return "", "", errors.New("paste the whole join line your admin sent: it holds their fingerprint and the hub's URL")
	}
	if !fingerprint.MatchString(fp) {
		return "", "", errors.New("the fingerprint in that join line is not whole: paste the line as your admin sent it")
	}
	return fp, url, nil
}

// projectStep registers the repo at top as a project, nick its owner. For
// admin, the hub's admin, who signs it with fp's key, it approves it too
// if the slug is theirs alone: their own card, with no fingerprint to
// check; in the terminal (term) and in Claude Code alike. In Claude Code
// (rapt_add_repo) it is a form with plain fields, no choice: the person's
// Accept registers the repo the form names, and, for the hub's admin alone
// on the slug, approves it; the admin's form states that rule; any other
// approving stays in their terminal. A form's message is
// three short lines, as Claude Code shows a message's first 3 lines only,
// each cut at the terminal's width; the rest is in its first field's
// description. The second says what Accept does, and the third is the
// origin URL the card publishes (originOf), alone, so no part of it is cut
// (mcpNext refuses one longer than maxShownRemote): an agent in the repo
// can set it, so the card publishes exactly the one shown, or nothing is
// registered (register's origin); and in Claude Code it adds only a new
// project, never one of the person's already.
func (s *setupSteps) projectStep(ctx context.Context, top, fp, nick string, admin, term bool) *setup.Step {
	slug := cmp.Or(toSlug(filepath.Base(top)), filepath.Base(top))
	remote := s.originOf(ctx, top)
	second := "Accept publishes its card to your hub, with this origin URL:"
	publish := "Accept publishes a project card to your hub: this name, your description and the origin URL above, without credentials; an admin approves it first. Teammates' agents can then ask it; nothing else leaves this machine until you approve an answer."
	if admin && !term {
		// The rule, not a guess: the person may type another name, and
		// the hub may change, before Accept; register checks it then.
		second = "Accept publishes it, and approves it if the name is free. Origin:"
		publish = "Accept publishes a project card to your hub: this name, your description and the origin URL above, without credentials, and, if no one else has claimed this name, approves it, your own. Teammates' agents can then ask it; nothing else leaves this machine until you approve an answer."
	}
	return &setup.Step{
		Name:    "project",
		Message: fmt.Sprintf("Add %q to rapt?\n%s\n%s", tilde(s.env, top), second, cmp.Or(remote, "(none)")), // whole: what Accept adds and sends
		Manual:  "rapt setup",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"slug": map[string]any{"type": "string", "title": "Project name", "default": slug,
				"description": publish},
			"description": map[string]any{"type": "string", "title": "One line on what it is"},
			"allow":       map[string]any{"type": "string", "title": "Who may ask it", "description": "team, or nicks as ada,bora", "default": "team"},
		}},
		Facts: map[string]string{"repo": top, "slug": slug, "remote": remote, "admin": map[bool]string{true: "yes"}[admin]},
		Do: func(ctx context.Context, in map[string]any) (string, error) {
			if setup.Text(in, "choice") == "no" { // the terminal's Not now
				s.mu.Lock()
				s.declined = true
				s.mu.Unlock()
				return "", nil
			}
			if term {
				return s.register(ctx, top, nick, fp, admin, term, setup.Text(in, "slug"), setup.Text(in, "description"), setup.Text(in, "allow"), &remote)
			}
			// In Claude Code, an error that comes from the hub (a sync, a
			// push and its git server's remote: lines) goes to the agent
			// framed as data.
			want := cmp.Or(setup.Text(in, "slug"), filepath.Base(top))
			if mine, err := s.mine(ctx, want); err != nil {
				return "", raptmcp.FrameHubError(err)
			} else if mine {
				return "", fmt.Errorf("%s is a project of your human's already; this form adds a new one only, and 'rapt register project' in that repo, in their own terminal, changes it", want)
			}
			out, err := s.register(ctx, top, nick, fp, admin, term, setup.Text(in, "slug"), setup.Text(in, "description"), setup.Text(in, "allow"), &remote)
			return out, raptmcp.FrameHubError(err)
		},
	}
}

// originOf is the origin URL a card of the repo at top publishes, as
// 'rapt register project' takes it: "" for none.
func (s *setupSteps) originOf(ctx context.Context, top string) string {
	remote, _ := repoGit(ctx, s.env, top, "remote", "get-url", "origin")
	return normalizeRemote(strings.TrimSpace(remote))
}

// mine reports whether slug is a project of mine: mapped to a repo here,
// owned by me on its card in use, or with a version of mine waiting. An
// unreadable mapping counts as mine; a hub it can't open is an error.
func (s *setupSteps) mine(ctx context.Context, slug string) (bool, error) {
	if p, err := config.Resolve(s.env.Getenv); err == nil {
		if mapped, err := projects.LoadProjects(p); err != nil || mapped[slug] != (projects.LocalProject{}) {
			return true, nil
		}
	}
	f, err := openFlow(ctx, s.env)
	if err != nil {
		return false, err
	}
	p, err := f.Reg.Project(slug)
	if err != nil {
		return false, nil
	}
	if p.Current != nil && slices.Contains(p.Current.Card.Owners, f.Me.Handle) {
		return true, nil
	}
	for _, v := range append(p.Pending(), p.Waiting()...) {
		if v.Key == f.Me.PublicKey() {
			return true, nil
		}
	}
	return false, nil
}

// sameDir reports whether a and b are one directory.
func sameDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	sa, ea := os.Stat(a)
	sb, eb := os.Stat(b)
	return ea == nil && eb == nil && os.SameFile(sa, sb)
}

// register registers the repo at top as a project, as 'rapt register
// project' run in it does: slug "" is its folder's name, allow "" the
// team. A slug with others' claims and none of mine names nick its owner,
// as a new card does. admin, the hub's admin with fp's key, approves it at
// once if the slug is theirs alone: no card in use and no pending or
// waiting version by anyone else, before and after this one. Else, in the
// terminal (term), they approve it with 'rapt project approve'; from Claude
// Code, in 'rapt setup'. origin, if set, is the origin a form showed: the
// card publishes exactly that, or nothing is registered (--expect-origin).
func (s *setupSteps) register(ctx context.Context, top, nick, fp string, admin, term bool, slug, desc, allow string, origin *string) (string, error) {
	slug = cmp.Or(slug, filepath.Base(top))
	args := []string{"register", "project", "--allow", cmp.Or(allow, "team"), "--slug", slug}
	if origin != nil {
		args = append(args, "--expect-origin", *origin)
	}
	if desc != "" {
		args = append(args, "--description", desc)
	}
	_, alone, unclaimed := s.ownOnly(ctx, slug)
	if unclaimed {
		args = append(args, "--owners", nick)
	}
	if err := s.runAt(ctx, top, args...); err != nil {
		return "", err
	}
	switch {
	case !admin && !s.member(ctx):
		return "rapt: registered " + slug + "; an admin approves you first, then it.", nil
	case !admin:
		return "rapt: registered " + slug + "; an admin approves it next.", nil
	}
	n, still, _ := s.ownOnly(ctx, slug)
	switch {
	case (!alone || !still || n == 0) && !term:
		return "rapt: registered " + slug + "; as the hub's admin, your human approves it in 'rapt setup' in their own terminal.", nil
	case !alone || !still || n == 0:
		return "rapt: registered " + slug + "; approve it with 'rapt project approve " + slug + "'.", nil
	}
	if err := s.run(ctx, "project", "approve", "--fingerprint", fp, "--version", strconv.Itoa(n), slug); err != nil {
		return "", fmt.Errorf("registered %s, but approving it failed: %w; run 'rapt project approve %s'", slug, err, slug)
	}
	return "rapt: registered and approved " + slug + ", your own project.", nil
}

// ownOnly reports whether the project slug, as the hub has it now, has no
// card in use and no pending or waiting version by a key other than mine (alone),
// the highest pending version, 0 if none, and whether it has versions but
// no card in use, nor a pending one of mine, to start mine from
// (unclaimed).
func (s *setupSteps) ownOnly(ctx context.Context, slug string) (n int, alone, unclaimed bool) {
	f, err := openFlow(ctx, s.env)
	if err != nil {
		return 0, false, false
	}
	p, err := f.Reg.Project(slug)
	if err != nil || p.Current != nil || p.Flooded {
		return 0, false, false
	}
	alone, mine, base := true, f.Me.PublicKey(), p.Baseline() != nil
	for _, v := range p.Pending() {
		if v.Key != mine {
			alone = false
		} else {
			n, base = max(n, v.N), true
		}
	}
	for _, v := range p.Waiting() { // a claim waiting for an admin to approve its author
		alone, base = alone && v.Key == mine, base || v.Key == mine
	}
	return n, alone, len(p.Versions) > 0 && !base
}

// member reports whether an admin approved a card of mine: until then a
// claim of mine waits for them (registry.Waiting).
func (s *setupSteps) member(ctx context.Context) bool {
	f, err := openFlow(ctx, s.env)
	if err != nil {
		return false
	}
	_, ok, err := f.Reg.Member(f.Me.Handle)
	return err == nil && ok
}

// withFact is facts with k set to v, in a copy.
func withFact(facts map[string]string, k, v string) map[string]string {
	out := maps.Clone(facts)
	out[k] = v
	return out
}

// toSlug makes a project slug out of s, a repo directory's name, as
// toHandle a handle; "" if that is none.
func toSlug(s string) string {
	if h := toHandle(s); message.ValidSlug(h) {
		return h
	}
	return ""
}

// join joins the hub at url, fp its admin's fingerprint, as 'rapt hub
// join' does but refusing a hub where my nick is someone else's
// (setup.ErrNickTaken). What it prints holds paths: none of it goes on.
func (s *setupSteps) join(ctx context.Context, url, fp string) error {
	var out bytes.Buffer
	q := s.env
	q.Stdin, q.Stdout, q.Stderr = strings.NewReader(""), &out, &out
	q.IsTerminal, q.OutIsTerminal, q.TTY = nil, nil, nil
	_, _, err := joinHub(ctx, q, url, fp, true)
	s.mu.Lock()
	s.renameOK = errors.Is(err, setup.ErrNickTaken)
	s.mu.Unlock()
	return err
}

// rename gives my identity the nick, while no hub knows it: when the one
// it had is taken on the hub the person joins.
func (s *setupSteps) rename(nick string) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	s.mu.Lock()
	ok := s.renameOK
	s.mu.Unlock()
	if !ok { // only after a join refused it, with no card of mine there (taken)
		return errors.New("your nick changes only when the hub you join has it taken")
	}
	if _, err := openHub(s.env); !errors.Is(err, hub.ErrNotJoined) {
		return errors.New("you are in a hub already: your nick can't change now")
	}
	p, err := config.Resolve(s.env.Getenv)
	if err != nil {
		return fmt.Errorf("resolve paths: %w", err)
	}
	if _, err := identity.Rename(identity.Dir(p), nick); err != nil {
		return errors.New(strings.Replace(err.Error(), "invalid handle", "invalid nick", 1))
	}
	s.mu.Lock()
	s.renameOK = false
	s.mu.Unlock()
	return nil
}

// run runs a rapt command as a person would, in this process, with no
// terminal and no stdin (the MCP server's is the protocol). What it prints
// holds paths and commands, so the agent learns only why it failed: its
// last line, without the command's name (setup also takes out any path).
func (s *setupSteps) run(ctx context.Context, args ...string) error {
	return s.runAt(ctx, "", args...)
}

// runAt is run in the directory dir, "" for env's.
func (s *setupSteps) runAt(ctx context.Context, dir string, args ...string) error {
	_, err := s.output(ctx, dir, args...)
	return err
}

// output is runAt that also returns what the command printed, when it
// worked: the terminal's own screens show it, never an agent.
func (s *setupSteps) output(ctx context.Context, dir string, args ...string) (string, error) {
	var out bytes.Buffer
	q := s.env
	if dir != "" {
		q.Getwd = func() (string, error) { return dir, nil }
	}
	q.Stdin, q.Stdout, q.Stderr = strings.NewReader(""), &out, &out
	q.IsTerminal, q.OutIsTerminal, q.TTY = nil, nil, nil
	if Run(ctx, args, q) == exitOK {
		return out.String(), nil
	}
	msg := strings.TrimSpace(out.String())
	if i := strings.LastIndex(msg, "\nRun 'rapt help"); i >= 0 {
		msg = strings.TrimSpace(msg[:i])
	}
	if i := strings.LastIndex(msg, "\n"); i >= 0 {
		msg = msg[i+1:]
	}
	if c := "rapt " + strings.Join(args[:min(2, len(args))], " ") + ": "; strings.HasPrefix(msg, c) {
		msg = msg[len(c):]
	}
	return "", errors.New(strings.TrimSuffix(msg, "."))
}
