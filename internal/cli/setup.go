package cli

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/integration"
	"github.com/kubilaygulacdi/rapt/internal/responder"
	"github.com/kubilaygulacdi/rapt/internal/setup"
)

// setupSteps is rapt_setup's next step for this machine and the repo env
// works in: connect rapt to Claude Code (not in a rapt ui pane, whose claude
// gets rapt's rules from the pane), the identity, the hub, then, once an
// admin approved me, this repo as a project, if no project is mapped yet
// or register asks for it, unless the person said not now in this session.
// Each step but connecting runs the command a person would run, in this
// process, with no terminal and no stdin, so it does and checks exactly
// what that command does. A form's message is two short lines, as Claude
// Code shows a message's first lines only; the rest is in its first
// field's description, which it shows in full. What the agent learns is
// rapt's own short outcome, with no path, never the command's output.
type setupSteps struct {
	env  Env
	pane bool

	mu       sync.Mutex
	declined bool // the person said not now to registering this repo
}

// Next is setup.Setup's Next; register asks to register this repo.
func (s *setupSteps) Next(ctx context.Context, register bool) (*setup.Step, string, error) {
	env := s.env
	if !s.pane {
		c, done, err := connected(ctx, env)
		if err != nil {
			return nil, "", err
		}
		if !done {
			return connectStep(c), "", nil
		}
	}
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return nil, "", fmt.Errorf("resolve paths: %w", err)
	}
	id, err := identity.Load(identity.Dir(p))
	if errors.Is(err, fs.ErrNotExist) {
		return s.identityStep(ctx), "", nil
	} else if err != nil {
		return nil, "", fmt.Errorf("load identity: %w", err)
	}
	fp := id.PublicKey().Fingerprint()
	if _, err := openHub(env); errors.Is(err, hub.ErrNotJoined) {
		return s.hubStep(), "", nil
	} else if err != nil {
		return nil, "", err
	}
	g, r, err := loadTeam(ctx, env)
	if err != nil {
		return nil, "", err
	}
	team := hub.Redact(g.Config().URL)
	if in, err := g.Info(); err == nil && in.Name != "" {
		team = in.Name
	}
	if _, ok, err := r.Member(id.Handle); err != nil {
		return nil, "", err
	} else if !ok {
		return nil, fmt.Sprintf("rapt: you are %s on the hub %s, and an admin approves you next: your human tells them your fingerprint, %s, in person or on a call. Call rapt_setup again once they did.",
			id.Handle, team, fp), nil
	}
	done := fmt.Sprintf("rapt is set up: you are %s on the hub %s.", id.Handle, team)
	projects, err := responder.LoadProjects(p)
	if err != nil {
		return nil, "", err
	}
	top := ""
	if env.Getwd != nil {
		if wd, err := env.Getwd(); err == nil {
			top, _ = repoTop(ctx, env, wd)
		}
	}
	for slug, lp := range projects {
		if top != "" && lp.Path == top {
			done += " This repo is the project " + slug
			if p, err := r.Project(slug); err == nil && p.Current == nil && r.IsAdmin(id.Handle) {
				done += ", which waits for your human's approval as an admin, in their own terminal"
			} else if err == nil && p.Current == nil {
				done += ", which an admin approves next: your human tells them your fingerprint, " + fp + ", in person or on a call"
			}
			return nil, done + ".", nil
		}
	}
	s.mu.Lock()
	declined := s.declined && !register
	s.mu.Unlock()
	switch {
	case top == "":
		return nil, done + " To let teammates' agents ask a repo of yours, start Claude Code in it and call rapt_setup there.", nil
	case !register && (len(projects) > 0 || declined):
		return nil, done + " This repo is not a rapt project. If your human wants teammates' agents to ask it, call rapt_setup with register_repo true.", nil
	}
	return s.projectStep(top), "", nil
}

// connected is rapt's install into Claude Code at user scope, and whether
// it, or the one for this repo, has nothing left to add.
func connected(ctx context.Context, env Env) (integration.Claude, bool, error) {
	c, err := claudeAt(ctx, env, "user", "")
	if err != nil {
		return c, false, err
	}
	if p, err := c.Install(); err == nil && p.Empty() {
		return c, true, nil
	}
	if pc, err := claudeAt(ctx, env, "project", ""); err == nil {
		if p, err := pc.Install(); err == nil && p.Empty() {
			return c, true, nil
		}
	}
	return c, false, nil
}

