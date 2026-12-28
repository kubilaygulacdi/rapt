// Package app is rapt's workspace shell, 'rapt ui': a title bar, a sidebar
// slot, tabs of split panes and a status bar, driven by the ctrl+p prefix.
// Each pane is an internal/tui/pane component on its own term.Session.
package app

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/envvar"
	"github.com/kubilaygulacdi/rapt/internal/term"
	"github.com/kubilaygulacdi/rapt/internal/tui/pane"
)

// Help is the workspace's keymap, for 'rapt help ui' and ctrl+p ?.
const Help = `ctrl+p |        split side by side
ctrl+p -        split top and bottom
ctrl+p arrows   move the focus
ctrl+p z        zoom the pane
ctrl+p x        close the pane
ctrl+p c        new tab
ctrl+p 1..9     go to tab
ctrl+p s        show or hide the sidebar
ctrl+p i        focus the inbox; esc returns to the pane
ctrl+p r        restart a crashed view
ctrl+p a        the focused pane's Claude: connected or not, reconnect
ctrl+p ?        this help
ctrl+p q        quit
ctrl+p ctrl+p   send ctrl+p

Every other key goes to the focused pane, or to the inbox
while it has the focus. A click focuses a pane or the inbox;
a click on a tab's title goes to that tab. The mouse goes
to the program in the pane. Where that program doesn't use
the mouse, and in the inbox, a drag selects text and the
release copies it. Where it does (claude, vim), Shift+drag
selects in most terminals.

A thread opens beside the panes, which stay in view; z
gives it the whole window, z or esc takes that back, and
esc closes it. An approve or deliver screen opens there too and
takes all input until it closes; ctrl+p then offers only q.
claude run in a pane gets rapt's tools: it can draft
requests but never send them; you approve in rapt's own
screens or 'rapt approve'. Its pane's title says
"Claude · ● Connected" once rapt can hand it what you give
to your agent, "Claude · ○ Disconnected" when it can't: a
click there (or ctrl+p a) explains, and opens a connected
session in a new tab; the pane stays as it is.

The inbox groups threads by where they stand for you:
NEEDS YOU (●), WAITING (○), WITH AGENT (◉), and CLOSED,
folded until you open it. Each thread is two lines: its
title, then what happens next, the other person and how
long ago; its repo is in the details. A title is bold
until you open the thread. It checks the hub every few
seconds; the status bar says what arrived.
Each heading counts its threads, NEEDS YOU (2) in yellow
while there are some. While any do, the status bar
ends in a yellow "● 2 need you" and the window's title is
"rapt (2)"; each new batch plays rapt's chime (the
terminal's bell where no player works) and each new one
raises a desktop notification where the terminal supports
one (rapt ui --notify=off: neither); claude in a pane is told
in one line when it is yours to act on in rapt. Rows go
newest first. Arrows select, enter or a click opens a row
on the reading screen, with its latest document in full; a
click, or tab and enter, opens an earlier one from its
title (▸); m or a right click opens the row's
actions: Approve or Deliver (the confirm line comes once
all of it was read), Edit (your editor, in a pane beside
these), Delete (y / n), Give to agent (a document,
to your claude of its project). A request an older rapt
asked is read-only. Once both sides have v0.2 or later,
start a new document thread.

A reply to a document claude drafted in a pane goes into
that session as it arrives, unless rapt's scanner flags
something in it. An answer to what claude asked from a pane goes
into that session as it arrives, unread by you, unless
rapt's scanner flags something in it: then deliver it
yourself. One to a request you wrote in your terminal goes
to any claude waiting in the project you asked from.`

// Sidebar is what the sidebar slot holds: a Bubble Tea v2 model that also
// takes its size and the focus, the inbox (internal/tui/inbox). The shell
// calls Init once, then SetSize with the size inside the border of the
// slot, where it draws View's content, clipped. While Wide reports true (a
// thread or a gate screen is open) the slot is wider, beside the panes,
// which stay in view: nothing covers them. It passes Update every message
// that is not input or a window size; keys and paste only while the
// sidebar has the focus or Takeover reports true (a gate screen), and then
// none reach a pane. Focus says whether the sidebar has it. The shell keeps
// the model Update returns if that is still a Sidebar. A window with no
// room for the slot beside the panes hides it, unless it takes over: then
// it gets the whole area between the bars.
//
// Mouse events come relative to the slot's inside: 0,0 is its top-left
// cell, the first of SetSize's w×h. An event off it (on its border, a bar
// or a pane) keeps its place, so X or Y may be negative or past w-1, h-1.
// While Takeover is true the sidebar gets every mouse event. Otherwise it
// gets a click or the wheel over its slot, which focuses it first; motion
// over its slot; and, while it has the focus, motion and releases
// anywhere, so a drag that leaves it ends there. A left drag also selects
// text in the slot for copying: act on the click, and let a drag be a drag.
type Sidebar interface {
	tea.Model
	SetSize(w, h int)
	Focus(bool)
	Wide() bool
	Takeover() bool
}

// Noticer is a message a sidebar's Cmd may return, such as the inbox's
// "New request from Ada: Refund webhook": the status bar shows its Notice for
// noticeFor.
type Noticer interface{ Notice() string }

