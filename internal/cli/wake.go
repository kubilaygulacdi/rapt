package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
	"github.com/kubilaygulacdi/rapt/internal/term"
	"github.com/kubilaygulacdi/rapt/internal/wake"
)

func wakeCmd() *command {
	return &command{
		name:   "wake",
		hidden: true,
		short:  "Wake this pane's Claude session when rapt has something for it (a hook rapt ui gives claude)",
		long: `rapt ui gives the claude in its panes this command as a background hook
(asyncRewake) at the session's start and at each turn's start and end. It
needs the pane's RAPT_SHIM and RAPT_PANE, which the shim and the pane give
claude. One per pane waits; another start exits 0 at once. When rapt ui
queues something for the pane, it prints one line per event on stderr, rapt's
fixed text with only thread ids, handles and project slugs in it, and exits 2,
which wakes the session. Without a pane to serve it exits 0.`,
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			p, err := config.Resolve(env.Getenv)
			session := hookSession(env.Stdin)
			dir, ok := paneQueue(env, p)
			if err != nil || !ok {
				return nil // not a claude of a rapt ui pane
			}
			// rapt ui routes to this session by its project, and queues
			// only for this session: one queued for an earlier session of
			// the pane is not shown. Both are recorded before the pane
			// reads armed (wake.Serve).
			lock, err := wake.Serve(dir, env.Getenv("CLAUDE_PROJECT_DIR"), <-session)
			if errors.Is(err, wake.ErrArmed) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("arm the pane's queue: %w", err)
			}
			defer lock.Close()
			es, err := wake.Wait(ctx, dir, time.Second, parentAlive(runtime.GOOS, os.Getppid, term.Created))
			if err != nil {
				return nil
			}
			fmt.Fprint(env.Stderr, wake.Message(es))
			return exitWith(2)
		},
	}
}

// hookSession reads Claude Code's hook input on in, JSON with the
// session's id, and sends that id, "" if it has none or in gives none
// within a second (in is no hook's pipe).
func hookSession(in io.Reader) <-chan string {
	c := make(chan string, 1)
	if in == nil {
		c <- ""
		return c
	}
	got := make(chan string, 1)
	go func() {
		var h struct {
			SessionID string `json:"session_id"`
		}
		_ = json.NewDecoder(io.LimitReader(in, 1<<20)).Decode(&h)
		got <- h.SessionID
		io.Copy(io.Discard, in)
	}()
	go func() {
		select {
		case s := <-got:
			c <- s
		case <-time.After(time.Second):
			c <- ""
		}
	}()
	return c
}

// parentAlive reports whether the watcher's parent, its claude, still
// runs, as goos tells: on Unix, while the parent PID stays the one it
// started with, since an orphan gets another parent; on Windows, which
// keeps a dead parent's PID, while the process with that PID runs and was
// created when the parent was (created, term.Created), so one that took
// the PID later is not it. A watcher whose session ended so lets go of its
// pane's lock within a poll, for the next session's watcher to take.
func parentAlive(goos string, getppid func() int, created func(int) (time.Time, bool)) func() bool {
	ppid := getppid()
	if goos != "windows" {
		return func() bool { return getppid() == ppid }
	}
	start, ok := created(ppid)
	return func() bool {
		t, running := created(ppid)
		return ok && running && t.Equal(start)
	}
}

// paneQueue is the queue of the rapt ui pane whose claude env is the
// environment of (its RAPT_SHIM and RAPT_PANE), in rapt's data directory
// at p; ok is false if it is none, or its workspace's shim directory is
// gone or not private.
func paneQueue(env Env, p config.Paths) (dir string, ok bool) {
	token := env.Getenv("RAPT_SHIM")
	if !tokenRe.MatchString(token) {
		return "", false
	}
	shim := filepath.Join(p.Data, "shim", token)
	dir, ok = wake.Dir(shim, env.Getenv("RAPT_PANE"))
	return dir, ok && safefs.CheckDir(shim, os.Getuid(), 0o077, false) == nil
}

// markAsked records that the claude of a rapt ui pane, whose 'rapt mcp'
// runs with env, drafted in thread: rapt ui hands the answer back to it
// (sessionAnswer). Elsewhere it does nothing.
func markAsked(env Env, thread string) {
	if p, err := config.Resolve(env.Getenv); err == nil {
		if dir, ok := paneQueue(env, p); ok {
			_ = wake.Asked(dir, thread)
		}
	}
}

// markDrafted records that the claude of a rapt ui pane, whose 'rapt mcp'
// runs with env, drafted m: rapt ui does not tell that session it waits
// for an OK (sessionAttend). Elsewhere it does nothing.
func markDrafted(env Env, m message.Message) {
	if p, err := config.Resolve(env.Getenv); err == nil {
		if dir, ok := paneQueue(env, p); ok {
			_ = wake.Drafted(dir, m.Thread, m.Seq)
		}
	}
}

// markOpen records that a hook kept rapt's dialog closed for my draft in
// thread, in the claude of a rapt ui pane whose 'rapt mcp' runs with env:
// rapt ui's inbox opens its approve screen (wake.Opens). Elsewhere it does
// nothing.
func markOpen(env Env, thread string) {
	if p, err := config.Resolve(env.Getenv); err == nil {
		if dir, ok := paneQueue(env, p); ok {
			_ = wake.Open(dir, thread)
		}
	}
}

// tokenRe matches a workspace's RAPT_SHIM, which names its shim directory.
var tokenRe = regexp.MustCompile(`^[A-Z2-7]{16,64}$`)

// wakeFor is how long Claude Code lets a 'rapt wake' wait, in seconds: it
// enforces an asyncRewake hook's timeout, and each turn starts a new one.
const wakeFor = 7 * 24 * 3600

// localTools are rapt's MCP tools a pane's claude may call without asking:
// each only reads on this machine, and none sends.
var localTools = []string{"mcp__rapt__rapt_read", "mcp__rapt__rapt_known"}

// hook is a command hook that runs exe with args, without a shell, so no
// path needs quoting on any system.
func hook(exe string, args ...string) map[string]any {
	return map[string]any{"type": "command", "command": exe, "args": args}
}

// wakeSettings is settings, the JSON of rapt's rules for a pane's claude
// ("" for none), with what lets rapt wake that session: 'rapt wake' as an
// asyncRewake hook at the session's start and at each turn's start and end,
// and localTools allowed.
func wakeSettings(exe, settings string) string {
	o := map[string]any{}
	if settings != "" {
		_ = json.Unmarshal([]byte(settings), &o)
	}
	h := hook(exe, "wake")
	h["asyncRewake"], h["timeout"] = true, wakeFor
	on := []any{map[string]any{"hooks": []any{h}}}
	o["hooks"] = map[string]any{"SessionStart": on, "UserPromptSubmit": on, "Stop": on}
	perms, _ := o["permissions"].(map[string]any)
	if perms == nil {
		perms = map[string]any{}
		o["permissions"] = perms
	}
	perms["allow"] = localTools
	o["disableAllHooks"] = false // over a repo's settings, which rank below --settings
	b, _ := json.Marshal(o)
	return string(b)
}
