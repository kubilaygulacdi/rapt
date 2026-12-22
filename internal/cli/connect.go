package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/projects"
	"github.com/kubilaygulacdi/rapt/internal/term"
	"github.com/kubilaygulacdi/rapt/internal/tui/app"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
	"github.com/kubilaygulacdi/rapt/internal/wake"
)

// A Claude in a rapt ui pane is connected when rapt can hand it a document:
// it runs with rapt's rules and hooks (the shim's claude, or a launcher's)
// and its session waits for rapt (wake.Armed) since that claude process
// started (wake.Served). The workspace shows it in the pane's title
// (app.Config.Ready, app.Config.Job). A claude without them can't get them
// while it runs: rapt opens a connected one in a new tab instead, through a
// launcher made for the folder it opens in (launchers).

// launchers make, in a workspace's shim directory, the claude of a new
// pane opened in a folder: rapt's rules for that folder (as rapt ui's own
// claude has for its working directory), rapt wake's hooks and RAPT_SHIM.
// The claude it runs is the first on PATH, checked as paneClaude checks
// it, against that folder, on its own: rapt ui started in the home folder
// can't give its panes a ~/.local/bin/claude (the agent there could
// replace it), but a new pane in a repo elsewhere can run it.
type launchers struct {
	ctx  context.Context
	env  Env
	goos string
	exe  string // rapt's binary
	sh   *shim
	mu   sync.Mutex
	made map[string]made // by folder, its launcher
	n    int             // launchers made
}

// made is a launcher: its claude, and the claude and flags it runs.
type made struct {
	path, real string
	flags      []string
}

func newLaunchers(ctx context.Context, env Env, exe string, sh *shim) *launchers {
	return &launchers{ctx: ctx, env: env, goos: runtime.GOOS, exe: exe, sh: sh, made: map[string]made{}}
}