// Alerter is a message a sidebar's Cmd may return when something new needs
// me, such as the inbox's "core-api: Ready: check and send": the workspace
// plays rapt's chime (the terminal's bell where no player works) and raises
// a desktop notification (Config.Notify).
type Alerter interface{ Alert() string }

// Runner is a message a sidebar's Cmd may return to run a program in a
// new pane, as the inbox runs my editor on a draft: Run is its command,
// the directory it runs in and the pane's title. The pane opens beside
// the focused one, with the focus, and closes once the program exits (or
// the pane is closed); then Done's message, with how it exited, goes to
// the sidebar, which gets the focus back.
type Runner interface {
	Run() (argv []string, dir, name string)
	Done(err error) tea.Msg
}

// Opener is a message a sidebar's Cmd may return to open Claude with
// rapt's rules (Config.Launch) in a new tab in the folder ClaudeIn names,
// as the inbox does when no Claude of a project waits for a document the
// person gave to their agent. The tab gets the focus. Without
// Config.Launch, or for "" or "-" (the hand-over gave up), nothing opens.
type Opener interface{ ClaudeIn() string }

// Focuser is a message a sidebar's Cmd may return to give the focus to the
// pane whose RAPT_PANE FocusPane names, in whichever tab it is, as the
// inbox does once it handed a document to that pane's claude. None: nothing
// changes.
type Focuser interface{ FocusPane() string }

// escTaker is a sidebar that takes Esc itself while something of its own
// is open, as the inbox's actions menu or a y/n line: Esc closes that,
// and leaves the focus where it is.
type escTaker interface{ TakesEsc() bool }

// fuller is a sidebar that may ask for the whole area between the bars
// while it has the focus, as the inbox's reading screen does for its full
// screen (z). The panes keep running at their size, out of view; what needs
// one in view takes the area back first (unfull), and Focus(false) tells
// the sidebar.
type fuller interface{ Full() bool }

// needer is a sidebar that counts what needs me, as the inbox does: while
// some row does, the status bar says "● 2 need you" and the window's title
// "rapt (2)".
type needer interface{ Needs() int }

// Config is what the workspace runs.
type Config struct {
	Argv []string // what a new pane runs
	// Launch is the command of a connected Claude, with rapt's rules and
	// hooks, to run in a new pane in dir (resume: one that first lets the
	// person choose a conversation to continue, as a new session), or why
	// there is none there: for an Opener and the connection popup. Called
	// off the UI goroutine; nil: none.
	Launch func(dir string, resume bool) ([]string, error)
	// Ready reports whether the session of the claude with rapt's rules,
	// process pid, in the pane whose RAPT_PANE it gets waits for rapt now
	// (its rapt wake hook runs, recorded since that process started): the
	// pane is then connected until that process stops. Checked with Ruled,
	// off the UI goroutine; nil: never.
	Ready func(pane string, pid int) bool
	// Job is the claude among a pane's foreground processes: the folder it
	// runs in ("" if it can't tell; the connection popup then opens a new
	// one in the tab's) and its PID (0 if unknown). Checked with NoRules;
	// nil: neither.
	Job func(fg []term.Proc) (dir string, pid int)
	// Projects are the folders of the person's registered projects where
	// a connected Claude can open, for the connection popup when the
	// pane's own folder can't have one. Called on the UI goroutine; nil:
	// none.
	Projects func() []Place
	// Picks are choices to ask the person in a popup (Pick), from any
	// goroutine; nil: none.
	Picks   <-chan Pick
	Dir     string                  // the first tab's directory
	Env     []string                // the panes' environment; each also gets RAPT_PANE
	Name    func(dir string) string // a tab's title: the project slug or the dir's name
	Sidebar Sidebar                 // nil: a placeholder
	Warn    string                  // shown in the status bar until a key
	Copy    func(text string)       // puts copied text on the clipboard besides OSC 52; nil: OSC 52 only. Runs off the UI goroutine
	// NoRules reports whether a pane's foreground processes
	// (term.Session.Foreground) run claude without rapt's rules: the pane
	// is then marked. A process's argv may be nil (unreadable, as on
	// Windows at times). Checked every pollFor, off the UI goroutine; nil:
	// never.
	NoRules func(fg []term.Proc) bool
	// Ruled reports whether a pane's foreground processes run claude with
	// rapt's rules: rapt ui may then wake that session (Claudes). Checked
	// with NoRules; nil: never.
	Ruled func(fg []term.Proc) bool
	// Cols and Rows are the window size the first pane starts at.
	Cols, Rows int
	// Notify is what the workspace writes to its terminal for an Alerter's
	// text: a desktop notification, with the bell where rapt's chime can't
	// play. Nil: nothing.
	Notify func(text string) string
	// Notice is the line about rapt itself at the status bar's end (a
	// newer one is out, or took this one's place), "" for none. It waits
	// until the line may have changed, so it runs off the UI goroutine, and
	// again after each. nil: none.
	Notice func() string
}

