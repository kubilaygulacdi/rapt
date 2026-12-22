package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/ccgate"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/integration"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/projects"
	"github.com/kubilaygulacdi/rapt/internal/term"
	"github.com/kubilaygulacdi/rapt/internal/tui/app"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
	"github.com/kubilaygulacdi/rapt/internal/wake"
)

func uiCmd() *command {
	var cwd, notify string
	return &command{
		name:  "ui",
		args:  "[-- <cmd> [args...]]",
		short: "Open the workspace: tabs of split panes running your shell",
		long: `Open rapt's full-screen workspace: a sidebar with your inbox, then tabs of
split panes, one tab per project. 'rapt' alone, in a terminal, does the
same. A new pane runs your $SHELL (else /bin/sh; on Windows $SHELL if it
names a program, as Git Bash sets it, else pwsh, Windows PowerShell or
%ComSpec%); rapt ui -- <cmd> runs <cmd> instead. Use it as any terminal,
and run your agent there.

'claude' typed in a pane gets rapt's MCP tools and rapt's deny rules and
sandbox for that process only (--mcp-config and --settings): nothing to
install, and your Claude settings, shell files and PATH elsewhere are not
touched. A directory of rapt's goes first on the panes' PATH, and bash,
zsh and fish, on Windows Git Bash, PowerShell and cmd (also as rapt ui --
<shell>), put it first again after your startup files. On Windows its
claude is rapt itself as claude.exe, which starts Claude Code's own
claude.exe; npm's claude.cmd can't pass rapt's arguments intact and is not
used. Nor is a claude inside the repo or a temp directory, which the agent
could replace; the status bar then says so, as it does when there is no
claude at all. A pane whose claude runs without rapt's rules anyway (an
alias, exec <shell>, a PATH hook) says so in its title. Windows has no
foreground job: there rapt looks at all the pane's shell started, and a
claude has the rules when rapt's claude.exe started it. The mark sees only
what a process shows: a claude wrapper planted where a PATH hook finds it
can run first and then start rapt's claude unseen, as in any terminal with
that hook. The sandbox is used where it works; 'rapt integration status'
says whether it runs. A line in the status bar says so once only where
rapt's deny rules don't fully hold.
Each pane's RAPT_PANE is <tab>:<pane>, two numbers unique in this
workspace. Its claude also gets a hook, 'rapt wake', through which rapt can
wake that session when something arrives for it.

When a newer rapt is out, it asks first whether to update: Update now does
what 'rapt update' does, then opens the new one; Later asks again next time.
RAPT_NO_UPDATE_CHECK=1 turns the check off. Once rapt was updated while the
workspace is open, its status bar says so until you quit and open it again.

` + app.Help,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&cwd, "cwd", "", "open the first tab in `dir` (default: the current directory)")
			fs.StringVar(&notify, "notify", "on", "`on`: play rapt's chime (the terminal's bell where no player works) and raise a desktop notification when something new needs you; off: don't")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			if notify != "on" && notify != "off" {
				return usageError{fmt.Sprintf("--notify is on or off, not %q", notify)}
			}
			in, ok := env.Stdin.(*os.File)
			if !ok || !interactive(env) {
				return errors.New("needs an interactive terminal")
			}
			newest := lookNow(ctx, env)
			own := standingNow(newest)
			if cwd == "" {
				var err error
				if cwd, err = env.Getwd(); err != nil {
					return fmt.Errorf("get working directory: %w", err)
				}
			}
			exe, err := os.Executable()
			if err != nil {
				return fmt.Errorf("find the rapt binary: %w", err)
			}
			cols, rows := term.Size(in)
			// The inbox in the sidebar is the one 'rapt inbox --tui' runs,
			// with its gate on the terminal this process is the foreground
			// job of.
			term, err := terminal(env, "ui", "the inbox", "", "Nothing was sent")
			if err != nil {
				return err
			}
			defer term.Close()
			p, err := config.Resolve(env.Getenv)
			if err != nil {
				return fmt.Errorf("resolve paths: %w", err)
			}
			warn := ""
			c, err := claudeAt(ctx, env, "project", cwd)
			if err != nil {
				warn = fmt.Sprintf("rapt's rules for Claude could not be set (%v): reduced protection", err)
			} else {
				warn = uiWarning(c)
			}
			real, why, flags, later := uiRules(runtime.GOOS, c, err, cwd, exe, env.Getenv)
			warn = strings.Join(slices.DeleteFunc([]string{warn, why, rerunSetup(ctx, env, cwd)}, func(s string) bool { return s == "" }), " · ")
			// Not in a pane of rapt's own: the workspace around it asked.
			if env.Getenv("RAPT_PANE") == "" {
				if latest := newest.newer(); latest != "" {
					switch exe, err := offerUpdate(ctx, env, term, latest); {
					case err != nil:
						return err
					case exe != "":
						term.Close()
						return openUpdated(env, exe, cwd, notify, args)
					}
				}
			}
			ctx, stop := signal.NotifyContext(ctx, os.Interrupt) // again: stoppable took it from main
			defer stop()
			sh, err := newShim(runtime.GOOS, p.Data, os.Getuid(), exe, real, flags) // nil flags: its claude waits for finish
			if err != nil {
				return err
			}
			defer sh.remove() // after the panes stop
			// flags, once known
			var known atomic.Pointer[[]string]
			if flags != nil {
				known.Store(&flags)
			} else {
				go func() {
					f := later()
					known.Store(&f)
					_ = sh.finish(exe, real, f) // else its claude gives up, saying so
				}()
			}
			now := func() []string {
				if f := known.Load(); f != nil {
					return *f
				}
				return nil
			}
			argv, penv := sh.start(paneArgv(args, sh.claude()), paneShell(runtime.GOOS, env.Getenv), env.Environ())
			pinned, _ := filepath.EvalSymlinks(real) // "" for none
			// What arrives for the person's own claude sessions goes to them
			// (an answer, a reply to a document, a document they gave).
			var a *app.App
			d := tuiDeps(env, term)
			d.Peek = own.peeks(d.Peek)
			claudes := func() []string {
				if a == nil {
					return nil
				}
				return a.Claudes()
			}
			d.Answer = sessionAnswer(env, sh.dir, claudes)
			d.Attend = sessionAttend(env, sh.dir, claudes)
			conns := func() []app.Conn {
				if a == nil {
					return nil
				}
				return a.Connected()
			}
			picks := make(chan app.Pick, 16)
			l := newLaunchers(ctx, env, exe, sh)
			d.Hand = newHandRouter(env, sh.dir, conns, picks, func(dir string) error { _, err := l.claude(dir); return err }).route
			d.Reply = sessionReply(env, sh.dir, claudes)
			box := inbox.New(ctx, d)
			a, err = app.New(app.Config{
				Argv: argv, Dir: cwd, Env: penv, Cols: cols, Rows: rows,
				Launch:   l.argv,
				Ready:    paneReady(sh.dir, procCreated),
				Job:      claudeProc(runtime.GOOS, pinned, sh.path()),
				Projects: func() []app.Place { return places(env) },
				Picks:    picks,
				Name:     func(dir string) string { return projectName(ctx, env, dir) },
				Sidebar:  box, Warn: warn, Copy: clipboard(env),
				Notify:  map[bool]func(string) string{true: notifySeq(env.Getenv)}[notify == "on"],
				NoRules: flagsNow(bareClaude, runtime.GOOS, sh.token, now, pinned, sh.path()),
				Ruled:   flagsNow(ruledClaude, runtime.GOOS, sh.token, now, pinned, sh.path()),
				Notice:  own.notice,
			})
			if err != nil {
				box.Close()
				return err
			}
			defer a.Close() // the panes, and the inbox with its agents, at once
			if _, err := tea.NewProgram(a, tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(env.Stdout)).Run(); err != nil {
				return fmt.Errorf("run the workspace: %w", err)
			}
			if env.Getenv("RAPT_PANE") == "" {
				if l := own.parting(exe); l != "" {
					fmt.Fprintln(env.Stdout, l)
				}
			}
			return nil
		},
	}
}

