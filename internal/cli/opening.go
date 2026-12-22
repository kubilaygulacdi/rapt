package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/tui/wizard"
	"github.com/kubilaygulacdi/rapt/internal/update"
	"github.com/kubilaygulacdi/rapt/internal/version"
)

// askWait is how long opening the workspace waits for the latest release,
// counted from its start, so its own start-up runs meanwhile. GitHub
// answers in about 0.2 s on a good line, 0.4 s on a cold one; with no
// answer by then the workspace opens, and the answer reaches its status
// line and the next opening's question.
var askWait = 400 * time.Millisecond

// updateCheck is the check for a newer rapt, nil if there is none to make
// (update.NewCheck).
func updateCheck(env Env) *update.Check {
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return nil
	}
	c := update.NewCheck(env.Getenv, p.Data, version.Version)
	if c != nil {
		c.Client = updateClient
	}
	return c
}

// look is one opening's check for a newer rapt, running in the background.
type look struct {
	check  *update.Check
	began  time.Time
	done   chan struct{} // closed once latest and err are set
	latest string        // newer than this rapt, or ""
	err    error
}

// lookNow asks for the latest release, nil if there is no check to make.
func lookNow(ctx context.Context, env Env) *look {
	c := updateCheck(env)
	if c == nil {
		return nil
	}
	l := &look{check: c, began: time.Now(), done: make(chan struct{})}
	go func() {
		defer close(l.done)
		l.latest, l.err = c.Ask(ctx)
	}()
	return l
}

// newer is the newer release to ask about before the workspace opens, ""
// for none: the answer, if it came within askWait of the start, else what
// an earlier check found. After a failed one there is nothing to ask: the
// update would fail too.
func (l *look) newer() string {
	if l == nil {
		return ""
	}
	t := time.NewTimer(askWait - time.Since(l.began))
	defer t.Stop()
	select {
	case <-l.done:
	case <-t.C:
	}
	select { // an answer in hand counts, however long the start-up took
	case <-l.done:
		if l.err != nil {
			return ""
		}
		return l.latest
	default:
		return l.check.Known()
	}
}

// standing is what an open workspace says of rapt itself: that another
// rapt took this one's place on disk, or that a newer release is out.
type standing struct {
	look    *look         // nil: no check for a newer release
	watch   *update.Watch // nil: it is not known where this rapt is
	changed chan struct{} // holds one once the line may have changed

	mu    sync.Mutex
	stale bool   // another rapt is in this one's place
	to    string // its version, "" if not known
}

// standingNow watches this rapt from now on, and l's answer.
func standingNow(l *look) *standing {
	s := &standing{look: l, changed: make(chan struct{}, 1)}
	if at, err := startedAt(); err == nil {
		s.watch = update.NewWatch(at, version.Version)
	}
	if l != nil {
		go func() {
			<-l.done
			s.poke()
		}()
	}
	return s
}

func (s *standing) poke() {
	select {
	case s.changed <- struct{}{}:
	default: // the line is read after this
	}
}

// check looks whether another rapt is in this one's place now. It may read
// that file, so never on the UI goroutine.
func (s *standing) check() {
	if s.watch == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if to, ok := s.watch.Replaced(); ok {
		s.stale, s.to = true, to
		s.poke()
	}
}

// peeks is peek, the inbox's look for something new, with a check first.
func (s *standing) peeks(peek func(context.Context) (string, error)) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		s.check()
		return peek(ctx)
	}
}