// tile is one pane and how its command ended.
type tile struct {
	m        *pane.Model
	s        *term.Session
	name     string
	id       string              // RAPT_PANE: "<tab>:<pane>"
	exit     string              // "" while the command runs
	bare     bool                // runs claude without rapt's rules (Config.NoRules)
	ruled    bool                // runs claude with rapt's rules (Config.Ruled)
	since    time.Time           // when it was first seen ruled, this time
	linked   bool                // its ruled claude's session waited for rapt since then (Config.Ready)
	dir      string              // the folder its claude runs in (Config.Job)
	pid      int                 // its claude's PID (Config.Job): another claude starts unconnected
	launched bool                // rapt opened it with Config.Launch: its claude may wait for the person (folder trust) before it connects
	lost     time.Time           // when its connected session last stopped waiting for rapt, zero while it waits
	done     func(error) tea.Msg // a Runner's: its pane closes when the command exits
}

// App is the workspace, a Bubble Tea model.
type App struct {
	cfg     Config
	sidebar Sidebar
	tabs    []*tab
	cur     int
	w, h    int
	side    bool // the sidebar is shown
	inbox   bool // the sidebar has the focus
	taken   bool // the sidebar's Takeover, as of the last layout
	full    bool // the sidebar has the whole area (fuller), as of the last layout
	wide    bool // the sidebar's Wide, as of the last layout
	prefix  bool // ctrl+p was pressed: the next key is a command
	help    bool
	ask     string         // a y/n question in the status bar
	yes     func() tea.Cmd // what y does
	warn    string
	held    string     // a warning the noRules line covered, until no pane is marked
	ids     int        // the last tab or pane id given out
	sel     *selection // a drag selecting text
	click   clickAt    // the last left press that could select
	note    string     // "copied N chars" or a sidebar's notice, in the status bar for noteFor or noticeFor
	notes   int        // counts notes, so a note's timer clears only it
	ruled   claudes    // the panes that run claude with rapt's rules, and the connected ones
	dlg     *dialog    // the popup that shows
	dlgs    []*dialog  // popups waiting for it to close
	notice  string     // about rapt itself (Config.Notice)
}

// noticeMsg is Config.Notice's line.
type noticeMsg string

// New starts the first tab's first pane.
func New(c Config) (*App, error) {
	a := &App{cfg: c, sidebar: c.Sidebar, w: c.Cols, h: c.Rows, side: true, warn: c.Warn}
	if a.sidebar == nil {
		a.sidebar = placeholder{}
	}
	if a.cfg.Name == nil {
		a.cfg.Name = filepath.Base
	}
	if _, err := a.newTab(c.Dir); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *App) newTab(dir string) (tea.Cmd, error) { return a.newTabArgv(dir, nil) }

// focusPane gives the focus to the pane whose RAPT_PANE is id, in its tab,
// out of the sidebar; none with it: nothing changes.
func (a *App) focusPane(id string) {
	for i, t := range a.tabs {
		for _, n := range t.root.leaves() {
			if n.p != nil && n.p.id == id {
				a.cur, t.focus, a.inbox = i, n, false
				a.relayout()
				return
			}
		}
	}
}

// newTabArgv opens a new tab in dir running argv, the new pane's command
// (Config.Argv if nil), with the focus.
func (a *App) newTabArgv(dir string, argv []string) (tea.Cmd, error) {
	a.ids++
	t := &tab{dir: dir, name: a.cfg.Name(dir), root: &node{}, id: a.ids}
	t.focus = t.root
	a.tabs = append(a.tabs, t)
	var cmd tea.Cmd
	var err error
	if argv == nil {
		cmd, err = a.start(t, t.root)
	} else {
		cmd, err = a.startArgv(t, t.root, argv, dir, filepath.Base(argv[0]))
	}
	if err != nil {
		if a.tabs = a.tabs[:len(a.tabs)-1]; len(a.tabs) > 0 {
			a.relayout() // startArgv may have taken the sidebar's full screen back
		}
		return nil, err
	}
	a.cur = len(a.tabs) - 1
	a.relayout()
	return cmd, nil
}

// start runs a new pane's command in leaf at the size the layout gives it,
// with RAPT_PANE set to "<tab>:<pane>": ids unique in this workspace, which
// stay while the pane lives.
func (a *App) start(t *tab, leaf *node) (tea.Cmd, error) {
	return a.startArgv(t, leaf, a.cfg.Argv, t.dir, filepath.Base(a.cfg.Argv[0]))
}

// startArgv is start with argv run in dir, and the pane's title name.
func (a *App) startArgv(t *tab, leaf *node, argv []string, dir, name string) (tea.Cmd, error) {
	a.unfull()
	r := a.layout(t).panes[leaf].inner()
	a.ids++
	id := fmt.Sprintf("%d:%d", t.id, a.ids)
	env := envvar.Host.Set(a.cfg.Env, "RAPT_PANE", id)
	s, err := term.Start(term.Config{Argv: argv, Dir: dir, Env: env, Cols: r.w, Rows: r.h})
	if err != nil {
		return nil, err
	}
	leaf.p = &tile{m: pane.New(s), s: s, name: name, id: id}
	return leaf.p.m.Init(), nil
}