// rerunSetup is integration.RerunSetup while the user-scope install still
// holds the sandbox an earlier rapt turned on for every session, for a
// person who doesn't run 'rapt setup' again; "" otherwise.
func rerunSetup(ctx context.Context, env Env, dir string) string {
	if u, err := claudeAt(ctx, env, "user", dir); err == nil && u.Unboxes() {
		return integration.RerunSetup
	}
	return ""
}

// uiRules is what rapt ui's shim runs (real, else why there is none, as
// paneClaude says) and its flags, for c, rapt ui's Claude in cwd (cerr:
// claudeAt's error). rapt's rules go in the flags only for a claude the
// shim runs; on Linux and macOS they also take the guard on .claude
// (claudeGuard), whose walk below the repo's top can take a second in a
// large tree. There flags is nil and later makes them, for the shim to
// finish in the background: rapt ui draws at once, and its claude waits
// for them; with no system sleep for it to wait with (sleepBin), flags
// come at once, walked before the first frame. Where no claude can run,
// nothing walks.
func uiRules(goos string, c integration.Claude, cerr error, cwd, exe string, getenv func(string) string) (real, why string, flags []string, later func() []string) {
	real, why = paneClaude(goos, c, cwd, getenv("PATH"), getenv)
	switch {
	case real == "" || cerr != nil:
		return real, why, claudeFlags(exe, ""), nil
	case goos == "windows": // no sandbox there to hold the guard
		return real, why, claudeFlags(exe, c.Session()), nil
	}
	later = func() []string {
		c.Guard = claudeGuard(goos, c.Root, slices.Compact([]string{c.Root, c.Cwd}))
		return claudeFlags(exe, c.Session())
	}
	if sleepBin() == "" { // nothing the waiting claude could wait with: before the first frame, as before
		return real, why, later(), nil
	}
	return real, why, nil, later
}