// yesNo is a form's one choice, yes first and the default, with desc, the
// detail the form's message leaves out.
func yesNo(title, desc, yes, no string) map[string]any {
	return map[string]any{"type": "object", "required": []string{"choice"}, "properties": map[string]any{
		"choice": map[string]any{"type": "string", "title": title, "description": desc, "default": "yes", "oneOf": []any{
			map[string]any{"const": "yes", "title": yes},
			map[string]any{"const": "no", "title": no},
		}},
	}}
}

func connectStep(c integration.Claude) *setup.Step {
	return &setup.Step{
		Name: "connect",
		Message: "Connect rapt to Claude Code?\n" +
			"For every session on this machine: rapt's tools, /rapt, and rules that keep agents out of rapt's files.",
		Manual: "rapt integration install claude --scope user",
		Schema: yesNo("Connect rapt to Claude Code?",
			"Your signing key will be in rapt's files. Nothing else in your Claude Code settings changes, and rapt can take it all out again.",
			"Yes, connect", "No, not now"),
		Do: func(ctx context.Context, in map[string]any) (string, error) {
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
			return "rapt: connected to Claude Code, for every session on this machine.", nil
		},
	}
}

func (s *setupSteps) identityStep(ctx context.Context) *setup.Step {
	name, handle := "", ""
	if s.env.Getwd != nil {
		if wd, err := s.env.Getwd(); err == nil {
			name, _ = repoGit(ctx, s.env, wd, "config", "user.name")
			email, _ := repoGit(ctx, s.env, wd, "config", "user.email")
			local, _, _ := strings.Cut(email, "@")
			handle = toHandle(local)
		}
	}
	return &setup.Step{
		Name: "identity",
		Message: "Create your rapt identity?\n" +
			"Teammates see your handle and name; your signing key never leaves this machine.",
		Manual: "rapt register user --handle <handle> --name \"<your name>\"",
		Schema: map[string]any{"type": "object", "required": []string{"handle", "name"}, "properties": map[string]any{
			"handle": map[string]any{"type": "string", "title": "Handle", "description": "2-32 characters from a-z, 0-9 and -, starting with a letter", "default": handle, "minLength": 2, "maxLength": 32},
			"name":   map[string]any{"type": "string", "title": "Your name", "default": name, "minLength": 1},
		}},
		Do: func(ctx context.Context, in map[string]any) (string, error) {
			h := setup.Text(in, "handle")
			if err := s.run(ctx, "register", "user", "--handle", h, "--name", setup.Text(in, "name")); err != nil {
				return "", err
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

func (s *setupSteps) hubStep() *setup.Step {
	return &setup.Step{
		Name: "hub",
		Message: "Join your team's hub, or start one?\n" +
			"The hub is a git repo your team shares, on any host.",
		Manual: "rapt hub join --admin-fingerprint <fingerprint> <url> (the line your admin sent), or rapt hub init <git-url|path>",
		Schema: map[string]any{"type": "object", "required": []string{"how", "where"}, "properties": map[string]any{
			"how": map[string]any{"type": "string", "title": "Join or start?", "default": "join",
				"description": "To join, paste the join line your admin sent you, and check the fingerprint in it with them in person or on a call. To start one, give an empty git repo's URL, or a folder to try rapt alone.",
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
				err = s.run(ctx, "hub", "join", "--admin-fingerprint", fp, url)
			}
			if err != nil {
				return "", err
			}
			return "rapt: joined the hub; an admin approves you next.", nil
		},
	}
}

// started starts a hub at where, with me as its admin: the outcome, with
// the line teammates join with, the person's to send as it is.
func (s *setupSteps) started(ctx context.Context, where string) (string, error) {
	if err := s.run(ctx, "hub", "init", where); err != nil {
		return "", err
	}
	p, err := config.Resolve(s.env.Getenv)
	if err != nil {
		return "", fmt.Errorf("resolve paths: %w", err)
	}
	id, err := identity.Load(identity.Dir(p))
	if err != nil {
		return "", fmt.Errorf("load identity: %w", err)
	}
	g, err := openHub(s.env)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("rapt: started the hub, with your human as its admin. Besides your two lines, show them this join line, as it is, to send to teammates, who check their fingerprint with them in person or on a call:\n  rapt hub join --admin-fingerprint %s %s\n",
		id.PublicKey().Fingerprint(), hub.Redact(g.Config().URL)), nil
}

// joinLine is the admin's fingerprint and the hub's URL in s, the line
// 'rapt hub init' printed for teammates: [rapt hub join]
// --admin-fingerprint SHA256:… <url>, the flag's = form too.
func joinLine(s string) (fp, url string, err error) {
	f := strings.Fields(s)
	for len(f) > 0 && (f[0] == "rapt" || f[0] == "hub" || f[0] == "join") {
		f = f[1:]
	}
	for i := 0; i < len(f); i++ {
		switch a := strings.TrimLeft(f[i], "-"); {
		case a == "admin-fingerprint" && i+1 < len(f):
			fp, i = f[i+1], i+1
		case strings.HasPrefix(a, "admin-fingerprint="):
			fp = strings.TrimPrefix(a, "admin-fingerprint=")
		case url == "" && !strings.HasPrefix(f[i], "-"):
			url = f[i]
		default:
			return "", "", errors.New("that is not the join line your admin sent: paste it whole")
		}
	}
	if fp == "" || url == "" {
		return "", "", errors.New("paste the whole join line your admin sent: it holds their fingerprint and the hub's URL")
	}
	return fp, url, nil
}

func (s *setupSteps) projectStep(top string) *setup.Step {
	return &setup.Step{
		Name: "project",
		Message: "Let teammates' agents ask this repo, " + filepath.Base(top) + "?\n" +
			"Questions come to you; nothing leaves this machine until you approve an answer.",
		Manual: "rapt register project (in this repo)",
		Schema: map[string]any{"type": "object", "required": []string{"choice"}, "properties": map[string]any{
			"choice": map[string]any{"type": "string", "title": "Register this repo?", "default": "yes",
				"description": "rapt publishes a project card to your hub: its name, your description and the repo's origin URL, without credentials. An admin approves it first.",
				"oneOf": []any{
					map[string]any{"const": "yes", "title": "Yes, register it"},
					map[string]any{"const": "no", "title": "Not this repo"},
				}},
			"slug":        map[string]any{"type": "string", "title": "Project name (slug)", "default": filepath.Base(top)},
			"description": map[string]any{"type": "string", "title": "One line on what it is"},
			"allow":       map[string]any{"type": "string", "title": "Who may ask it", "description": "team, or handles as ada,bora", "default": "team"},
		}},
		Do: func(ctx context.Context, in map[string]any) (string, error) {
			if setup.Text(in, "choice") != "yes" {
				s.mu.Lock()
				s.declined = true
				s.mu.Unlock()
				return "rapt: this repo was not registered. If your human wants it later, call rapt_setup with register_repo true.", nil
			}
			args := []string{"register", "project", "--allow", cmp.Or(setup.Text(in, "allow"), "team")}
			if v := setup.Text(in, "slug"); v != "" {
				args = append(args, "--slug", v)
			}
			if v := setup.Text(in, "description"); v != "" {
				args = append(args, "--description", v)
			}
			if err := s.run(ctx, args...); err != nil {
				return "", err
			}
			return "rapt: proposed this repo to the hub; an admin approves it next.", nil
		},
	}
}

// run runs a rapt command as a person would, in this process, with no
// terminal and no stdin (the MCP server's is the protocol). What it prints
// holds paths and commands, so the agent learns only why it failed: its
// last line, without the command's name.
func (s *setupSteps) run(ctx context.Context, args ...string) error {
	var out bytes.Buffer
	q := s.env
	q.Stdin, q.Stdout, q.Stderr = strings.NewReader(""), &out, &out
	q.IsTerminal, q.OutIsTerminal, q.TTY = nil, nil, nil
	if Run(ctx, args, q) == exitOK {
		return nil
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
	return errors.New(strings.TrimSuffix(msg, "."))
}