// run opens a Runner's pane beside the focused one of the current tab,
// with the focus; if its program can't start, Done says why at once.
func (a *App) run(r Runner) tea.Cmd {
	argv, dir, name := r.Run()
	t := a.tabs[a.cur]
	leaf, old := &node{}, t.focus
	t.split(leaf, true)
	cmd, err := a.startArgv(t, leaf, argv, dir, name)
	if err != nil {
		t.remove(leaf)
		t.focus = old
		a.relayout()
		return func() tea.Msg { return r.Done(fmt.Errorf("start %s: %w", name, err)) }
	}
	leaf.p.done = r.Done
	a.inbox = false
	a.relayout()
	return cmd
}

// finish closes n, a Runner's pane whose program exited with err, gives
// the sidebar the focus back and its Done message.
func (a *App) finish(n *node, err error) tea.Cmd {
	done, s := n.p.done, n.p.s
	n.p.done = nil
	for i, t := range a.tabs {
		if !slices.Contains(t.root.leaves(), n) {
			continue
		}
		if t.remove(n) {
			a.tabs = slices.Delete(a.tabs, i, i+1)
			a.cur = max(min(a.cur, len(a.tabs)-1), 0)
		}
		break
	}
	last := len(a.tabs) == 0
	if !last {
		a.inbox = a.side
		a.relayout()
	}
	return tea.Batch(func() tea.Msg { return done(err) }, func() tea.Msg {
		s.Close()
		if last {
			return tea.QuitMsg{}
		}
		return nil
	})
}

// sideW is the sidebar slot's width: 0 while hidden, wideW while it shows
// a panel; a gate screen shows even when the sidebar was hidden.
func (a *App) sideW() int {
	switch {
	case a.full:
		return a.w
	case a.taken || a.side && a.wide:
		return wideW(a.w)
	case a.side:
		return sidebarW
	}
	return 0
}

// layout is the frame of t in the window.
func (a *App) layout(t *tab) frame { return layout(t, a.w, a.h, a.sideW(), a.taken || a.full) }

// wantsFull reports whether the sidebar has the focus and asks for the
// whole area.
func (a *App) wantsFull() bool {
	s, ok := a.sidebar.(fuller)
	return ok && a.inbox && a.side && s.Full()
}

// unfull takes the whole area back from the sidebar, before a pane starts,
// moves or shows: with none in view a new one would have no size. Its
// caller lays out again, once the pane is there.
func (a *App) unfull() {
	if a.full {
		a.full = false
		a.sidebar.Focus(false) // relayout gives it back
	}
}

// relayout sizes the sidebar and every tab's visible panes, and focuses the
// current tab's focused pane, or the sidebar: a hidden one loses the focus,
// and one that takes over keeps it.
func (a *App) relayout() {
	was := a.taken
	a.taken, a.wide, a.full = a.sidebar.Takeover(), a.sidebar.Wide(), a.wantsFull()
	if was && !a.taken {
		a.refence() // the popup shows again: input meant for the inbox screen is not for it
	}
	for i, t := range a.tabs {
		f := a.layout(t)
		for n, r := range f.panes {
			n.p.m.SetSize(r.w-2, r.h-2)
		}
		if i == a.cur && f.sidebar.w == 0 {
			a.inbox = false
		}
		for _, n := range t.root.leaves() {
			if i == a.cur && n == t.focus && !a.inbox && !a.taken {
				n.p.m.Focus()
			} else {
				n.p.m.Blur()
			}
		}
		if i == a.cur && f.sidebar.w > 0 {
			a.sidebar.SetSize(f.sidebar.w-2, f.sidebar.h-2)
		}
	}
	a.sidebar.Focus(a.inbox || a.taken)
}

func (a *App) panes() []*node {
	var out []*node
	for _, t := range a.tabs {
		out = append(out, t.root.leaves()...)
	}
	return out
}

// Init starts the panes and the sidebar.
func (a *App) Init() tea.Cmd {
	cmds := []tea.Cmd{a.sidebar.Init()}
	for _, n := range a.panes() {
		cmds = append(cmds, n.p.m.Init())
	}
	return tea.Batch(append(cmds, a.poll(), a.waitPick(), a.waitNotice())...)
}

// waitNotice waits for the next line of Config.Notice.
func (a *App) waitNotice() tea.Cmd {
	f := a.cfg.Notice
	if f == nil {
		return nil
	}
	return func() tea.Msg { return noticeMsg(f()) }
}

// pollFor is how often the panes' foreground jobs are checked.
const pollFor = time.Second

// noRules is the status line when a pane starts running claude without
// rapt's rules: what usually causes it, and how to check.
const noRules = "a pane's claude runs without rapt's rules: an alias, function, exec <shell> or PATH hook? check: type claude"

type pollMsg struct{}

// rulesMsg is, by session, what its pane's foreground job runs.
type rulesMsg map[*term.Session]job

// job is what a pane's foreground job runs: claude without rapt's rules
// (bare), with them (ruled), whose session waits for rapt now (ready), in
// the folder dir, as process pid.
type job struct {
	bare, ruled, ready bool
	dir                string
	pid                int
}