// flagsNow is job, bareClaude or ruledClaude, with the flags flags gives
// at each call: rapt ui's are known once its shim finished (uiRules).
func flagsNow(job func(goos, token string, flags []string, exe, shim string) func([]term.Proc) bool, goos, token string, flags func() []string, exe, shim string) func([]term.Proc) bool {
	return func(fg []term.Proc) bool { return job(goos, token, flags(), exe, shim)(fg) }
}

// uiWarning is the one line 'rapt ui' shows once, at start, when rapt's
// deny rules don't fully hold for its Claude panes; "" when they do.
// Claude Code's sandbox, running, weakened or missing, gets no line here:
// 'rapt integration status' and the README's known limits tell about it.
// Claude starts either way.
func uiWarning(c integration.Claude) string {
	if len(c.Rules()) > 0 {
		return integration.Weakened
	}
	return ""
}

// paneClaude is the claude the panes' shim runs: the first on path (as
// goos finds it, realClaude), unless the agent could replace it there (in
// the repo, the working directory, a temp directory, /dev/shm or
// $XDG_RUNTIME_DIR); then none. why is the line that says so, also when
// there is none at all or realClaude refuses it. c is rapt ui's Claude;
// zero when claudeAt failed, the check then takes cwd as the repo.
func paneClaude(goos string, c integration.Claude, cwd, path string, getenv func(string) string) (real, why string) {
	if c.Cwd == "" {
		c.Root, c.Cwd, c.Temp = cwd, cwd, tempDirs()
	}
	c.Temp = append(slices.Clone(c.Temp), "/dev/shm")
	if d := getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(d) {
		c.Temp = append(c.Temp, d)
	}
	real, err := realClaude(goos, path, getenv("PATHEXT"))
	switch w := c.Writable(real); {
	case err != nil:
		return "", err.Error()
	case real == "":
		return "", "no claude on PATH, so rapt's panes have none with rapt's tools: install Claude Code, then restart rapt ui"
	case w != "":
		return "", fmt.Sprintf("claude at %s is %s, where the agent could replace it: rapt's panes don't run it with rapt's tools", real, w)
	}
	// The shim execs real as it is spelled, so each symlink on the way to
	// the binary, and each directory of one, must be out of the agent's
	// reach too: the agent could swap a link it can write.
	for _, l := range linkChain(real) {
		for d := filepath.Dir(l); ; d = filepath.Dir(d) {
			if w := c.Writable(d); w != "" {
				return "", fmt.Sprintf("claude at %s leads through %s, %s, where the agent could replace it: rapt's panes don't run it with rapt's tools", real, l, w)
			}
			if d == filepath.Dir(d) {
				break
			}
		}
	}
	return real, ""
}