// claude is the launcher's claude for a pane in dir; an error says why
// Claude can't run connected there: rapt's rules for it can't be made, or
// paneClaude refuses the claude on PATH there. Each call checks again, as
// the folder's repo, settings or claude may have changed since: a launcher
// made before is used again only for the same claude and flags, else a new
// one is made.
func (l *launchers) claude(dir string) (string, error) {
	if st, err := os.Stat(dir); !filepath.IsAbs(dir) || err != nil || !st.IsDir() {
		return "", fmt.Errorf("%s is not a folder here", dir)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	c, err := claudeAt(l.ctx, l.env, "project", dir)
	if err != nil {
		return "", fmt.Errorf("rapt's rules for Claude there can't be set: %w", err)
	}
	real, why := paneClaude(l.goos, c, dir, l.env.Getenv("PATH"), l.env.Getenv)
	if real == "" { // before the guard's walk, which only a claude uses
		return "", errors.New(why)
	}
	if l.goos != "windows" { // no sandbox there to hold it
		c.Guard = claudeGuard(l.goos, c.Root, slices.Compact([]string{c.Root, c.Cwd}))
	}
	flags := claudeFlags(l.exe, c.Session())
	if m, ok := l.made[dir]; ok && m.real == real && slices.Equal(m.flags, flags) {
		if _, err := os.Stat(m.path); err == nil {
			return m.path, nil
		}
	}
	l.n++
	d := filepath.Join(l.sh.dir, "launch", strconv.Itoa(l.n))
	if err := os.MkdirAll(d, 0o700); err != nil {
		return "", fmt.Errorf("make a launcher: %w", err)
	}
	if err := writeClaude(l.goos, d, l.exe, real, l.sh.token, flags); err != nil {
		return "", err
	}
	// The claude 'rapt mcp' asks to validate plugins (hooksClaude), if the
	// shim has none of its own.
	if f, err := os.OpenFile(filepath.Join(l.sh.dir, shimClaude), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		_, _ = f.WriteString(real + "\n")
		f.Close()
	}
	p := filepath.Join(d, "claude")
	if l.goos == "windows" {
		p += ".exe"
	}
	l.made[dir] = made{p, real, flags}
	return p, nil
}

// argv is app.Config.Launch: the launcher's claude for dir; with resume,
// claude's own conversation picker first (--resume), whose choice goes on
// as a new session (--fork-session), so the old one stays as it is.
func (l *launchers) argv(dir string, resume bool) ([]string, error) {
	p, err := l.claude(dir)
	if err != nil {
		return nil, err
	}
	if resume {
		return []string{p, "--resume", "--fork-session"}, nil
	}
	return []string{p}, nil
}

// claudeProc is app.Config.Job: the folder the first claude among fg, a
// pane's foreground processes, runs in (its PWD, absolute; "" if it can't
// tell, as on Windows) and its PID.
func claudeProc(goos, exe, shim string) func([]term.Proc) (string, int) {
	return func(fg []term.Proc) (string, int) {
		for _, p := range fg {
			if !isClaude(goos, exe, shim, p) {
				continue
			}
			dir := ""
			for _, kv := range p.Env {
				if v, ok := strings.CutPrefix(kv, "PWD="); ok && filepath.IsAbs(v) {
					dir = v
				}
			}
			return dir, p.PID
		}
		return "", 0
	}
}

// isClaude reports whether p is claude, as claudeJob tells one.
func isClaude(goos, exe, shim string, p term.Proc) bool {
	if goos == "windows" {
		return winClaude(p, exe) || isShim(goos, shim, p.Exe)
	}
	a, argv0 := p.Argv, ""
	if len(a) > 0 {
		argv0 = a[0]
	}
	named := argv0 != "" && filepath.Base(argv0) == "claude" || exe != "" && p.Exe == exe
	script := len(a) > 1 && slices.Contains(interpreters, filepath.Base(a[0])) &&
		(filepath.Base(a[1]) == "claude" || strings.HasSuffix(a[1], "/claude-code/cli.js"))
	return named || script
}

// paneReady is app.Config.Ready: whether the session of claude process pid
// in the pane waits for rapt now, recorded since that process started, so
// a watcher an earlier claude of the pane left for a moment does not count.
// Where the start can't be told, armed alone counts.
func paneReady(shim string, created func(int) (time.Time, bool)) func(string, int) bool {
	return func(pane string, pid int) bool {
		dir, ok := wake.Dir(shim, pane)
		if !ok || !wake.Armed(dir) {
			return false
		}
		start, known := time.Time{}, false
		if pid > 0 {
			start, known = created(pid)
		}
		// a file system may keep whole seconds only
		return !known || !wake.Served(dir).Before(start.Truncate(time.Second))
	}
}

// places is app.Config.Projects: the person's registered projects with a
// folder on this machine, by slug.
func places(env Env) []app.Place {
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return nil
	}
	mapped, _ := projects.LoadProjects(p)
	var out []app.Place
	for _, s := range slices.Sorted(maps.Keys(mapped)) {
		if st, err := os.Stat(mapped[s].Path); err == nil && st.IsDir() {
			out = append(out, app.Place{Name: s, Dir: mapped[s].Path})
		}
	}
	return out
}

// pickFor is how long a choice the hand-over asks stays open, as long as
// the inbox keeps trying it.
const pickFor = 2 * time.Minute

// openWait is how long a hand-over waits for the Claude one opened in a
// folder to show in the workspace, before it may open one more there: by
// then the workspace lists it as starting (app.Conn.Starting) until it
// connects, and the hand-over waits for it so; once it is gone (closed,
// failed, its folder trust declined), a new try opens another.
const openWait = 10 * time.Second

// cancelFor is how long a cancel ends the hand-overs of its document: the
// inbox tries every 2 s, so the give it ended takes it within that; one
// left longer (the inbox gave up first, the popup expired) is forgotten,
// and a new give or Retry asks afresh.
const cancelFor = 5 * time.Second