// claudes are the panes whose foreground job runs claude with rapt's
// rules, by RAPT_PANE, and the connected ones, as of the last check:
// Claudes and Connected read them from any goroutine.
type claudes struct {
	mu    sync.Mutex
	ids   []string
	conns []Conn
}

// Claudes are the RAPT_PANE ids of the panes whose foreground job ran
// claude with rapt's rules at the last check (Config.Ruled), in the
// layout's order. It is safe to call from any goroutine.
func (a *App) Claudes() []string {
	a.ruled.mu.Lock()
	defer a.ruled.mu.Unlock()
	return slices.Clone(a.ruled.ids)
}

// Connected are the panes whose Claude is connected at the last check, in
// the layout's order: their claude runs with rapt's rules, and its session
// waited for rapt (Config.Ready) since it started, also while busy; and,
// marked Starting, those whose claude with rapt's rules has not yet
// (within connectGrace, or opened by rapt). It is safe to call from any
// goroutine.
func (a *App) Connected() []Conn {
	a.ruled.mu.Lock()
	defer a.ruled.mu.Unlock()
	return slices.Clone(a.ruled.conns)
}

func (a *App) poll() tea.Cmd {
	if a.cfg.NoRules == nil {
		return nil
	}
	return tea.Tick(pollFor, func(time.Time) tea.Msg { return pollMsg{} })
}

// Update routes input to the shell (after ctrl+p) or the focused pane, and
// everything else to all panes and the sidebar. After the last pane closed
// it does nothing: the quit is on its way.
func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if len(a.tabs) == 0 {
		return a, nil
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		a.w, a.h, a.sel = msg.Width, msg.Height, nil
		a.relayout()
		return a, nil
	case noticeMsg:
		a.notice = string(msg)
		return a, a.waitNotice()
	case noteMsg:
		if int(msg) == a.notes {
			a.note = ""
		}
		return a, nil
	case Runner:
		return a, a.run(msg)
	case Focuser:
		a.focusPane(msg.FocusPane())
		return a, nil
	case Opener:
		if dir := msg.ClaudeIn(); a.cfg.Launch != nil && dir != "" && dir != "-" {
			return a, a.launch(dir, false, false)
		}
		return a, nil
	case pickMsg:
		return a, tea.Batch(a.pick(Pick(msg)), a.waitPick())
	case expireMsg:
		return a, a.expire(msg.d)
	case launchMsg:
		return a, a.launched(msg)
	case Noticer:
		return a, a.say(msg.Notice(), noticeFor)
	case Alerter:
		if a.cfg.Notify == nil {
			return a, nil
		}
		return a, tea.Raw(a.cfg.Notify(msg.Alert()))
	case tea.KeyPressMsg:
		return a, a.key(msg)
	case tea.PasteMsg:
		if a.dlg != nil && !a.taken { // a popup takes the input: nothing behind it gets it
			return a, nil
		}
		if a.inbox || a.taken {
			return a, a.toSidebar(msg)
		}
		return a, a.toFocus(msg)
	case tea.MouseMsg:
		return a, a.mouse(msg)
	case pane.ExitMsg:
		for _, n := range a.panes() {
			if n.p.s == msg.Session {
				if n.p.exit = exitStatus(msg.Err); n.p.done != nil {
					return a, a.finish(n, msg.Err)
				}
			}
		}
		return a, nil
	case pane.DroppedMsg:
		a.warn = term.ErrInputFull.Error()
		return a, nil
	case pollMsg: // check the panes there are now, off the UI goroutine
		ss, ids := map[*term.Session]string{}, []*term.Session{}
		for _, n := range a.panes() {
			ss[n.p.s], ids = n.p.id, append(ids, n.p.s)
		}
		bare, ruled, ready, which := a.cfg.NoRules, a.cfg.Ruled, a.cfg.Ready, a.cfg.Job
		return a, func() tea.Msg {
			out := rulesMsg{}
			for _, s := range ids {
				fg := s.Foreground()
				j := job{bare: bare(fg), ruled: ruled != nil && ruled(fg)}
				if (j.bare || j.ruled) && which != nil {
					j.dir, j.pid = which(fg)
				}
				j.ready = j.ruled && ready != nil && ready(ss[s], j.pid)
				out[s] = j
			}
			return out
		}
	case rulesMsg:
		a.rules(msg)
		return a, a.poll()
	}
	var cmds []tea.Cmd
	for _, n := range a.panes() {
		cmds = append(cmds, n.p.m.Update(msg))
	}
	return a, tea.Batch(append(cmds, a.toSidebar(msg))...)
}