// linkChain is p and each path the symlinks from it lead to, in turn, up
// to the first that is no symlink (at most 40).
func linkChain(p string) []string {
	chain := []string{p}
	for range 40 {
		st, err := os.Lstat(p)
		if err != nil || st.Mode()&os.ModeSymlink == 0 {
			break
		}
		to, err := os.Readlink(p)
		if err != nil {
			break
		}
		if !filepath.IsAbs(to) {
			dir := filepath.Dir(p)
			if r, err := filepath.EvalSymlinks(dir); err == nil {
				dir = r
			}
			to = filepath.Join(dir, to)
		}
		p = filepath.Clean(to)
		chain = append(chain, p)
	}
	return chain
}

// interpreters run a script named claude: Claude Code from npm, or an
// agent's own planted where a PATH hook finds it.
var interpreters = []string{"node", "bun", "deno", "sh", "bash", "dash", "zsh"}

// bareClaude reports whether fg, a pane's foreground job, runs claude
// without rapt's rules, as goos tells (on Windows bareWindows). A process
// is claude when it is named claude, runs exe (the binary the shim pinned)
// or is a claude script run by node, bun, deno or a shell. It has the rules
// when its environment holds token as RAPT_SHIM, which only the shim's exec
// sets; only where the environment can't be read, when its argv holds
// every one of flags (npm's claude wipes its argv). A claude with the rules
// covers the job: the rest run in its sandbox. shim, the claude script
// about to exec, has them.
func bareClaude(goos, token string, flags []string, exe, shim string) func([]term.Proc) bool {
	job := claudeJob(goos, token, flags, exe, shim)
	return func(fg []term.Proc) bool { bare, _ := job(fg); return bare }
}

// ruledClaude reports whether fg, a pane's foreground job, runs claude with
// rapt's rules, as bareClaude tells them: a session rapt ui may wake.
func ruledClaude(goos, token string, flags []string, exe, shim string) func([]term.Proc) bool {
	job := claudeJob(goos, token, flags, exe, shim)
	return func(fg []term.Proc) bool { bare, ruled := job(fg); return ruled && !bare }
}

// claudeJob is bareClaude's check: whether fg runs claude without rapt's
// rules (bare) and whether with them (ruled).
func claudeJob(goos, token string, flags []string, exe, shim string) func([]term.Proc) (bare, ruled bool) {
	if goos == "windows" {
		return bareWindows(exe, shim)
	}
	return func(fg []term.Proc) (bool, bool) {
		bare := false
		for _, p := range fg {
			a, argv0 := p.Argv, ""
			if len(a) > 0 { // nil if unreadable
				argv0 = a[0]
			}
			named := argv0 != "" && filepath.Base(argv0) == "claude" || exe != "" && p.Exe == exe
			script := len(a) > 1 && slices.Contains(interpreters, filepath.Base(a[0])) &&
				(filepath.Base(a[1]) == "claude" || strings.HasSuffix(a[1], "/claude-code/cli.js"))
			ruled := slices.Contains(p.Env, "RAPT_SHIM="+token) || // flags none: not known yet, so no argv has them
				p.Env == nil && len(flags) > 0 && !slices.ContainsFunc(flags, func(f string) bool { return !slices.Contains(a, f) })
			switch {
			case script && isShim(goos, shim, a[1]), (named || script) && ruled:
				return false, true
			case named || script:
				bare = true
			}
		}
		return bare, false
	}
}

// bareWindows is bareClaude on Windows, where fg is the pane's whole
// process tree (term.Session.Foreground) and no environment can be read.
// A process is claude as winClaude tells. It has rapt's rules when this
// workspace's shim, the process running the claude.exe at shim, started it
// or one of its ancestors: claude's own tool runs have them too. Each
// parent must be created no later than its child, so a process that took
// a gone shim's PID later can't pass for it.
func bareWindows(exe, shim string) func([]term.Proc) (bare, ruled bool) {
	return func(fg []term.Proc) (bare, ruled bool) {
		byPID := map[int]term.Proc{}
		for _, p := range fg {
			byPID[p.PID] = p
		}
		isShim := func(p term.Proc) bool { return isShim("windows", shim, p.Exe) }
		ruledBy := func(p term.Proc) bool {
			for range fg { // no chain is longer; PIDs reused in a cycle end here
				q, ok := byPID[p.Parent]
				if !ok || q.Started.IsZero() || q.Started.After(p.Started) {
					return false
				}
				if isShim(q) {
					return true
				}
				p = q
			}
			return false
		}
		for _, p := range fg {
			switch {
			case winClaude(p, exe) && !isShim(p) && !ruledBy(p):
				return true, false
			case winClaude(p, exe):
				ruled = true
			}
		}
		return false, ruled
	}
}

