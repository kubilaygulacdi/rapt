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
	"os/user"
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
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/registry"
	"github.com/kubilaygulacdi/rapt/internal/responder"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
	"github.com/kubilaygulacdi/rapt/internal/setup"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
)

// setupSteps is rapt_setup's next step for this machine and the repo env
// works in: connect rapt to Claude Code (not in a rapt ui pane, whose claude
// gets rapt's rules from the pane), then, in a new session, which has those
// rules, the identity, the hub, then, once an admin approved me, this repo
// as a project, if no project is mapped yet or register asks for it,
// unless the person said not now in this session. Each step but connecting
// runs the command a person would run, in this process, with no terminal
// and no stdin, so it does and checks exactly what that command does.
//
// A form's message is two short lines, as Claude Code shows a message's
// first lines only; the rest is in its first field's description, which it
// shows in full. What the person must read exactly, their fingerprint and
// the line teammates join a new hub with, is in such a form, which only
// shows it: the agent, which could alter what it passes on, never gets
// them. What the agent learns is rapt's own short outcome, with no path,
// never the command's output.
type setupSteps struct {
	env  Env
	pane bool
	// term is 'rapt setup' in a terminal, which shows each step on a
	// screen of its own: no new Claude session after connecting, connecting
	// only with Claude Code on PATH, and an admin's own project approved
	// as it is registered.
	term bool

	since time.Time // when this process, and so its Claude session, started

	mu       sync.Mutex
	declined bool // the person said not now to registering this repo
	noClaude bool // in a terminal, the person said not now to connecting Claude Code
	renameOK bool // the last join was refused for a taken nick, with no card of mine under it
	share    bool // this process started the hub, and the person hasn't seen its share form yet
	sawFP    bool // the person saw their fingerprint in rapt's form
}

// Next is setup.Setup's Next; register asks to register this repo.
func (s *setupSteps) Next(ctx context.Context, register bool) (*setup.Step, setup.Done, error) {
	env := s.env
	s.mu.Lock()
	share, sawFP, noClaude := s.share, s.sawFP, s.noClaude
	s.mu.Unlock()
	facts := map[string]string{"claude": "connected"}
	_, lookErr := exec.LookPath("claude")
	switch {
	case s.pane:
	case s.term && lookErr != nil:
		facts["claude"] = "not installed"
	case s.term && noClaude:
		facts["claude"] = "not now"
	default:
		c, at, done, err := isConnected(ctx, env)
		if err != nil {
			return nil, setup.Done{}, err
		}
		if !done {
			return s.connectStep(c), setup.Done{}, nil
		}
		// Optional hardening, said with its exact commands: rapt never
		// runs them.
		if s.term && c.GOOS != "windows" {
			if r := c.Ready(); r != nil {
				facts["sandbox_fix"] = c.Fix(r)
			}
		}
		// A session started before the rules were added may lack them: no
		// key is made in it.
		if !s.term && at.After(s.since) {
			return nil, setup.Done{Text: "rapt is connected to Claude Code. The next step needs a new Claude session, which has rapt's new rules: your human starts one and types /rapt there."}, nil
		}
	}
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return nil, setup.Done{}, fmt.Errorf("resolve paths: %w", err)
	}
	id, err := identity.Load(identity.Dir(p))
	if errors.Is(err, fs.ErrNotExist) {
		return s.identityStep(ctx), setup.Done{}, nil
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
	if _, ok, err := r.Member(id.Handle); err != nil {
		return nil, setup.Done{}, err
	} else if !ok && !sawFP {
		return s.fingerprintStep(team, "you", fp, facts), setup.Done{}, nil
	} else if !ok {
		facts["member"] = "waiting"
		return nil, setup.Done{Text: fmt.Sprintf("rapt: you are %s on %s, and an admin approves you next, with the fingerprint rapt's form showed your human. Call rapt_setup again once they did.",
			id.Handle, team), Facts: facts}, nil
	}
	facts["member"] = "yes"
	if share {
		return s.shareStep(fp, facts), setup.Done{}, nil
	}
	done := fmt.Sprintf("rapt is set up: you are %s on %s.", id.Handle, team)
	if r.IsAdmin(id.Handle) {
		done += " As its admin, your human finds the line teammates join with in 'rapt hub status', in their own terminal."
	}
	projects, err := responder.LoadProjects(p)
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
	if home := env.Getenv(config.HomeVar()); s.term && top != "" && home != "" && sameDir(top, home) {
		top, facts["repo_home"] = "", "yes"
	}
	facts["repo"] = top
	finish := func(text string) setup.Done {
		d := s.waiting(f, text)
		d.Facts = facts
		return d
	}
	for slug, lp := range projects {
		if top == "" || lp.Path != top {
			continue
		}
		done += " This repo is the project " + slug
		facts["project"], facts["project_state"] = slug, "approved"
		switch pr, err := r.Project(slug); {
		case err != nil || pr.Current != nil:
		case r.IsAdmin(id.Handle):
			facts["project_state"] = "waiting for you"
			done += ", which waits for your human's approval as an admin, in their own terminal"
		case !sawFP:
			return s.fingerprintStep(team, "your project "+slug, fp, facts), setup.Done{}, nil
		default:
			facts["project_state"] = "waiting"
			done += ", which an admin approves next, with the fingerprint rapt's form showed your human"
		}
		return nil, finish(done + "."), nil
	}
	s.mu.Lock()
	declined := s.declined && (!register || s.term)
	s.mu.Unlock()
	switch {
	case top == "":
		return nil, finish(done + " To let teammates' agents ask a repo of yours, start Claude Code in it and call rapt_setup there."), nil
	case !register && (len(projects) > 0 || declined):
		facts["project_state"] = "not registered"
		return nil, finish(done + " This repo is not a rapt project. If your human wants teammates' agents to ask it, call rapt_setup with register_repo true."), nil
	}
	return s.projectStep(top, fp, id.Handle, r.IsAdmin(id.Handle)), setup.Done{}, nil
}