// rules takes a check of the panes' foreground jobs: which run claude with
// rapt's rules or without, which are connected, and the status line when a
// pane starts running claude without them.
func (a *App) rules(msg rulesMsg) {
	now := time.Now()
	anyBare := false
	var ids []string
	var conns []Conn
	for i, t := range a.tabs {
		leaves := t.root.leaves()
		for k, n := range leaves {
			j, p := msg[n.p.s], n.p
			switch {
			case !j.ruled:
				p.ruled, p.linked, p.since = false, false, time.Time{}
			case !p.ruled || j.pid != p.pid: // another claude: it connects anew
				p.ruled, p.since, p.linked, p.lost = true, now, j.ready, time.Time{}
			case j.ready:
				p.linked, p.lost = true, time.Time{}
			case p.linked && p.lost.IsZero(): // a turn rapt woke it for, or its watcher gone
				p.lost = now
			}
			p.dir, p.pid = j.dir, j.pid
			if j.ruled {
				ids = append(ids, p.id)
			}
			where := fmt.Sprintf("tab %d · pane %d of %d · %s", i+1, k+1, len(leaves), t.name)
			switch {
			case p.connected():
				conns = append(conns, Conn{Pane: p.id, Where: where, Dir: cmp.Or(p.dir, t.dir)})
			case p.starting(now):
				conns = append(conns, Conn{Pane: p.id, Where: where, Dir: cmp.Or(p.dir, t.dir), Starting: true})
			}
		}
	}
	a.ruled.mu.Lock()
	a.ruled.ids, a.ruled.conns = ids, conns
	a.ruled.mu.Unlock()
	for _, n := range a.panes() {
		bare := msg[n.p.s].bare
		if bare && !n.p.bare { // once, until it changes
			if a.warn != "" && a.warn != noRules {
				a.held = a.warn // a line from the start, shown again after
			}
			a.warn = noRules
		}
		n.p.bare, anyBare = bare, anyBare || bare
	}
	if !anyBare && a.held != "" {
		a.warn, a.held = a.held, ""
	}
}

// toSidebar passes msg to the sidebar, and lays out again if it starts or
// stops taking over.
func (a *App) toSidebar(msg tea.Msg) tea.Cmd {
	sb, cmd := a.sidebar.Update(msg)
	if sb, ok := sb.(Sidebar); ok {
		a.sidebar = sb
	}
	if a.sidebar.Takeover() != a.taken || a.sidebar.Wide() != a.wide || a.wantsFull() != a.full {
		a.relayout()
	}
	return cmd
}

// exitStatus is "0", the exit code or the signal.
func exitStatus(err error) string {
	if err == nil {
		return "0"
	}
	return strings.TrimPrefix(err.Error(), "exit status ")
}

func (a *App) toFocus(msg tea.Msg) tea.Cmd { return a.tabs[a.cur].focus.p.m.Update(msg) }

func (a *App) key(msg tea.KeyPressMsg) tea.Cmd {
	k := msg.String()
	a.warn = ""
	switch {
	case a.help: // over a popup too, which shows once it closes
		a.help = false
		a.refence()
		return nil
	case a.dlg != nil && !a.taken:
		return a.dialogKey(k)
	case a.ask != "":
		yes := a.yes
		a.ask, a.yes = "", nil
		if k == "y" {
			return yes()
		}
		return nil
	case a.prefix && a.taken: // only q, which asks first
		a.prefix = false
		if k == "q" {
			a.ask, a.yes = "quit? the open inbox screen sends nothing", func() tea.Cmd { return tea.Quit }
		}
		return nil
	case a.prefix:
		a.prefix = false
		return a.command(k, msg)
	case k == "ctrl+p":
		a.prefix = true
		return nil
	case a.inbox && !a.taken && !a.wide && k == "esc" && !a.takesEsc(): // with a panel open, esc closes it
		a.inbox = false
		a.relayout()
		return nil
	case a.inbox || a.taken:
		return a.toSidebar(msg)
	}
	return a.toFocus(msg)
}

var arrows = map[string][2]int{"up": {0, -1}, "down": {0, 1}, "left": {-1, 0}, "right": {1, 0}}

// command runs the shell command for the key after ctrl+p.
func (a *App) command(k string, msg tea.KeyPressMsg) tea.Cmd {
	if k != "q" && k != "esc" {
		a.unfull()
	}
	t := a.tabs[a.cur]
	var cmd tea.Cmd
	var err error
	switch d, arrow := arrows[k]; {
	case k == "|" || k == "-":
		leaf, old := &node{}, t.focus
		t.split(leaf, k == "|")
		if cmd, err = a.start(t, leaf); err != nil {
			t.remove(leaf)
			t.focus = old
		}
	case arrow:
		if n := neighbour(a.layout(t).panes, t.root.leaves(), t.focus, d[0], d[1]); n != nil {
			t.focus = n
		}
	case k == "z":
		t.zoom = !t.zoom
	case k == "x":
		a.ask, a.yes = fmt.Sprintf("close %s?", t.focus.p.name), a.closePane
	case k == "c":
		cmd, err = a.newTab(t.dir)
	case k == "s":
		a.side, a.inbox = !a.side, false
	case k == "i":
		a.side, a.inbox = true, true
	case k == "?":
		a.help = true
	case k == "q":
		a.yes = func() tea.Cmd { return tea.Quit }
		if n := a.running(); n > 0 {
			a.ask = fmt.Sprintf("quit and stop %d running command(s)?", n)
		} else {
			return tea.Quit
		}
	case k == "r":
		t.focus.p.s.Restart()
	case k == "a":
		cmd = a.connect(t.focus)
	case k == "ctrl+p":
		a.relayout()
		return a.toFocus(msg)
	case len(k) == 1 && k >= "1" && k <= "9" && int(k[0]-'0') <= len(a.tabs):
		a.cur = int(k[0] - '1')
	}
	if err != nil {
		a.warn = err.Error()
	}
	a.relayout()
	return cmd
}