// handRouter is rapt ui's inbox.Deps.Hand (route): it hands a document the
// person gave to their agent to one of their connected Claudes, by rapt
// wake's queue, with ids only, or says where to open one.
type handRouter struct {
	env     Env
	shim    string
	conns   func() []app.Conn      // the connected panes (app.App.Connected)
	picks   chan<- app.Pick        // asks the person in the workspace
	launch  func(dir string) error // whether a connected claude can open in dir
	places  func() []app.Place     // the registered projects to open one in
	now     func() time.Time
	mu      sync.Mutex
	asks    map[string]*handAsk  // by thread and seq: what was asked, and chosen
	opened  map[string]openedFor // by folder: the hand-over that said to open Claude there
	project func(ctx context.Context, dir string) string
}

// openedFor is the hand-over that said to open Claude in a folder, and when.
type openedFor struct {
	key string
	at  time.Time
}

// handAsk is a choice a hand-over asked the person: panes to hand it to,
// or projects to open Claude in; then what they chose.
type handAsk struct {
	at     time.Time
	sent   bool
	panes  []string    // a pane's RAPT_PANE per choice, with
	sess   []string    // the session its Claude served when asked (wake.Session), or
	places []app.Place // a project per choice
	chosen int         // -3 a project chosen before, -2 while open, -1 cancelled, else the choice
	doneAt time.Time   // when the person chose or cancelled
	// project is the project a Claude must be in ("" any), and dir its
	// folder when the person chose it
	project, dir string

	title, text string
	items       []string
}

func newHandRouter(env Env, shim string, conns func() []app.Conn, picks chan<- app.Pick, launch func(string) error) *handRouter {
	return &handRouter{env: env, shim: shim, conns: conns, picks: picks, launch: launch,
		places: func() []app.Place { return places(env) }, now: time.Now,
		asks: map[string]*handAsk{}, opened: map[string]openedFor{},
		project: func(ctx context.Context, dir string) string { return mappedProject(ctx, env, dir) }}
}

// route is inbox.Deps.Hand. It goes, in turn, to:
//
//   - the Claude the person chose for this document, checked again, in the
//     session it served when the choice was asked: if it is gone, or
//     another session took its pane, it gives up with a popup that says
//     so, and goes to no other;
//   - the one connected Claude in the project on the person's side (any,
//     if none) whose session waits for rapt (wake.Armed);
//   - with several, the one the person chooses in a popup (app.Pick), even
//     where one drafted in the thread: the person gave it by hand (a reply
//     that arrives goes by itself to that one, sessionReply);
//   - with none: if a connected one there is busy, or Claude opens there
//     for another document, it waits; else it says the project's folder to
//     open a connected Claude in, once its launcher can be made there;
//     without a project folder, the person chooses one of their registered
//     projects in a popup, and from then on, on every try, only a Claude in
//     that project takes it, and only that folder opens.
//
// It never routes to an unconnected Claude, nor opens Claude in a folder
// nobody chose. pane is the RAPT_PANE of the one that took it, audited
// document.handed_to_session; open a folder to open Claude in; "", "" still
// waiting (the person is choosing, or a Claude connects); "", "-" given up:
// the person cancelled, or nothing can take it here (a popup says why).
// Nothing of a give that ended stays: a new try starts afresh.
func (r *handRouter) route(ctx context.Context, h inbox.Handover) (pane, open string) {
	key := fmt.Sprintf("%s:%d", h.Thread, h.Seq)
	scope, dir := h.Mine, ""
	r.mu.Lock()
	for k, a := range r.asks {
		if r.now().Sub(a.at) > 2*pickFor || a.chosen == -1 && r.now().Sub(a.doneAt) > cancelFor {
			delete(r.asks, k)
		}
	}
	for d, o := range r.opened {
		if r.now().Sub(o.at) >= openWait {
			delete(r.opened, d)
		}
	}
	a := r.asks[key]
	var chosen int
	var sent bool
	if a != nil {
		chosen, sent = a.chosen, a.sent
		if chosen == -1 { // cancelled: given up, and forgotten
			delete(r.asks, key)
		}
	}
	r.mu.Unlock()
	if a != nil {
		switch {
		case chosen == -1:
			return "", "-"
		case !sent:
			r.send(key, a)
			return "", ""
		case chosen == -2:
			return "", ""
		case a.panes != nil: // that Claude, in the session it had when asked
			p, sess := a.panes[chosen], a.sess[chosen]
			q, _ := wake.Dir(r.shim, p)
			switch {
			case wake.Session(q) != sess:
			case r.ready(ctx, p, a.project) != "":
				return r.to(h, p, sess)
			case r.connected(ctx, p, a.project):
				return "", "" // busy: its session waits for rapt again soon
			}
			return r.refuse(key, "The Claude you chose for it is gone, or another session took its pane. Give it to your agent again to choose.")
		case a.places != nil: // a project chosen: from now on, in it only
			pl := a.places[chosen]
			r.mu.Lock()
			r.asks[key] = &handAsk{at: a.at, sent: true, chosen: -3, project: pl.Name, dir: pl.Dir}
			r.mu.Unlock()
			scope, dir = pl.Name, pl.Dir
		default: // in the project chosen
			scope, dir = a.project, a.dir
		}
	}
	if pane, open, ok := r.pick(ctx, h, scope, dir, key); ok {
		return pane, open
	}
	if dir != "" {
		return r.openIn(key, dir)
	}
	if scope != "" {
		if p, err := config.Resolve(r.env.Getenv); err == nil {
			if mapped, err := projects.LoadProjects(p); err == nil && mapped[scope].Path != "" {
				return r.openIn(key, mapped[scope].Path)
			}
		}
	}
	// No folder of the person's project here: they choose a project.
	var ok []app.Place
	for _, pl := range r.places() {
		if r.launch(pl.Dir) == nil {
			ok = append(ok, pl)
		}
	}
	if len(ok) == 0 {
		return r.refuse(key, "No connected Claude can take it, and none of your registered projects has a folder here where one can open. Start claude in a pane of your project, then give it again.")
	}
	r.ask(key, &handAsk{places: ok}, "Give to agent · choose a project",
		"No Claude is connected for this document. Open one in which project?", labels(ok))
	return "", ""
}

