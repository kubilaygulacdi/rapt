package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/projects"
	"github.com/kubilaygulacdi/rapt/internal/term"
	"github.com/kubilaygulacdi/rapt/internal/tui/app"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
	"github.com/kubilaygulacdi/rapt/internal/wake"
)

// handFixture is a workspace for the hand-over: two projects mapped here,
// panes whose Claude roots and locks the test sets, and the router.
type handFixture struct {
	t             *testing.T
	home, shim    string
	core, billing string
	locks         map[string]*os.File
	conns         []app.Conn
	picks         chan app.Pick
	refused       map[string]bool // folders the launcher refuses
	r             *handRouter
}

func newHandFixture(t *testing.T) *handFixture {
	f := &handFixture{t: t, home: t.TempDir(), locks: map[string]*os.File{}, picks: make(chan app.Pick, 16), refused: map[string]bool{}}
	f.core, f.billing = repo(t, "core-api", "https://example.com/team/core-api.git"), repo(t, "billing", "https://example.com/team/billing.git")
	paths := config.Paths{Config: filepath.Join(f.home, "config")}
	for slug, dir := range map[string]string{"core-api": f.core, "billing": f.billing} {
		if err := projects.SaveProject(paths, slug, projects.LocalProject{Path: dir, Branch: "main"}); err != nil {
			t.Fatal(err)
		}
	}
	f.shim = filepath.Join(f.home, "data", "shim", "ABCDEFGHIJKLMNOPQRSTUVWX23")
	if err := os.MkdirAll(f.shim, 0o700); err != nil {
		t.Fatal(err)
	}
	env := Env{
		Getenv: func(k string) string { return map[string]string{"RAPT_HOME": f.home}[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + f.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		},
	}
	f.r = newHandRouter(env, f.shim, func() []app.Conn { return slices.Clone(f.conns) }, f.picks, func(dir string) error {
		if f.refused[dir] {
			return errors.New("claude at /x is under " + dir + ", where the agent could replace it")
		}
		return nil
	})
	t.Cleanup(func() {
		for _, l := range f.locks {
			l.Close()
		}
	})
	return f
}

// pane gives the pane a Claude rooted in root, connected or not, whose
// session waits for rapt or not.
func (f *handFixture) pane(id, root string, connected, armed bool) {
	f.t.Helper()
	dir, _ := wake.Dir(f.shim, id)
	if l := f.locks[id]; l != nil {
		l.Close()
		delete(f.locks, id)
	}
	if armed {
		l, err := wake.Arm(dir)
		if err != nil {
			f.t.Fatal(err)
		}
		f.locks[id] = l
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := wake.SetRoot(dir, root); err != nil {
		f.t.Fatal(err)
	}
	if err := wake.SetSession(dir, "s-"+strings.Replace(id, ":", "-", 1)); err != nil {
		f.t.Fatal(err)
	}
	f.conns = slices.DeleteFunc(f.conns, func(c app.Conn) bool { return c.Pane == id })
	if connected {
		f.conns = append(f.conns, app.Conn{Pane: id, Where: "tab 1 · pane " + id + " · " + filepath.Base(root)})
	}
}

// events are the panes holding a queued event, which it removes.
func (f *handFixture) events() []string {
	var got []string
	ps, _ := filepath.Glob(filepath.Join(f.shim, ".wake", "*", "*.event"))
	for _, p := range ps {
		got = append(got, wake.Pane(filepath.Dir(p)))
		os.Remove(p)
	}
	slices.Sort(got)
	return got
}

// pick is the popup the router asked for, failing if none.
func (f *handFixture) pick() app.Pick {
	f.t.Helper()
	select {
	case p := <-f.picks:
		return p
	default:
		f.t.Fatal("no popup was asked for")
	}
	return app.Pick{}
}

func (f *handFixture) noPick() {
	f.t.Helper()
	select {
	case p := <-f.picks:
		f.t.Fatalf("an unexpected popup: %+v", p)
	default:
	}
}

func (f *handFixture) try(h inbox.Handover, pane, open string) {
	f.t.Helper()
	if p, o := f.r.route(context.Background(), h); p != pane || o != open {
		f.t.Fatalf("hand: pane %q, open %q; want %q, %q", p, o, pane, open)
	}
}

func handover(thread, mine string) inbox.Handover {
	return inbox.Handover{Thread: thread, Seq: 2, From: "ada", By: "bora", Project: "core-api", Mine: mine}
}

// TestHandRoutes: a document given to the agent goes to the one connected
// Claude of the project on the person's side whose session waits for rapt;
// never to one not connected or of another project. With two, the person
// chooses, also where one drafted in the thread. A connected one that is busy holds it
// back from opening another; with none, it says the project's folder, once
// per folder while that Claude starts, and gives up with the reason where
// Claude can't run connected.
func TestHandRoutes(t *testing.T) {
	f := newHandFixture(t)
	f.pane("1:2", f.core, true, true)
	f.pane("1:3", f.core, true, true)
	f.pane("1:4", f.billing, true, true)
	f.pane("1:5", f.core, false, true) // ruled, but not connected: an earlier claude's watcher
	d3, _ := wake.Dir(f.shim, "1:3")
	if err := wake.Asked(d3, "T-d0c5aa"); err != nil {
		t.Fatal(err)
	}
	f.try(handover("T-d0c5aa", "core-api"), "", "")
	if p := f.pick(); len(p.Items) != 3 || p.Items[0].Pane != "1:2" || p.Items[1].Pane != "1:3" {
		t.Errorf("two connected Claudes, one drafted in the thread: %+v", p)
	} else {
		p.Done(1)
	}
	f.try(handover("T-d0c5aa", "core-api"), "1:3", "")
	if got := f.events(); !slices.Equal(got, []string{"1:3"}) {
		t.Errorf("the chosen pane: events in %q", got)
	}

	f.pane("1:3", f.core, false, false) // gone
	f.try(handover("T-d0c5aa", "core-api"), "1:2", "")
	if got := f.events(); !slices.Equal(got, []string{"1:2"}) {
		t.Errorf("the one connected Claude of the project: events in %q", got)
	}

	f.pane("1:2", f.core, true, false) // connected, busy in a turn
	f.try(handover("T-b0b0aa", "core-api"), "", "")
	f.noPick()

	f.pane("1:2", f.core, false, false) // gone: open the project's folder
	f.try(handover("T-b0b0aa", "core-api"), "", f.core)
	f.try(handover("T-b0b0aa", "core-api"), "", "") // the same give, or a Retry: it waits for that Claude
	f.try(handover("T-c0c0aa", "core-api"), "", "") // so does another
	if got := f.events(); got != nil {
		t.Errorf("events in %q, want none", got)
	}

	f.refused[f.billing] = true
	f.try(handover("T-d0d0aa", "billing"), "1:4", "") // its Claude takes it all the same
	f.events()
	f.pane("1:4", f.billing, false, false)
	f.try(handover("T-d0d0aa", "billing"), "", "-")
	if p := f.pick(); !strings.Contains(p.Text, "can't open connected in "+f.billing) || len(p.Items) != 1 {
		t.Errorf("the refusal: %+v", p)
	}
	f.try(handover("T-d0d0aa", "billing"), "", "-") // a new try: the same, said again
	f.pick()

	es, err := audit.New(audit.Path(config.Paths{Data: filepath.Join(f.home, "data")})).Read()
	var got []string
	for _, e := range es {
		got = append(got, string(e.Event)+" "+e.Thread+" "+e.Detail)
	}
	if want := []string{
		"document.handed_to_session T-d0c5aa seq 2, to the claude of pane 1:3",
		"document.handed_to_session T-d0c5aa seq 2, to the claude of pane 1:2",
		"document.handed_to_session T-d0d0aa seq 2, to the claude of pane 1:4",
	}; err != nil || !slices.Equal(got, want) {
		t.Errorf("audit log %q (%v), want %q", got, err, want)
	}
}

// TestHandChooses: with several connected Claudes that can take it, the
// person chooses in a popup; the choice is checked again before the
// document is queued: a busy one is waited for, a gone one gives up with a
// popup that says so and goes to no other. A cancel gives up once: a new
// try asks again at once.
func TestHandChooses(t *testing.T) {
	f := newHandFixture(t)
	f.pane("1:2", f.core, true, true)
	f.pane("2:3", f.core, true, true)
	h := handover("T-d0c5aa", "core-api")
	f.try(h, "", "")
	p := f.pick()
	if len(p.Items) != 3 || p.Items[0].Pane != "1:2" || p.Items[1].Pane != "2:3" || p.Items[2].Label != "Cancel" ||
		p.Items[0].Label != "tab 1 · pane 1:2 · core-api · Claude in core-api" || p.Until.IsZero() {
		t.Fatalf("the popup: %+v", p)
	}
	f.try(h, "", "") // still choosing: no second popup
	f.noPick()
	p.Done(1)
	f.pane("2:3", f.core, true, false) // busy before the next try
	f.try(h, "", "")
	f.pane("2:3", f.core, false, false) // gone
	f.try(h, "", "-")
	if p := f.pick(); !strings.Contains(p.Text, "you chose for it is gone") {
		t.Errorf("the chosen one gone: %+v", p)
	}
	if got := f.events(); got != nil {
		t.Errorf("after the chosen one went: events in %q, want none", got)
	}
	f.try(h, "1:2", "") // a new try: the one left
	f.events()

	// Chosen and still there: that one, though another took the lead.
	f.pane("2:3", f.core, true, true)
	h2 := handover("T-b0b0aa", "core-api")
	f.try(h2, "", "")
	f.pick().Done(1)
	f.try(h2, "2:3", "")
	f.events()

	// Cancelled: given up, also on each try after.
	h3 := handover("T-c0c0aa", "core-api")
	f.try(h3, "", "")
	f.pick().Done(-1)
	f.try(h3, "", "-")
	f.noPick()
	f.try(h3, "", "") // Retry: asks again at once
	f.pick().Done(0)
	f.try(h3, "1:2", "")
	f.events()
	if got := f.events(); got != nil {
		t.Errorf("events in %q, want none", got)
	}
}

// TestHandUnknownProject (the critical case): a document whose thread has
// no project on the person's side, and no connected Claude: the person
// chooses one of their registered projects, the choice is kept over the
// tries, Claude opens in that folder, and only a Claude in that project
// takes it once connected. With no project folder where Claude can open,
// it gives up with the reason.
func TestHandUnknownProject(t *testing.T) {
	f := newHandFixture(t)
	f.refused[f.billing] = true // e.g. its claude is inside that repo
	h := handover("T-d0c5aa", "")
	f.try(h, "", "")
	p := f.pick()
	if len(p.Items) != 2 || !strings.HasPrefix(p.Items[0].Label, "core-api · ") || p.Items[1].Label != "Cancel" {
		t.Fatalf("the projects offered: %+v", p)
	}
	p.Done(0)
	f.try(h, "", f.core)
	f.try(h, "", "") // kept over the tries, waiting for that Claude
	f.noPick()
	f.pane("1:4", f.billing, true, true) // another project's Claude: not it
	f.try(h, "", "")
	f.pane("2:1", f.core, true, true) // the one opened, connected
	f.try(h, "2:1", "")
	if got := f.events(); !slices.Equal(got, []string{"2:1"}) {
		t.Errorf("events in %q", got)
	}

	// The project chosen holds over a choice of Claude: two of core-api,
	// one of billing; the choice offers core-api's only, and its cancel
	// forgets the project too.
	h2 := handover("T-b0b0aa", "")
	f.r.now = func() time.Time { return time.Now().Add(openWait) } // the first opened long ago
	f.pane("1:4", f.billing, false, false)
	f.pane("2:1", f.core, false, false)
	f.try(h2, "", "")
	f.pick().Done(0) // core-api
	f.try(h2, "", f.core)
	f.pane("1:4", f.billing, true, true)
	f.pane("2:1", f.core, true, true)
	f.pane("2:2", f.core, true, true)
	f.try(h2, "", "")
	p = f.pick()
	if len(p.Items) != 3 || p.Items[0].Pane != "2:1" || p.Items[1].Pane != "2:2" {
		t.Fatalf("the Claudes of the project chosen: %+v", p)
	}
	p.Done(-1)
	f.try(h2, "", "-")
	f.try(h2, "", "") // afresh: any connected Claude, three of them
	if p := f.pick(); len(p.Items) != 4 {
		t.Errorf("afresh: %+v", p)
	}

	g := newHandFixture(t)
	g.refused[g.core], g.refused[g.billing] = true, true
	g.try(handover("T-d0c5aa", ""), "", "-")
	if p := g.pick(); !strings.Contains(p.Text, "registered projects") {
		t.Errorf("no project to open in: %+v", p)
	}
}

// TestPaneReady: a pane is ready when its watcher holds the lock and was
// recorded since its claude process started; one an earlier claude left is
// not, and with no start known the lock alone counts.
func TestPaneReady(t *testing.T) {
	shim := filepath.Join(t.TempDir(), "ABCDEFGHIJKLMNOPQRSTUVWX23")
	if err := os.Mkdir(shim, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, _ := wake.Dir(shim, "1:2")
	l, err := wake.Serve(dir, t.TempDir(), "s-1")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	served := wake.Served(dir)
	for _, c := range []struct {
		name    string
		started time.Time
		known   bool
		want    bool
	}{
		{"recorded after it started", served.Add(-time.Minute), true, true},
		{"recorded before it started", served.Add(2 * time.Second), true, false},
		{"start unknown", time.Time{}, false, true},
	} {
		ready := paneReady(shim, func(int) (time.Time, bool) { return c.started, c.known })
		if got := ready("1:2", 42); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	l.Close()
	if paneReady(shim, func(int) (time.Time, bool) { return time.Time{}, false })("1:2", 42) {
		t.Error("ready without a watcher")
	}
}

// TestClaudeProc: the folder and PID of the claude among a pane's
// foreground processes.
func TestClaudeProc(t *testing.T) {
	shim := "/data/shim/T/claude"
	fg := []term.Proc{
		{Argv: []string{"bash"}, Env: []string{"PWD=/home/u"}, PID: 10},
		{Argv: []string{"/bin/sh", "/data/shim/T/launch/1/claude"}, Env: []string{"PWD=/w/core-api"}, PID: 11},
	}
	if dir, pid := claudeProc("linux", "", shim)(fg); dir != "/w/core-api" || pid != 11 {
		t.Errorf("a launcher's claude: %q %d", dir, pid)
	}
	fg = []term.Proc{{Argv: []string{"claude"}, Env: []string{"PWD=relative"}, PID: 12}}
	if dir, pid := claudeProc("linux", "", shim)(fg); dir != "" || pid != 12 {
		t.Errorf("a relative PWD: %q %d", dir, pid)
	}
	if dir, pid := claudeProc("linux", "", shim)([]term.Proc{{Argv: []string{"vim"}, PID: 3}}); dir != "" || pid != 0 {
		t.Errorf("no claude: %q %d", dir, pid)
	}
}

// TestLaunchers (the critical case): rapt ui started in the home folder,
// whose claude is ~/.local/bin/claude, a link into ~/.local/share: the
// panes there can't run it (the agent in the home folder could replace
// it), but a new pane in a repo below can, through a launcher made for that
// repo with rapt's rules, rapt wake's hooks and the workspace's RAPT_SHIM.
// It is checked again on each use: a changed repo gets a new launcher, and
// where rapt's rules can't be made, none.
func TestLaunchers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the shim is rapt's claude.exe there (TestShimWindows)")
	}
	home := realTempDir(t)
	oldTemp := tempDirs
	tempDirs = func() []string { return []string{filepath.Join(home, "tmp")} } // t.TempDir is in the real one
	t.Cleanup(func() { tempDirs = oldTemp })
	bin := fakeClaude(t, filepath.Join(home, ".local", "share", "claude", "versions", "2.1"), "real")
	link := filepath.Join(home, ".local", "bin", "claude")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil || os.Symlink(bin, link) != nil {
		t.Fatal("symlink")
	}
	core := filepath.Join(home, "src", "core-api")
	for _, args := range [][]string{{"init", "-q", "-b", "main", core}} {
		cmd := exec.Command("git", args...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	vars := map[string]string{"HOME": home, "RAPT_HOME": filepath.Join(home, "rapt"), "PATH": filepath.Dir(link) + ":/usr/bin:/bin"}
	env := Env{
		Getenv: func(k string) string { return vars[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		},
		Getwd: func() (string, error) { return home, nil },
	}
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.Data, 0o700); err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	sh, err := newShim("linux", p.Data, os.Getuid(), exe, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sh.remove)
	l := newLaunchers(context.Background(), env, exe, sh)
	l.goos = "linux"

	walks := countWalks(t)
	if _, err := l.claude(home); err == nil || !strings.Contains(err.Error(), "could replace it") {
		t.Errorf("a pane in the home folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude")); len(*walks) != 0 || !os.IsNotExist(err) {
		t.Errorf("the home folder, refused, was walked %q, its .claude made (%v)", *walks, err)
	}
	c1, err := l.claude(core)
	if !slices.Equal(*walks, []string{core}) {
		t.Errorf("walked %q, want the repo once", *walks)
	}
	if err != nil || filepath.Dir(filepath.Dir(c1)) != filepath.Join(sh.dir, "launch") || !isShim("linux", sh.path(), c1) {
		t.Fatalf("a pane in the repo: %q, %v", c1, err)
	}
	script, _ := os.ReadFile(c1)
	if s := string(script); !strings.HasPrefix(s, shimMark) || !strings.Contains(s, "export RAPT_SHIM='"+sh.token+"'") ||
		!strings.Contains(s, "exec '"+link+"' '--mcp-config=") || !strings.Contains(s, `"args":["wake"]`) || !strings.Contains(s, "src/core-api/.claude") {
		t.Errorf("the launcher:\n%s", s)
	}
	out, err := exec.Command(c1, "hi").Output()
	if lines := strings.Split(strings.TrimSpace(string(out)), "\n"); err != nil || lines[0] != "real" ||
		!strings.HasPrefix(lines[1], "--mcp-config=") || !strings.HasPrefix(lines[2], "--settings=") || lines[3] != "hi" {
		t.Errorf("running it: %q, %v", out, err)
	}
	if b, _ := os.ReadFile(filepath.Join(sh.dir, shimClaude)); string(b) != link+"\n" {
		t.Errorf("claude.path: %q", b)
	}
	if again, err := l.claude(core); again != c1 || err != nil {
		t.Errorf("again: %q, %v", again, err)
	}
	if argv, err := l.argv(core, true); err != nil || !slices.Equal(argv, []string{c1, "--resume", "--fork-session"}) {
		t.Errorf("Reconnect: %q, %v", argv, err)
	}
	// A .claude that came into the repo since: its rules change, and so
	// does the launcher.
	if err := os.MkdirAll(filepath.Join(core, "web", ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if c2, err := l.claude(core); err != nil || c2 == c1 {
		t.Errorf("after the repo changed: %q, %v", c2, err)
	}
	// rapt's rules can't be made (no home to find Claude Code's in): none.
	delete(vars, "HOME")
	if c, err := l.claude(core); err == nil || !strings.Contains(err.Error(), "rapt's rules") {
		t.Errorf("without rapt's rules: %q, %v", c, err)
	}
}

// TestLauncherRuled: a launcher's claude, about to exec the real one, is
// the workspace's claude with rapt's rules, as the shim's own is: no pane
// is marked while it starts. A claude elsewhere named so is not.
func TestLauncherRuled(t *testing.T) {
	shim := "/data/shim/T/claude"
	for _, c := range []struct {
		argv        []string
		bare, ruled bool
	}{
		{[]string{"/bin/sh", "/data/shim/T/launch/3/claude"}, false, true},
		{[]string{"/bin/sh", "/data/shim/T/claude"}, false, true},
		{[]string{"/bin/sh", "/data/shim/U/launch/3/claude"}, true, false},
		{[]string{"/bin/sh", "/data/shim/T/launch/3/other/claude"}, true, false},
	} {
		fg := []term.Proc{{Argv: c.argv, Env: []string{}}}
		if b, r := bareClaude("linux", "TOKEN", nil, "", shim)(fg), ruledClaude("linux", "TOKEN", nil, "", shim)(fg); b != c.bare || r != c.ruled {
			t.Errorf("%q: bare %v, ruled %v", c.argv, b, r)
		}
	}
	if !isShim("windows", `C:\d\shim\T\claude.exe`, `c:\D\shim\t\launch\2\CLAUDE.EXE`) && runtime.GOOS == "windows" {
		t.Error("a launcher's claude.exe on Windows")
	}
}

// TestHandSession: a choice of Claude holds for the session its pane
// served when the person was asked: another session started in that pane
// since gives up, and the document is queued for the session chosen only.
func TestHandSession(t *testing.T) {
	f := newHandFixture(t)
	f.pane("1:2", f.core, true, true)
	f.pane("1:3", f.core, true, true)
	h := handover("T-d0c5aa", "core-api")
	f.try(h, "", "")
	f.pick().Done(1)
	d3, _ := wake.Dir(f.shim, "1:3")
	if err := wake.SetSession(d3, "s-later"); err != nil { // another claude's session in that pane
		t.Fatal(err)
	}
	f.try(h, "", "-")
	if p := f.pick(); !strings.Contains(p.Text, "another session took its pane") {
		t.Errorf("a new session in the chosen pane: %+v", p)
	}
	if got := f.events(); got != nil {
		t.Errorf("events in %q, want none", got)
	}
	// Chosen, same session: the event names it.
	f.try(h, "", "")
	f.pick().Done(0)
	f.try(h, "1:2", "")
	ps, _ := filepath.Glob(filepath.Join(f.shim, ".wake", "1-2", "*.event"))
	if len(ps) != 1 {
		t.Fatalf("events %q", ps)
	}
	if b, _ := os.ReadFile(ps[0]); !strings.Contains(string(b), `"session":"s-1-2"`) {
		t.Errorf("the event: %s", b)
	}
}

// TestHandWaits (review 1, 3, 4): a hand-over waits, and opens no second
// Claude, for a connected Claude that is busy and for one that is still
// starting in the project (its folder trust prompt, its first seconds);
// once the Claude it opened is gone, a new try opens another. A cancel the
// inbox never took is forgotten after cancelFor: the next give asks again.
func TestHandWaits(t *testing.T) {
	f := newHandFixture(t)
	clock := time.Now()
	f.r.now = func() time.Time { return clock }
	h := handover("T-d0c5aa", "core-api")

	f.try(h, "", f.core) // none: open its folder
	f.conns = append(f.conns, app.Conn{Pane: "2:1", Where: "tab 2 · pane 1 of 1 · core-api", Dir: f.core, Starting: true})
	clock = clock.Add(openWait)
	f.try(h, "", "") // starting there: wait
	f.try(handover("T-b0b0aa", "core-api"), "", "")
	f.conns[0].Dir = f.billing // one starting in another project: not it
	f.try(h, "", f.core)
	f.conns = nil
	clock = clock.Add(openWait)
	f.try(h, "", f.core) // the one opened is gone: a Retry opens another
	if len(f.r.opened) != 1 {
		t.Errorf("opened %v", f.r.opened)
	}
	clock = clock.Add(openWait)
	f.pane("1:2", f.core, true, false) // connected, busy past lostAfter: still listed, so wait
	f.try(h, "", "")
	f.noPick()
	if len(f.r.opened) != 0 {
		t.Errorf("opened not pruned: %v", f.r.opened)
	}

	// A cancel the inbox never took: forgotten after cancelFor.
	f.pane("1:2", f.core, true, true)
	f.pane("1:3", f.core, true, true)
	f.try(h, "", "")
	f.pick().Done(-1)
	clock = clock.Add(cancelFor + time.Second)
	f.try(h, "", "")
	f.pick()
}

// TestHandSeveral: a hand-over of several documents is one event, naming
// each seq in order, and one audit entry per document.
func TestHandSeveral(t *testing.T) {
	f := newHandFixture(t)
	f.pane("1:2", f.core, true, true)
	h := handover("T-d0c5aa", "core-api")
	path := func(seq int) string { return fmt.Sprintf("threads/2026/T-d0c5aa/%03d-document.v1.md", seq) }
	sum := strings.Repeat("0", 64)
	h.Seq, h.Path, h.Sum, h.Ref = 7, path(7), sum, "ada 7"
	h.Also = []inbox.Doc{{Seq: 4, Path: path(4), Sum: sum, Ref: "ada 4"}, {Seq: 6, Path: path(6), Sum: sum, Ref: "ada 6"}}
	f.try(h, "1:2", "")
	dir, _ := wake.Dir(f.shim, "1:2")
	es, err := wake.Wait(context.Background(), dir, time.Millisecond, func() bool { return true })
	if err != nil || len(es) != 1 {
		t.Fatalf("events %+v, %v; want one", es, err)
	}
	check(t, "the wake", wake.Message(es), "rapt: bora gave you 3 documents other people wrote: ada 4, ada 6 and ada 7 (core-api). Read each of them now with rapt_read (document \"ada 4\", then document \"ada 6\", then document \"ada 7\").")
	log, err := audit.New(audit.Path(config.Paths{Data: filepath.Join(f.home, "data")})).Read()
	var got []string
	for _, e := range log {
		got = append(got, e.Path+" "+e.Detail)
	}
	if want := []string{path(4) + " seq 4, to the claude of pane 1:2", path(6) + " seq 6, to the claude of pane 1:2", path(7) + " seq 7, to the claude of pane 1:2"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("audited %q (%v), want %q", got, err, want)
	}
}