// isShim reports whether p is the workspace's claude whose path is shim, or
// one of its launchers' (launchers.claude): the same name in a directory of
// shim's directory's launch. On Windows names compare without regard to
// case.
func isShim(goos, shim, p string) bool {
	if shim == "" || p == "" {
		return false
	}
	eq := func(a, b string) bool { return a == b }
	if goos == "windows" {
		eq = strings.EqualFold
	}
	launch := filepath.Join(filepath.Dir(shim), "launch")
	return eq(p, shim) || eq(filepath.Base(p), filepath.Base(shim)) && eq(filepath.Dir(filepath.Dir(p)), launch)
}

// winClaude reports whether p is claude on Windows: its executable or
// argv[0] is claude(.exe), it runs exe, or node, bun, deno or a shell runs
// a script named claude in it or npm's …\claude-code\cli.js. Names compare
// without regard to case, paths with \ or /.
func winClaude(p term.Proc, exe string) bool {
	name := func(path string) string { // base name, lower case, without .exe
		return strings.TrimSuffix(strings.ToLower(path[strings.LastIndexAny(path, `\/`)+1:]), ".exe")
	}
	argv0, script := "", ""
	if len(p.Argv) > 0 {
		argv0 = p.Argv[0]
	}
	if len(p.Argv) > 1 {
		script = strings.ToLower(strings.ReplaceAll(p.Argv[1], `\`, "/"))
	}
	if name(p.Exe) == "claude" || name(argv0) == "claude" || exe != "" && strings.EqualFold(p.Exe, exe) {
		return true
	}
	return (slices.Contains(interpreters, name(p.Exe)) || slices.Contains(interpreters, name(argv0))) &&
		(name(script) == "claude" || strings.HasSuffix(script, "/claude-code/cli.js"))
}

// claudeFlags give a claude this rapt binary's MCP server, its settings,
// rapt's rules (integration.Claude.Session, "" for none) with rapt wake's
// hooks (wakeSettings), inline, for that process only. The --flag=value
// form keeps the variadic flag from taking claude's later arguments as more
// configs. A second --settings the person gives claude replaces these, as
// Claude Code 2.1.328 does.
func claudeFlags(exe, settings string) []string {
	type server struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	cfg, _ := json.Marshal(map[string]map[string]server{"mcpServers": {"rapt": {exe, []string{"mcp", "--pane"}}}})
	return []string{"--mcp-config=" + string(cfg), "--settings=" + wakeSettings(exe, settings)}
}

// paneArgv is args, with claude as the shim's claude, which gives it
// rapt's rules as when it is typed in a pane; as it is if the shim has
// none. Empty args stay empty: the pane runs the shell (shim.start).
func paneArgv(args []string, shim string) []string {
	argv := slices.Clone(args)
	if len(argv) > 0 && filepath.Base(argv[0]) == "claude" && shim != "" {
		argv[0] = shim
	}
	return argv
}

// clipboard puts text on the system clipboard: on Windows through its API
// (setClipboard), elsewhere with the first of wl-copy (Wayland), xclip or
// xsel (X11) and pbcopy (macOS) on PATH that takes it. rapt ui also writes
// OSC 52, so none at all is fine.
func clipboard(env Env) func(string) {
	if runtime.GOOS == "windows" {
		return func(text string) { _ = setClipboard(text) }
	}
	return func(text string) {
		for _, c := range [][]string{{"wl-copy"}, {"xclip", "-selection", "clipboard"}, {"xsel", "--clipboard", "--input"}, {"pbcopy"}} {
			p := onPath(runtime.GOOS, env.Getenv("PATH"), env.Getenv("PATHEXT"), c[0], func(string) bool { return false })
			if p == "" {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			cmd := exec.CommandContext(ctx, p, c[1:]...)
			cmd.Stdin, cmd.Env = strings.NewReader(text), env.Environ()
			err := cmd.Run() // the tool forks to keep serving the clipboard
			cancel()
			if err == nil {
				return
			}
		}
	}
}

// projectName is the slug of the registered project dir is in, else the
// dir's name.
func projectName(ctx context.Context, env Env, dir string) string {
	return cmp.Or(mappedProject(ctx, env, dir), filepath.Base(dir))
}

// mappedProject is the slug of the project mapped here that dir is in, ""
// if none.
func mappedProject(ctx context.Context, env Env, dir string) string {
	if p, err := config.Resolve(env.Getenv); err == nil {
		mapped, _ := projects.LoadProjects(p)
		top, _ := repoTop(ctx, env, dir)
		for _, s := range slices.Sorted(maps.Keys(mapped)) {
			if top != "" && mapped[s].Path == top {
				return s
			}
		}
	}
	return ""
}

// sessionAnswer is rapt ui's inbox.Deps.Answer: it hands the answer at seq
// in thread, a request of mine, that just arrived to my own claude session
// waiting for it (wake.Armed, its pane's foreground job by claudes) in the
// project I asked from (the request's ref): the session of the pane that
// drafted in thread (wake.AskedFrom), else of the first pane in the layout
// with one. A request asked from no project here goes to none. It delivers the answer with delivery.Arrive, which
// refuses one the scanner flags, then wakes that session to read it with
// rapt_read. It reports whether it did; if not, the answer waits for the
// deliver screen.
func sessionAnswer(env Env, shim string, claudes func() []string) func(context.Context, string, int) bool {
	return func(ctx context.Context, thread string, seq int) bool {
		f, err := openFlow(ctx, env)
		var req message.Message
		if err == nil {
			req, _, err = delivery.Answers(f, thread)
		}
		var a flow.Msg
		var raw []byte
		if err == nil {
			a, raw, _, err = delivery.Pick(f, thread, seq)
		}
		if err != nil {
			return false
		}
		// A waiting session there, still in the project the request was
		// asked from: a new claude in another repo of the asking pane is not.
		armed := func(dir string) bool {
			return slices.Contains(claudes(), wake.Pane(dir)) && wake.Armed(dir) && req.Ref.Project != "" && mappedProject(ctx, env, wake.Root(dir)) == req.Ref.Project
		}
		dir := ""
		for _, d := range wake.AskedFrom(shim, thread) {
			if armed(d) {
				dir = d
				break
			}
		}
		for _, id := range claudes() {
			if d, ok := wake.Dir(shim, id); dir == "" && ok && armed(d) {
				dir = d
			}
		}
		if dir == "" {
			return false
		}
		e := wake.Event{Kind: wake.Answer, Thread: thread, From: a.Msg.From, Project: a.Msg.To.Project}
		if n, err := f.Numbers(); err == nil {
			e.Ref = n.Ref(n.Of(a.Path))
		}
		if _, msgs, err := f.Thread(thread); err == nil {
			if of, ok := flow.CorrectsIn(a.Msg, msgs); ok {
				e.Corrects = of.Seq
			}
		}
		// Woken first, under the deliveries' lock: nothing is recorded
		// for a session rapt could not wake.
		open := func() (*flow.Flow, error) { return openFlow(ctx, env) }
		return delivery.Arrive(open, a, raw, now(), func() error { return wake.Queue(dir, e) }) == nil
	}
}

// sessionReply is rapt ui's inbox.Deps.Reply: it hands h, a reply to my
// document that just arrived, to my own claude session that drafted in the
// thread (wake.AskedFrom), still waiting for rapt (wake.Armed, its pane's
// foreground job by claudes) and still in the project on my side, with no
// one choosing it: the session is woken with rapt's fixed words, ids only,
// and delivery.ArriveDocument records it, unless the scanner flags
// something in it. One that session read already, at its person's call
// (wake.HasRead), is left at that: no second wake, and no record of a
// delivery. Else why: "none", no project on my side, so no session
// it could be in; "gone", no such session waits; "flagged", its human
// reads it first; "" for any other failure.
func sessionReply(env Env, shim string, claudes func() []string) func(context.Context, inbox.Handover) (bool, string) {
	return func(ctx context.Context, h inbox.Handover) (bool, string) {
		if h.Mine == "" {
			return false, "none"
		}
		dir := ""
		for _, d := range wake.AskedFrom(shim, h.Thread) {
			if slices.Contains(claudes(), wake.Pane(d)) && wake.Armed(d) && mappedProject(ctx, env, wake.Root(d)) == h.Mine {
				dir = d
				break
			}
		}
		if dir == "" {
			return false, "gone"
		}
		if wake.HasRead(dir, h.Thread, h.Seq) {
			return true, ""
		}
		f, err := openFlow(ctx, env)
		var docs []flow.Msg
		if err == nil {
			docs, err = delivery.Documents(f, h.Thread)
		}
		i := slices.IndexFunc(docs, func(m flow.Msg) bool { return m.Msg.Seq == h.Seq })
		var raw []byte
		if err == nil && i >= 0 {
			raw, err = f.Hub.Read(docs[i].Path)
		}
		if err != nil || i < 0 {
			return false, ""
		}
		open := func() (*flow.Flow, error) { return openFlow(ctx, env) }
		e := wake.Event{Kind: wake.Replied, Thread: h.Thread, From: h.From, Project: h.Project, Seq: h.Seq, Ref: h.Ref}
		if err := delivery.ArriveDocument(open, h.Thread, h.Seq, h.Sum, raw, now(), func() error { return wake.Queue(dir, e) }); errors.Is(err, delivery.ErrHeld) {
			return false, "flagged"
		} else if err != nil {
			return false, ""
		}
		return true, ""
	}
}

// sessionAttend is rapt ui's inbox.Deps.Attend: it queues an attention
// event for a's thread, which waits for me in rapt, to my own claude
// session waiting for rapt (wake.Armed, its pane's foreground job by
// claudes): of the pane that drafted in the thread (wake.AskedFrom), else
// the first in the layout in the project on my side, else the first. The
// session tells me in one line; the event holds only ids. A draft a pane's
// claude made itself (wake.DraftedHere) is not told: that session tells me.
func sessionAttend(env Env, shim string, claudes func() []string) func(context.Context, inbox.Attention) {
	return func(ctx context.Context, a inbox.Attention) {
		if (a.Need == "send" || a.Need == "reply") && wake.DraftedHere(shim, a.Thread, a.Seq) {
			return
		}
		e := wake.Event{Kind: wake.Attention, Need: wake.Need(a.Need), Thread: a.Thread, From: a.Other, Project: a.Project, Ref: a.Ref}
		var mine, rest []string
		for _, id := range claudes() {
			if d, ok := wake.Dir(shim, id); ok && a.Mine != "" && wake.Root(d) != "" && mappedProject(ctx, env, wake.Root(d)) == a.Mine {
				mine = append(mine, d)
			} else if ok {
				rest = append(rest, d)
			}
		}
		for _, d := range slices.Concat(wake.AskedFrom(shim, a.Thread), mine, rest) {
			if slices.Contains(claudes(), wake.Pane(d)) && wake.Armed(d) && wake.Queue(d, e) == nil {
				return
			}
		}
	}
}

// nestedClaude is ccgate.Nested, which tests count.
var nestedClaude = ccgate.Nested

// claudeGuard is what a pane's agent may not write, so it can't add
// settings, a skill or an agent with a hook: one that runs outside the
// sandbox at claude's next start, or answers rapt_add_repo's form, used
// and deleted again between rapt's checks. It is the .claude of each of
// dirs (the directories rapt ui starts in: its working directory and its
// repo's top), every .claude below root, and, as a pattern, any .claude
// below root that is not there yet. On Linux the sandbox (bubblewrap)
// denies only paths that exist, and skips the pattern: there the .claude
// of dirs is created first (0700, if missing), and only the file tools'
// deny rule holds the pattern.
func claudeGuard(goos, root string, dirs []string) []string {
	var g []string
	for _, d := range dirs {
		p := filepath.Join(d, ".claude")
		if goos == "linux" {
			_ = os.Mkdir(p, 0o700)
		}
		g = append(g, p)
	}
	nested, _ := nestedClaude(root)
	more := append(nested, filepath.Join(root, "**", ".claude"))
	slices.Sort(more)
	for _, p := range more {
		if !slices.Contains(g, p) {
			g = append(g, p)
		}
	}
	return g
}