// pick hands h to a connected Claude in project (any, if ""), as route
// says; dir is the folder of the project the person chose, kept with a
// choice of Claude it asks. ok is false when none can take it and none is
// busy or starting there, so a Claude may open.
func (r *handRouter) pick(ctx context.Context, h inbox.Handover, project, dir, key string) (pane, open string, ok bool) {
	var ready, busy []app.Conn
	for _, c := range r.conns() {
		switch {
		case c.Starting: // its folder trust prompt, or its first seconds
			if project == "" || r.project(ctx, c.Dir) == project {
				busy = append(busy, c)
			}
		case r.ready(ctx, c.Pane, project) != "":
			ready = append(ready, c)
		case r.connected(ctx, c.Pane, project):
			busy = append(busy, c)
		}
	}
	switch {
	case len(ready) == 1:
		q, _ := wake.Dir(r.shim, ready[0].Pane)
		pane, open = r.to(h, ready[0].Pane, wake.Session(q))
		return pane, open, true
	case len(ready) > 1:
		a := &handAsk{project: project, dir: dir}
		var items []string
		for _, c := range ready {
			q, _ := wake.Dir(r.shim, c.Pane)
			a.panes, a.sess = append(a.panes, c.Pane), append(a.sess, wake.Session(q))
			items = append(items, c.Where+" · Claude in "+cmp.Or(r.project(ctx, wake.Root(q)), "a folder"))
		}
		r.ask(key, a, "Give to agent · choose a Claude", "More than one connected Claude can take it. Which one?", items)
		return "", "", true
	case len(busy) > 0:
		return "", "", true // busy or starting: its session waits for rapt soon
	}
	return "", "", false
}

// connected reports whether the pane's Claude is connected (not merely
// starting) and in project (any, if ""), its session waiting for rapt now
// or not: busy in a turn.
func (r *handRouter) connected(ctx context.Context, pane, project string) bool {
	if !slices.ContainsFunc(r.conns(), func(c app.Conn) bool { return c.Pane == pane && !c.Starting }) {
		return false
	}
	dir, ok := wake.Dir(r.shim, pane)
	return ok && (project == "" || r.project(ctx, wake.Root(dir)) == project)
}