// waiting is done, then what waits for me in rapt: the inbox's rows that
// need me (inbox.NeedsMe) and where I act on them, and, if I am an admin,
// the people and projects waiting for my approval. It names threads,
// projects and handles only, never text another person wrote. Approving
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
			l = append(l, fmt.Sprintf("%s %s: %s", w.Thread, to, strings.TrimSuffix(setup.Scrub(w.What), "."))) // rapt's words, with an error's at times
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
		b = append(b, fmt.Sprintf("As an admin, your human approves %s in their own terminal, after checking each fingerprint in person or on a call.", and(names)))
	}
	if len(mine) > 0 {
		own := "their own project"
		if len(mine) > 1 {
			own += "s"
		}
		say := "As an admin, your human approves %s %s in their own terminal."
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
// last added rapt's rules.
func isConnected(ctx context.Context, env Env) (integration.Claude, time.Time, bool, error) {
	c, err := claudeAt(ctx, env, "user", "")
	if err != nil {
		return c, time.Time{}, false, err
	}
	if p, err := c.Install(); err == nil && p.Empty() {
		return c, c.RulesAt(), true, nil
	}
	if pc, err := claudeAt(ctx, env, "project", ""); err == nil {
		if p, err := pc.Install(); err == nil && p.Empty() {
			return c, pc.RulesAt(), true, nil
		}
	}
	return c, time.Time{}, false, nil
}

// choice is a form's one field: a choice with desc, the detail the form's
// message leaves out; the first of opts, each a value and its title, is
// the default.
func choice(title, desc string, opts ...[2]string) map[string]any {
	var one []any
	for _, o := range opts {
		one = append(one, map[string]any{"const": o[0], "title": o[1]})
	}
	return map[string]any{"type": "object", "required": []string{"choice"}, "properties": map[string]any{
		"choice": map[string]any{"type": "string", "title": title, "description": desc, "default": opts[0][0], "oneOf": one},
	}}
}

func (s *setupSteps) connectStep(c integration.Claude) *setup.Step {
	desc := "It also turns on Claude Code's command sandbox for your sessions. Your signing key will be in rapt's files. rapt can take it all out again."
	if c.GOOS == "windows" {
		desc = "Your signing key will be in rapt's files. rapt can take it all out again."
	}
	return &setup.Step{
		Name: "connect",
		Message: "Connect rapt to Claude Code?\n" +
			"For every session on this machine: rapt's tools and /rapt, and rules that keep agents out of rapt's files.",
		Manual: "rapt integration install claude --scope user",
		Schema: choice("Connect rapt to Claude Code?", desc, [2]string{"yes", "Yes, connect"}, [2]string{"no", "No, not now"}),
		Facts:  map[string]string{"sandbox": map[bool]string{true: "yes"}[c.GOOS != "windows"]},
		Do: func(ctx context.Context, in map[string]any) (string, error) {
			if setup.Text(in, "choice") != "yes" && s.term {
				s.mu.Lock()
				s.noClaude = true
				s.mu.Unlock()
				return "rapt is not connected to Claude Code; 'rapt setup' connects it later.", nil
			}
			if setup.Text(in, "choice") != "yes" {
				return "", errors.New("your human chose not to connect rapt to Claude Code now")
			}
			p, err := c.Install()
			if err == nil && !p.Empty() {
				err = p.Apply(ctx)
			}
			if err != nil {
				return "", err
			}
			return "rapt: connected to Claude Code, for every session on this machine. For the next step your human starts a new Claude session, which has rapt's new rules, and types /rapt there.", nil
		},
	}
}

// osName is the OS user's full name, "" if it has none: tests replace it.
var osName = func() string {
	if u, err := user.Current(); err == nil && u.Name != u.Username {
		return strings.TrimSpace(u.Name)
	}
	return ""
}

func (s *setupSteps) identityStep(ctx context.Context) *setup.Step {
	name, email := "", ""
	if s.env.Getwd != nil {
		if wd, err := s.env.Getwd(); err == nil {
			// Only the person's own git config: the repo's is the agent's
			// to write.
			name, _ = repoGit(ctx, s.env, wd, "config", "--global", "user.name")
			email, _ = repoGit(ctx, s.env, wd, "config", "--global", "user.email")
		}
	}
	if identity.ValidName(name) != nil {
		name = osName()
	}
	if identity.ValidName(name) != nil {
		name = ""
	}
	local, _, _ := strings.Cut(email, "@")
	nick := cmp.Or(setup.Nick(name), toHandle(local))
	return &setup.Step{
		Name: "identity",
		Message: "Create your rapt identity?\n" +
			"Teammates see your name and nick; your signing key never leaves this machine.",
		Manual: "rapt register user --handle <nick> --name \"<your name>\"",
		Schema: map[string]any{"type": "object", "required": []string{"name"}, "properties": map[string]any{
			"name": map[string]any{"type": "string", "title": "Your name", "default": name, "minLength": 1},
			"nick": map[string]any{"type": "string", "title": "Nick", "description": "a short name for you in rapt: 2-32 characters from a-z, 0-9 and -, starting with a letter", "default": nick, "minLength": 2, "maxLength": 32},
		}},
		Facts: map[string]string{"name": name, "nick": nick},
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
		Message: "Join your team's hub, or start one?\n" +
			"The hub is a git repo your team shares, on any host.",
		Manual: "rapt hub join --admin-fingerprint <fingerprint> <url> (the line your admin sent), or rapt hub init <git-url|path>",
		Schema: map[string]any{"type": "object", "required": []string{"how", "where"}, "properties": map[string]any{
			"how": map[string]any{"type": "string", "title": "Join or start?", "default": "join",
				"description": "To join, paste the join line your admin sent you, and check the fingerprint in it with them in person or on a call. To start one, give an empty git repo's https:// or ssh:// URL, or, to try rapt alone, a folder as a full path outside your repos, such as ~/rapt-hub.",
				"oneOf": []any{
					map[string]any{"const": "join", "title": "Join my team's hub"},
					map[string]any{"const": "start", "title": "Start a hub, as its admin"},
				}},
			"where": map[string]any{"type": "string", "title": "The join line, or the new hub's URL or folder", "minLength": 1},
		}},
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

// started starts a hub at where, with me as its admin. My fingerprint for
// teammates waits for rapt's next form (shareStep), not for the agent.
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
	return "rapt: started the hub, with your human as its admin; rapt's next form shows them their fingerprint for teammates.", nil
}

// joinCmd is the line teammates join the hub at url with, whose admin's
// fingerprint is fp.
func joinCmd(fp, url string) string {
	return "rapt hub join --admin-fingerprint " + fp + " " + hub.Redact(url)
}

// shareStep shows the admin who just started the hub, in rapt's own form,
// their fingerprint, and sends them to their terminal for the line
// teammates join with. Claude Code cuts each line of a form at the
// window's width, and the join line, with a hub's real URL, rarely fits:
// a cut line copied is useless, so no form shows it; 'rapt hub status'
// prints it on a line of its own. The fingerprint starts its field's
// description, which Claude Code shows as one line.
func (s *setupSteps) shareStep(fp string, facts map[string]string) *setup.Step {
	return &setup.Step{
		Name: "share",
		Message: "Your hub is ready.\n" +
			"For the join line to send teammates, run 'rapt hub status' in your terminal.",
		Manual: "rapt hub status",
		Schema: choice("Your fingerprint", fp+": teammates check it with you in person or on a call", [2]string{"ok", "I have it"}),
		Facts:  facts,
		Do: func(context.Context, map[string]any) (string, error) {
			s.mu.Lock()
			s.share, s.sawFP = false, true
			s.mu.Unlock()
			return "rapt: your human has their fingerprint for teammates, from rapt's form, which also told them where to copy the join line from.", nil
		},
	}
}

// fingerprintStep shows the person their fingerprint, in rapt's own form,
// for the admin who approves who, "you" or their project.
func (s *setupSteps) fingerprintStep(team, who, fp string, facts map[string]string) *setup.Step {
	return &setup.Step{
		Name: "fingerprint",
		Message: "An admin of " + team + " approves " + who + " next.\n" +
			"Tell them your fingerprint, below, in person or on a call.",
		Manual: "rapt hub status",
		Schema: choice("Your fingerprint", fp+" ('rapt hub status' in your terminal shows it again)", [2]string{"ok", "I have it"}),
		Facts:  withFact(facts, "who", who),
		Do: func(context.Context, map[string]any) (string, error) {
			s.mu.Lock()
			s.sawFP = true
			s.mu.Unlock()
			return "rapt: your human has their fingerprint for the admin, from rapt's form.", nil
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

// projectStep registers the repo at top as a project, nick its owner; in
// a terminal, for admin, the hub's admin, who signs it with fp's key, it
// approves it too if the slug is theirs alone: their own card, with no
// fingerprint to check.
func (s *setupSteps) projectStep(top, fp, nick string, admin bool) *setup.Step {
	slug := cmp.Or(toSlug(filepath.Base(top)), filepath.Base(top))
	return &setup.Step{
		Name: "project",
		Message: fmt.Sprintf("Let teammates' agents ask this repo, %.40q?\n", filepath.Base(top)) +
			"Questions come to you; nothing leaves this machine until you approve an answer.",
		Manual: "rapt register project (in this repo)",
		Schema: map[string]any{"type": "object", "required": []string{"choice"}, "properties": map[string]any{
			"choice": map[string]any{"type": "string", "title": "Register this repo?", "default": "yes",
				"description": "rapt publishes a project card to your hub: its name, your description and the repo's origin URL, without credentials. An admin approves it first.",
				"oneOf": []any{
					map[string]any{"const": "yes", "title": "Yes, register it"},
					map[string]any{"const": "no", "title": "Not this repo"},
				}},
			"slug":        map[string]any{"type": "string", "title": "Project name (slug)", "default": slug},
			"description": map[string]any{"type": "string", "title": "One line on what it is"},
			"allow":       map[string]any{"type": "string", "title": "Who may ask it", "description": "team, or handles as ada,bora", "default": "team"},
		}},
		Facts: map[string]string{"repo": top, "slug": slug, "admin": map[bool]string{true: "yes"}[admin]},
		Do: func(ctx context.Context, in map[string]any) (string, error) {
			if setup.Text(in, "choice") != "yes" {
				s.mu.Lock()
				s.declined = true
				s.mu.Unlock()
				return "rapt: this repo was not registered. If your human wants it later, call rapt_setup with register_repo true.", nil
			}
			out, err := s.register(ctx, top, nick, fp, admin, setup.Text(in, "slug"), setup.Text(in, "description"), setup.Text(in, "allow"))
			if err != nil || s.term {
				return out, err
			}
			return "rapt: your human chose \"Yes, register it\" in rapt's form, so rapt proposed this repo to the hub, as they asked; an admin approves it next.", nil
		},
	}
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
// team. In a terminal, a slug with others' claims and none of mine names
// nick its owner, as a new card does; and admin, the hub's admin with fp's
// key, approves it at once if the slug is theirs alone: no card in use and
// no pending version by anyone else, before and after this one.
func (s *setupSteps) register(ctx context.Context, top, nick, fp string, admin bool, slug, desc, allow string) (string, error) {
	slug = cmp.Or(slug, filepath.Base(top))
	args := []string{"register", "project", "--allow", cmp.Or(allow, "team"), "--slug", slug}
	if desc != "" {
		args = append(args, "--description", desc)
	}
	_, alone, unclaimed := s.ownOnly(ctx, slug)
	if s.term && unclaimed {
		args = append(args, "--owners", nick)
	}
	if err := s.runAt(ctx, top, args...); err != nil {
		return "", err
	}
	if !s.term || !admin {
		return "rapt: registered " + slug + "; an admin approves it next.", nil
	}
	n, still, _ := s.ownOnly(ctx, slug)
	if !alone || !still || n == 0 {
		return "rapt: registered " + slug + "; approve it with 'rapt project approve " + slug + "'.", nil
	}
	if err := s.run(ctx, "project", "approve", "--fingerprint", fp, "--version", strconv.Itoa(n), slug); err != nil {
		return "", fmt.Errorf("registered %s, but approving it failed: %w; run 'rapt project approve %s'", slug, err, slug)
	}
	return "rapt: registered and approved " + slug + ", your own project.", nil
}

// ownOnly reports whether the project slug, as the hub has it now, has no
// card in use and no pending version by a key other than mine (alone),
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
	return n, alone, len(p.Versions) > 0 && !base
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