// notice waits until the status line's words may have changed, and returns
// them, "" for none: that rapt was updated, and that a newer release than
// the installed one is out.
func (s *standing) notice() string {
	<-s.changed
	latest := ""
	if s.look != nil {
		select {
		case <-s.look.done:
			latest = s.look.latest
		default:
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stale {
		return update.NoticeFor(version.Version, latest)
	}
	l := replacedLine("quit and open it again", s.to)
	if out := update.NoticeFor(s.to, latest); out != "" {
		l += " · " + out
	}
	return l
}

// parting is the line the terminal keeps once the workspace closed: a
// newer release than the rapt installed now is out, or else another rapt
// is in this one's place; "" for neither, or if there is no rapt at exe
// any more. It waits for no answer.
func (s *standing) parting(exe string) string {
	s.check()
	latest := ""
	if s.look != nil {
		select {
		case <-s.look.done:
			latest = s.look.latest
		default:
			latest = s.look.check.Known()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	have := version.Version
	if s.stale {
		have = s.to
	}
	out := update.NoticeFor(have, latest)
	switch _, err := os.Stat(exe); {
	case s.stale && out == "":
		return replacedLine("open it again", s.to)
	case out == "" || err != nil && !s.stale:
		return ""
	}
	if at, err := updateExe(); err == nil {
		if no := refusedShort(at); no != "" {
			return flow.Printable("rapt " + latest + " is out. " + no)
		}
	}
	return out
}

// replacedLine tells the person that another rapt, to ("" if its version is
// not known), took the place of the one that runs, and what to do. The
// version comes last: a narrow window cuts it first.
func replacedLine(do, to string) string {
	l := "rapt was " + replacedBy(to) + ": " + do
	if to != "" {
		l += " for " + to
	}
	return l
}

// replacedBy is what putting the rapt to in this one's place did to it.
func replacedBy(to string) string {
	if update.Newer(version.Version, to) {
		return "changed"
	}
	return "updated"
}

// choose asks c on term, dropping what was typed ahead.
var choose = func(ctx context.Context, term io.ReadWriter, c *wizard.Choice) (int, error) {
	if err := drain(term, nil); err != nil {
		return -1, err
	}
	_, err := tea.NewProgram(c, append(teaIO(term), tea.WithContext(ctx))...).Run()
	return c.Picked(), err
}

// offerUpdate asks the person on term whether to update to latest before
// the workspace opens, and on Update now does what 'rapt update' does,
// every guard of it included. exe is the new rapt, now in this one's
// place, to open instead; "" to open this one: the person chose Later, or
// the update failed, they stopped it with Ctrl+C or it can't work here,
// which a screen says, the last once per release. An error opens none: they
// quit, or rapt was told to stop.
func offerUpdate(ctx context.Context, env Env, term io.ReadWriter, latest string) (exe string, err error) {
	cur := version.Version
	open := "Open rapt " + cur
	c := &wizard.Choice{Title: "Update rapt", Head: fmt.Sprintf("rapt %s is out (you have %s)", latest, cur)}
	at, err := updateExe()
	if err != nil {
		return "", nil // 'rapt update' says why
	}
	c.Text = []string{"Update now installs it, then opens rapt. Later opens rapt as it is and asks again next time.", "You can also run 'rapt update' yourself."}
	c.Items = []string{"Update now", "Later"}
	if b := env.Getenv("RAPT_DOWNLOAD_BASE"); b != "" {
		c.Text = append(c.Text, "It comes from "+server(b)+" (RAPT_DOWNLOAD_BASE), not from rapt's releases on GitHub.")
	}
	if no := refusedShort(at); no != "" {
		if k := updateCheck(env); k != nil {
			if k.Told(latest) {
				return "", nil
			}
			defer k.Tell(latest)
		}
		c.Text, c.Items = []string{no}, []string{open}
	}
	switch i, err := choose(ctx, term, c); {
	case err != nil:
		return "", err
	case i < 0:
		return "", exitWith(exitError)
	case i > 0 || len(c.Items) == 1:
		return "", nil
	}
	fmt.Fprintln(env.Stdout, "Asking for the latest release… (Ctrl+C stops the update)")
	stoppable(ctx, func(ctx context.Context) { exe, err = runUpdate(ctx, env, false, false) })
	switch {
	case ctx.Err() != nil:
		return "", context.Cause(ctx)
	case err == nil: // no exe: that release is gone again
		return exe, nil
	}
	why := err.Error()
	if errors.Is(err, context.Canceled) { // not an error the stop only came with
		why = "You stopped the update. Nothing was changed."
	}
	switch i, cerr := choose(ctx, term, &wizard.Choice{Title: "Update rapt", Head: "rapt was not updated",
		Text: []string{why}, Items: []string{open}}); {
	case cerr != nil:
		return "", cerr
	case i < 0:
		return "", exitWith(exitError)
	}
	return "", nil
}

// stoppable runs f, which Ctrl+C stops: until f returns, an interrupt ends
// the context f gets and not ctx, which main ends with it otherwise. No one
// else hears an interrupt from then on: the caller listens again.
func stoppable(ctx context.Context, f func(context.Context)) {
	signal.Reset(os.Interrupt)
	own, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	f(own)
}

// server is base's scheme and host alone: the rest of it, and a user name
// before the host, could hold words to reassure the person.
func server(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return "another server"
	}
	return u.Scheme + "://" + u.Host
}

// startUpdated runs exe with args in this process's place (runInstead);
// tests replace it.
var startUpdated = runInstead

// openUpdated opens the workspace with exe, the new rapt, in this one's
// place.
func openUpdated(env Env, exe, cwd, notify string, args []string) error {
	argv := append([]string{"ui", "--cwd=" + cwd, "--notify=" + notify, "--"}, args...)
	err := startUpdated(env, exe, argv)
	if _, ran := err.(exitWith); err == nil || ran {
		return err
	}
	return fmt.Errorf("rapt is updated, but the new one at %s did not start: %w. Run 'rapt' again; if it still doesn't start, install it again: %s", exe, err, update.Install(updateOS))
}

// agentLine tells an agent that latest is out. The person updates: rapt
// holds their signing key.
func agentLine(latest string) string {
	return fmt.Sprintf("rapt %s is out (this is %s). Tell your human in one line: they update it with 'rapt update' in their own terminal. Don't run it for them.", latest, version.Version)
}

// tellAgent prints agentLine on stderr if a newer rapt is known, where a
// command an agent starts with (Run) has no terminal: neither its output,
// nor stderr, which a person who redirects the output reads. It asks no
// server.
func tellAgent(env Env) {
	if env.ErrIsTerminal != nil && env.ErrIsTerminal() {
		return
	}
	if c := updateCheck(env); c != nil && toAgent(env) {
		if latest := c.Known(); latest != "" {
			fmt.Fprintln(env.Stderr, agentLine(latest))
		}
	}
}

// staleLine tells an agent that another rapt, to ("" if its version is not
// known), took the place of the one its session runs. The person switches:
// no tool can start an MCP server again.
func staleLine(to string) string {
	what := replacedBy(to)
	if to != "" {
		if update.IsRelease(version.Version) {
			what += " from " + version.Version
		}
		what += " to " + to
	}
	return "rapt was " + what + ", but this session still runs the old one, with its old rules. Tell your human in one line: to switch this session to the new rapt, type /mcp in Claude Code, choose rapt, then Reconnect (or start a new session)."
}

// startedAt is where this rapt was started; tests replace it.
var startedAt = func() (string, error) { return update.Started(os.Args[0]) }

// tellOnce adds a line of rapt's own to a result of a rapt tool, as text of
// its own after it, so only an agent that uses rapt reads it: staleLine
// once another rapt is in this one's place, once for each, on a refusal
// too, which may be an old rule's; else agentLine, once a session, on the
// first result that is no failure. The check for a newer release runs in
// the background, at most once a day (update.Check.Newer), so no tool
// waits for it.
func tellOnce(ctx context.Context, env Env) sdk.Middleware {
	line := make(chan string, 1) // the line, until it is told
	if c := updateCheck(env); c != nil {
		go func() {
			if latest := c.Newer(ctx); latest != "" {
				line <- agentLine(latest)
			}
		}()
	}
	var watch *update.Watch
	if at, err := startedAt(); err == nil {
		watch = update.NewWatch(at, version.Version)
	}
	var mu sync.Mutex
	stale := false
	tell := func(failed bool) string {
		mu.Lock()
		defer mu.Unlock()
		if watch != nil {
			if to, ok := watch.Replaced(); ok {
				stale = true
				return staleLine(to)
			}
		}
		if stale || failed { // the new rapt says itself what is newer
			return ""
		}
		select {
		case l := <-line:
			return l
		default:
			return ""
		}
	}
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			res, err := next(ctx, method, req)
			// Not on a form, which no agent reads.
			if r, ok := res.(*sdk.CallToolResult); ok && err == nil && r != nil && len(r.InputRequests) == 0 {
				if l := tell(r.IsError); l != "" {
					r.Content = append(r.Content, &sdk.TextContent{Text: l})
				}
			}
			return res, err
		}
	}
}

// refused is why this rapt can't be updated in place: long, for 'rapt
// update', with the command to use instead, and short, for the question's
// frame, which would wrap a long command.
type refused struct{ long, short string }

func (r *refused) Error() string { return r.long + ". Nothing was changed" }

// updateRefused is why 'rapt update' would not replace exe, nil if it can
// try: a package manager's place (but with force), or a folder the person
// can't write (both *refused), or a check of that folder that failed.
func updateRefused(exe string, force bool) error {
	if who, cmd := update.Managed(exe); who != "" && !force {
		how, short := "update rapt with it", "update it with that."
		if cmd != "" {
			how, short = how+": "+cmd, "update it with: "+cmd
		}
		return &refused{fmt.Sprintf("%s is where %s keeps its files: %s, or install rapt for you alone, in ~/.local/bin: %s", exe, who, how, update.Install(updateOS)),
			"This rapt came with " + who + ": " + short}
	}
	return notWritable(exe, update.Writable(exe))
}

// refusedShort is why 'rapt update' would not replace exe (updateRefused),
// and what to do instead, for the person who opens rapt; "" if it can try.
func refusedShort(exe string) string {
	err := updateRefused(exe, false)
	if r, ok := errors.AsType[*refused](err); ok {
		return r.short
	} else if err != nil {
		return err.Error()
	}
	return ""
}

// notWritable is err, or, if it is update.ErrNotWritable, a *refused.
func notWritable(exe string, err error) error {
	if !errors.Is(err, update.ErrNotWritable) {
		return err
	}
	dir := filepath.Dir(exe)
	return &refused{fmt.Sprintf("rapt can't write to %s, and never uses sudo: install rapt for you alone, in ~/.local/bin, with %s", dir, update.Install(updateOS)),
		"rapt can't write to " + dir + ", and never uses sudo. 'rapt update' in a terminal shows the command to use instead."}
}