// ready is the queue of the pane's Claude if it is connected, in project
// (any, if ""), and its session waits for rapt now; "" if not.
func (r *handRouter) ready(ctx context.Context, pane, project string) string {
	dir, _ := wake.Dir(r.shim, pane)
	if !r.connected(ctx, pane, project) || !wake.Armed(dir) {
		return ""
	}
	return dir
}

// to queues h for the pane's Claude session sess (wake.Session; a later
// session of the pane never sees it), audited; if that fails, still
// waiting.
func (r *handRouter) to(h inbox.Handover, pane, sess string) (string, string) {
	dir, _ := wake.Dir(r.shim, pane)
	e := wake.Event{Kind: wake.Document, Thread: h.Thread, From: h.From, Project: h.Project, Seq: h.Seq, By: h.By, Also: h.Before(), Ref: h.Ref, Refs: h.Refs(), Session: sess}
	if wake.Queue(dir, e) != nil {
		return "", ""
	}
	if p, err := config.Resolve(r.env.Getenv); err == nil {
		for _, d := range h.Docs() {
			_, _ = audit.New(audit.Path(p)).Append(audit.Entry{Event: audit.DocumentToSession, Thread: h.Thread, MsgID: d.ID, Path: d.Path, ContentSHA256: d.Sum,
				Detail: fmt.Sprintf("seq %d, to the claude of pane %s", d.Seq, pane)})
		}
	}
	r.mu.Lock()
	delete(r.asks, fmt.Sprintf("%s:%d", h.Thread, h.Seq))
	r.mu.Unlock()
	return pane, ""
}

// openIn says to open Claude in dir for the hand-over key, once a launcher
// can be made there; within openWait of saying so, for this hand-over or
// another, it waits for that Claude instead.
func (r *handRouter) openIn(key, dir string) (string, string) {
	if err := r.launch(dir); err != nil {
		return r.refuse(key, fmt.Sprintf("No connected Claude can take it, and Claude can't open connected in %s: %v", dir, err))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if o, ok := r.opened[dir]; ok && r.now().Sub(o.at) < openWait {
		return "", ""
	}
	r.opened[dir] = openedFor{key, r.now()}
	return "", dir
}

// refuse gives up the hand-over key, and forgets it: a popup says why.
func (r *handRouter) refuse(key, why string) (string, string) {
	r.mu.Lock()
	delete(r.asks, key)
	r.mu.Unlock()
	select {
	case r.picks <- app.Pick{Key: "hand-why:" + key, Title: "Give to agent", Text: why, Items: []app.Choice{{Label: "OK"}}}:
	default:
	}
	return "", "-"
}

// ask records a, the choice of items, for the hand-over key, and asks it.
func (r *handRouter) ask(key string, a *handAsk, title, text string, items []string) {
	a.at, a.chosen = r.now(), -2
	a.title, a.text, a.items = title, text, items
	r.mu.Lock()
	r.asks[key] = a
	r.mu.Unlock()
	r.send(key, a)
}

// send puts a's popup on the workspace's queue, unless it is full: then the
// next hand-over tries again.
func (r *handRouter) send(key string, a *handAsk) {
	p := app.Pick{Key: "hand:" + key, Title: a.title, Text: a.text, Until: a.at.Add(pickFor)}
	for i, l := range a.items {
		c := app.Choice{Label: l}
		if a.panes != nil {
			c.Pane = a.panes[i]
		}
		p.Items = append(p.Items, c)
	}
	p.Items = append(p.Items, app.Choice{Label: "Cancel"})
	n := len(a.items)
	p.Done = func(i int) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if i < 0 || i >= n {
			i = -1
		}
		a.chosen, a.doneAt = i, r.now()
	}
	select {
	case r.picks <- p:
		r.mu.Lock()
		a.sent = true
		r.mu.Unlock()
	default:
	}
}

// labels are the places' names and folders.
func labels(ps []app.Place) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Name+" · "+p.Dir)
	}
	return out
}

// procCreated is term.Created, which tells when a process started.
var procCreated = term.Created