// takesEsc reports whether the sidebar takes Esc itself (escTaker).
func (a *App) takesEsc() bool {
	s, ok := a.sidebar.(escTaker)
	return ok && s.TakesEsc()
}

func (a *App) running() int {
	n := 0
	for _, l := range a.panes() {
		select {
		case <-l.p.s.Done():
		default:
			n++
		}
	}
	return n
}

// closePane removes the focused pane, then its tab if that is empty, and
// quits after the last one. The command is stopped off the UI goroutine.
func (a *App) closePane() tea.Cmd {
	t := a.tabs[a.cur]
	if t.focus.p.done != nil { // a Runner's: Done says it was closed
		return a.finish(t.focus, errors.New("its pane was closed"))
	}
	s := t.focus.p.s
	if t.remove(t.focus) {
		a.tabs = slices.Delete(a.tabs, a.cur, a.cur+1)
		a.cur = max(min(a.cur, len(a.tabs)-1), 0)
	}
	last := len(a.tabs) == 0
	if !last {
		a.relayout()
	}
	return func() tea.Msg {
		s.Close()
		if last {
			return tea.QuitMsg{}
		}
		return nil
	}
}

// Close stops every pane's command and closes the sidebar if it has a
// Close (the inbox, whose agents stop then), all at once: Windows gives a
// process about 5 s after its console window closes. Each pane stops in
// its own order (term.Session.Close).
func (a *App) Close() {
	var wg sync.WaitGroup
	for _, n := range a.panes() {
		wg.Go(n.p.s.Close)
	}
	if c, ok := a.sidebar.(interface{ Close() }); ok {
		wg.Go(c.Close)
	}
	wg.Wait()
}

var (
	dimStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	focusStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Bold(true)
	barStyle   = lipgloss.NewStyle().Reverse(true)
	alertStyle = lipgloss.NewStyle().Reverse(true).Foreground(lipgloss.Color("3"))
	needStyle  = lipgloss.NewStyle().Reverse(true).Foreground(lipgloss.Color("3")).Bold(true)
	selStyle   = lipgloss.NewStyle().Reverse(true)
)

// View draws the frame, the selection highlighted.
func (a *App) View() tea.View {
	v := tea.NewView("")
	v.AltScreen, v.WindowTitle = true, "rapt"
	if n := a.needs(); n > 0 {
		v.WindowTitle = fmt.Sprintf("rapt (%d)", n)
	}
	v.MouseMode = tea.MouseModeCellMotion
	if len(a.tabs) == 0 { // the last pane closed: quitting
		return v
	}
	if a.layout(a.tabs[a.cur]).small {
		v.Content = fmt.Sprintf("rapt ui needs a window of at least %d×%d", minW, minH)
		return v
	}
	rows := a.draw(&v)
	for y, row := range rows {
		if x0, x1 := a.sel.span(y); x0 < x1 {
			rows[y] = ansi.Cut(row, 0, x0) + selStyle.Render(ansi.Strip(ansi.Cut(row, x0, x1))) + ansi.Cut(row, x1, a.w)
		}
	}
	v.Content = strings.Join(rows, "\n")
	return v
}

// draw draws the frame's rows and sets v's mouse mode and cursor. Boxes
// tile the window, so each row is its pieces in x order.
func (a *App) draw(v *tea.View) []string {
	t := a.tabs[a.cur]
	f := a.layout(t)
	rows := make([][]piece, a.h)
	put := func(r rect, lines ...string) {
		for i, l := range lines {
			rows[r.y+i] = append(rows[r.y+i], piece{r.x, l})
		}
	}
	left, tabs := a.titleBar()
	put(rect{y: 0}, bar(barStyle, left, strings.Join(tabs, "")+" ", a.w))
	put(rect{y: a.h - 1}, a.statusBar(a.side && f.sidebar.w == 0))
	sideSt := dimStyle
	if a.inbox || a.taken {
		sideSt = focusStyle
	}
	if f.sidebar.w > 0 {
		sv := a.sidebar.View()
		if (a.inbox || a.taken) && sv.MouseMode == tea.MouseModeAllMotion { // the inbox's menu, for its hover
			v.MouseMode = sv.MouseMode
		}
		put(f.sidebar, box(f.sidebar, "inbox", sideSt, sv.Content)...)
	}
	help := a.help && !a.taken
	now := time.Now()
	if help {
		put(f.main, box(f.main, "help", focusStyle, Help)...)
	}
	for n, r := range f.panes {
		if help {
			break
		}
		pv, in, st := n.p.m.View(), r.inner(), dimStyle
		if n == t.focus && !a.inbox && !a.taken {
			st, v.MouseMode = focusStyle, pv.MouseMode
			if pv.Cursor != nil {
				v.Cursor = tea.NewCursor(pv.Cursor.X+in.x, pv.Cursor.Y+in.y)
			}
		}
		ts := st
		if n.p.disconnected(now) {
			ts = alertStyle
		}
		put(r, titled(r, n.p.title(t.zoom && n == t.focus, now), st, ts, pv.Content)...)
	}
	out := make([]string, len(rows))
	for y, row := range rows {
		slices.SortFunc(row, func(p, q piece) int { return p.x - q.x })
		for _, p := range row {
			out[y] += p.s
		}
	}
	if a.dlg != nil && !a.taken && !help {
		a.drawDialog(out, a.between())
	}
	return out
}

type piece struct {
	x int
	s string
}

func (p *tile) title(zoomed bool, now time.Time) string {
	s := p.name
	switch {
	case p.exit != "":
		s += " [exited: " + p.exit + "]"
	case p.s.Emulator().Err() != nil:
		s += " [view crashed: ctrl+p r]"
	}
	switch b := p.badge(now); {
	case b != "" && p.name == "claude" && p.exit == "":
		s = b
	case b != "":
		s += " · " + b
	}
	if zoomed {
		s += " [zoom]"
	}
	return s
}

// needs is how many rows of the sidebar need me, 0 if it counts none.
func (a *App) needs() int {
	if n, ok := a.sidebar.(needer); ok {
		return n.Needs()
	}
	return 0
}

// statusBar is the status line, and at its end, in yellow, how many rows
// of the sidebar need me, while some do.
func (a *App) statusBar(narrow bool) string {
	if n := a.needs(); n > 0 {
		badge := needStyle.Render(fmt.Sprintf(" ● %d need you ", n))
		return a.status(narrow, a.w-ansi.StringWidth(badge)) + badge
	}
	return a.status(narrow, a.w)
}

func (a *App) status(narrow bool, w int) string {
	switch {
	case a.dlg != nil && !a.taken:
		return bar(barStyle, " ↑↓ choose · enter ok · esc cancel", "", w)
	case a.note != "" && a.ask == "" && !a.prefix:
		return bar(barStyle, " "+a.note, "", w)
	case a.taken && a.prefix:
		return bar(alertStyle, " ctrl+p: q quit; nothing else while an inbox screen is open", "", w)
	case a.taken && a.ask == "":
		return bar(barStyle, " inbox screen: its keys are in its last line · ctrl+p q quit", "", w)
	case a.ask != "":
		return bar(alertStyle, " "+a.ask+" y/n", "", w)
	case a.warn != "":
		return bar(alertStyle, " "+a.warn, "", w)
	case a.prefix:
		return bar(alertStyle, " ctrl+p: | - split · arrows focus · z zoom · x close · c tab · 1-9 · s sidebar · ? help · q quit", "", w)
	}
	right := ""
	if narrow {
		right = "sidebar hidden: window too narrow "
	}
	if a.notice != "" {
		right = a.notice + " " + right
	}
	if a.full { // z is the reading screen's there
		return bar(barStyle, " full screen · ctrl+p prefix · i inbox · ? help · q quit", right, w)
	}
	return bar(barStyle, " ctrl+p prefix · | - split · z zoom · c tab · s sidebar · i inbox · ? help · q quit", right, w)
}

// bar is a one-row bar of width w: left, then right at the far end,
// left cut first.
func bar(st lipgloss.Style, left, right string, w int) string {
	if r := ansi.StringWidth(right); r > 0 && ansi.StringWidth(left)+r+1 > w {
		left = ansi.Truncate(left, max(w-r-1, 0), "…")
	}
	gap := w - ansi.StringWidth(left) - ansi.StringWidth(right)
	return st.Render(ansi.Truncate(left+strings.Repeat(" ", max(gap, 1))+right, w, "…"))
}

// box draws r's border, with title in the top edge, around body clipped
// and padded to r.h-2 lines of r.w-2 columns.
func box(r rect, title string, st lipgloss.Style, body string) []string {
	return titled(r, title, st, st, body)
}

// titled is box with the title in its own style.
func titled(r rect, title string, st, ts lipgloss.Style, body string) []string {
	title = ansi.Truncate(" "+title+" ", r.w-4, "…")
	out := []string{st.Render("╭─") + ts.Render(title) + st.Render(strings.Repeat("─", r.w-3-ansi.StringWidth(title))+"╮")}
	side := st.Render("│")
	lines := strings.Split(body, "\n")
	for i := range r.h - 2 {
		l := ""
		if i < len(lines) {
			l = ansi.Truncate(lines[i], r.w-2, "")
		}
		out = append(out, side+l+ansi.ResetStyle+strings.Repeat(" ", r.w-2-ansi.StringWidth(l))+side)
	}
	return append(out, st.Render("╰"+strings.Repeat("─", r.w-2)+"╯"))
}

// placeholder fills the sidebar slot until the inbox arrives.
type placeholder struct{}

func (placeholder) Init() tea.Cmd                         { return nil }
func (p placeholder) Update(tea.Msg) (tea.Model, tea.Cmd) { return p, nil }
func (placeholder) View() tea.View                        { return tea.NewView("Inbox arrives\nwith slice 11") }
func (placeholder) SetSize(int, int)                      {}
func (placeholder) Focus(bool)                            {}
func (placeholder) Wide() bool                            { return false }
func (placeholder) Takeover() bool                        { return false }
