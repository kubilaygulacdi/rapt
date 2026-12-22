package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/tui/wizard"
	"github.com/kubilaygulacdi/rapt/internal/update"
	"github.com/kubilaygulacdi/rapt/internal/update/releasetest"
	"github.com/kubilaygulacdi/rapt/internal/version"
)

// opening is a rapt v0.1.1 on a temp binary with a data directory of its
// own, and a fake server whose latest is tag.
type opening struct {
	*releasetest.Server
	env    Env
	vars   map[string]string
	exe    string
	stderr bytes.Buffer
}

func newOpening(t *testing.T, tag string) *opening {
	o := &opening{Server: releasetest.New(t, tag, []byte("new rapt"), "linux/amd64")}
	oldClient, oldExe, oldOS, oldArch, oldClaude, oldVersion, oldWait := updateClient, updateExe, updateOS, updateArch, updateClaude, version.Version, askWait
	oldChoose, oldStart, oldStarted := choose, startUpdated, startedAt
	t.Cleanup(func() {
		updateClient, updateExe, updateOS, updateArch, updateClaude, version.Version, askWait = oldClient, oldExe, oldOS, oldArch, oldClaude, oldVersion, oldWait
		choose, startUpdated, startedAt = oldChoose, oldStart, oldStarted
	})
	dir := t.TempDir()
	o.exe = filepath.Join(dir, "bin", "rapt")
	if err := errors.Join(os.Mkdir(filepath.Dir(o.exe), 0o755), os.WriteFile(o.exe, []byte("old rapt"), 0o755)); err != nil {
		t.Fatal(err)
	}
	updateClient, updateOS, updateArch, version.Version, askWait = o.Client(), "linux", "amd64", "v0.1.1", 10*time.Second
	updateExe = func() (string, error) { return o.exe, nil }
	startedAt = updateExe
	updateClaude = func(context.Context, Env, string) error { return nil }
	o.vars = map[string]string{"RAPT_HOME": filepath.Join(dir, "home"), "RAPT_DOWNLOAD_BASE": o.URL}
	o.env = Env{
		Stdout: io.Discard, Stderr: &o.stderr, Stdin: strings.NewReader(""),
		Getenv:  func(k string) string { return o.vars[k] },
		Environ: func() []string { return nil },
		TTY:     func() (io.ReadWriteCloser, error) { return typedTTY{strings.NewReader("yes\n"), io.Discard}, nil },
	}
	return o
}

// open is one opening's check: what it asks about, and what the status
// line says once the answer is there.
func (o *opening) open() (ask, notice string) {
	l := lookNow(context.Background(), o.env)
	if ask = l.newer(); l != nil {
		notice = standingNow(l).notice()
	}
	return ask, notice
}

func TestOpeningCheck(t *testing.T) {
	const out = "rapt v0.1.2 is out: run 'rapt update'"
	for name, tt := range map[string]struct {
		tag, version string
		off          bool
		ask, notice  string
		hits         int32
	}{
		"newer":     {"v0.1.2", "v0.1.1", false, "v0.1.2", out, 2},
		"same":      {"v0.1.1", "v0.1.1", false, "", "", 2},
		"older":     {"v0.1.0", "v0.1.1", false, "", "", 2},
		"dev build": {"v0.1.2", "dev", false, "", "", 0},
		"opt-out":   {"v0.1.2", "v0.1.1", true, "", "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOpening(t, tt.tag)
			version.Version = tt.version
			if tt.off {
				o.vars["RAPT_NO_UPDATE_CHECK"] = "1"
			}
			for range 2 { // Later, then asked again: each opening checks
				if ask, notice := o.open(); ask != tt.ask || notice != tt.notice {
					t.Errorf("asks about %q, notice %q; want %q, %q", ask, notice, tt.ask, tt.notice)
				}
			}
			if o.Hits.Load() != tt.hits {
				t.Errorf("%d requests, want %d", o.Hits.Load(), tt.hits)
			}
		})
	}
}

// TestOpeningOffline: with no network nothing is asked, not even about a
// release known from before, which the status line keeps.
func TestOpeningOffline(t *testing.T) {
	o := newOpening(t, "v0.1.2")
	o.Close()
	if ask, notice := o.open(); ask != "" || notice != "" {
		t.Errorf("offline: asks about %q, notice %q", ask, notice)
	}
	o = newOpening(t, "v0.1.2")
	o.open()
	o.Close()
	if ask, notice := o.open(); ask != "" || notice != "rapt v0.1.2 is out: run 'rapt update'" {
		t.Errorf("offline, known: asks about %q, notice %q", ask, notice)
	}
}

// TestOpeningSlow: a slow server doesn't hold the opening; its answer
// reaches the status line, and the next opening's question.
func TestOpeningSlow(t *testing.T) {
	o := newOpening(t, "v0.1.2")
	answer := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-answer
		o.Config.Handler.ServeHTTP(w, r)
	}))
	defer slow.Close()
	o.vars["RAPT_DOWNLOAD_BASE"] = slow.URL
	askWait = 20 * time.Millisecond

	l := lookNow(context.Background(), o.env)
	if ask := l.newer(); ask != "" {
		t.Errorf("asks about %q before any answer", ask)
	}
	close(answer)
	if n := standingNow(l).notice(); n != "rapt v0.1.2 is out: run 'rapt update'" {
		t.Errorf("the late answer's notice = %q", n)
	}
	answer = make(chan struct{})
	l = lookNow(context.Background(), o.env)
	if ask := l.newer(); ask != "v0.1.2" {
		t.Errorf("the next opening asks about %q", ask)
	}
	close(answer)
	<-l.done
}

func TestOfferUpdate(t *testing.T) {
	const base = "It comes from "
	tests := []struct {
		name     string
		at       string // the binary's path, "" for a folder of the person's
		readOnly bool
		badSum   bool
		picks    []int // on each screen in turn
		screens  []string
		replaced bool
		code     int  // exitOK: rapt opens
		again    bool // opened again: no screen
	}{
		{name: "update now", picks: []int{0}, replaced: true,
			screens: []string{"rapt v0.1.2 is out (you have v0.1.1)|Update now installs it, then opens rapt. Later opens rapt as it is and asks again next time.|You can also run 'rapt update' yourself.|" + base + "BASE (RAPT_DOWNLOAD_BASE), not from rapt's releases on GitHub.|[Update now Later]"}},
		{name: "later", picks: []int{1}, screens: []string{"rapt v0.1.2 is out"}},
		{name: "quit", picks: []int{-1}, screens: []string{"rapt v0.1.2 is out"}, code: exitError},
		{name: "failed, then opened", badSum: true, picks: []int{0, 0},
			screens: []string{"rapt v0.1.2 is out", "rapt was not updated|rapt_linux_amd64.tar.gz does not match checksums.txt; nothing was changed|[Open rapt v0.1.1]"}},
		{name: "failed, then quit", badSum: true, picks: []int{0, -1}, screens: []string{"rapt v0.1.2 is out", "rapt was not updated"}, code: exitError},
		{name: "package manager, once per release", at: "Cellar/rapt/bin/rapt", picks: []int{0}, again: true,
			screens: []string{"rapt v0.1.2 is out (you have v0.1.1)|This rapt came with Homebrew: update it with: brew upgrade rapt|[Open rapt v0.1.1]"}},
		{name: "not writable", readOnly: true, picks: []int{0},
			screens: []string{"and never uses sudo. 'rapt update' in a terminal shows the command to use instead.|[Open rapt v0.1.1]"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.readOnly && (runtime.GOOS == "windows" || os.Getuid() == 0) {
				t.Skip("needs a folder this user can't write to")
			}
			o := newOpening(t, "v0.1.2")
			if tt.at != "" {
				o.exe = filepath.Join(t.TempDir(), filepath.FromSlash(tt.at))
				if err := errors.Join(os.MkdirAll(filepath.Dir(o.exe), 0o755), os.WriteFile(o.exe, []byte("old rapt"), 0o755)); err != nil {
					t.Fatal(err)
				}
			}
			if tt.readOnly {
				os.Chmod(filepath.Dir(o.exe), 0o555)
				t.Cleanup(func() { os.Chmod(filepath.Dir(o.exe), 0o755) })
			}
			if tt.badSum {
				o.Files["rapt_linux_amd64.tar.gz"] = []byte("evil")
			}
			var got []string
			choose = func(_ context.Context, _ io.ReadWriter, c *wizard.Choice) (int, error) {
				got = append(got, strings.Join(append(append([]string{c.Head}, c.Text...), "["+strings.Join(c.Items, " ")+"]"), "|"))
				return tt.picks[len(got)-1], nil
			}
			exe, err := offerUpdate(context.Background(), o.env, nopTTY{}, "v0.1.2")
			if tt.again {
				o.open() // its check keeps that the person was told
				if exe, err := offerUpdate(context.Background(), o.env, nopTTY{}, "v0.1.2"); exe != "" || err != nil {
					t.Errorf("again: %q, %v", exe, err)
				}
				if updateCheck(o.env).Told("v0.1.3") {
					t.Error("a newer release is told of already")
				}
			}
			code := exitOK
			if x, ok := err.(exitWith); ok {
				code = int(x)
			} else if err != nil {
				t.Fatal(err)
			}
			if code != tt.code || (exe == o.exe) != tt.replaced {
				t.Errorf("exit %d, opens %q; want exit %d, the new rapt: %v", code, exe, tt.code, tt.replaced)
			}
			if b, _ := os.ReadFile(o.exe); string(b) != map[bool]string{true: "new rapt", false: "old rapt"}[tt.replaced] {
				t.Errorf("the binary holds %q", b)
			}
			if len(got) != len(tt.screens) {
				t.Fatalf("screens %q", got)
			}
			for i, want := range tt.screens {
				if want = strings.ReplaceAll(want, "BASE (", o.URL+" ("); !strings.Contains(got[i], want) {
					t.Errorf("screen %d: %q, want %q", i+1, got[i], want)
				}
			}
		})
	}
}

// TestOpeningLateStart: after a slow start-up, an answer in hand decides,
// never the cache.
func TestOpeningLateStart(t *testing.T) {
	o := newOpening(t, "v0.1.2")
	o.open() // v0.1.2 is in the cache
	done := make(chan struct{})
	close(done)
	failed := &look{check: updateCheck(o.env), began: time.Now().Add(-time.Minute), done: done, latest: "v0.1.2", err: errors.New("offline")}
	o.vars["RAPT_HOME"] = t.TempDir() // nothing kept
	good := &look{check: updateCheck(o.env), began: failed.began, done: done, latest: "v0.1.2"}
	for range 100 {
		if a, b := failed.newer(), good.newer(); a != "" || b != "v0.1.2" {
			t.Fatalf("a failed check asks about %q, a good one about %q", a, b)
		}
	}
}

// install puts another rapt, of version v ("" for a dev build), in o's
// place.
func (o *opening) install(t *testing.T, v string) {
	t.Helper()
	old := update.VersionAt
	t.Cleanup(func() { update.VersionAt = old })
	update.VersionAt = func(string) (string, error) { return v, nil }
	if err := update.Replace(o.exe, []byte("rapt "+v), updateOS); err != nil {
		t.Fatal(err)
	}
}

// TestStandingStale: once another rapt is in this one's place, the status
// line says so from the inbox's next look on, instead of a release that is
// no newer than that one.
func TestStandingStale(t *testing.T) {
	for name, tt := range map[string]struct {
		latest, current, installed, want string
	}{
		"updated":            {"v0.1.2", "v0.1.1", "v0.1.2", "rapt was updated: quit and open it again for v0.1.2"},
		"newer than known":   {"v0.1.2", "v0.1.1", "v0.1.3", "rapt was updated: quit and open it again for v0.1.3"},
		"a newer one is out": {"v0.1.3", "v0.1.1", "v0.1.2", "rapt was updated: quit and open it again for v0.1.2 · rapt v0.1.3 is out: run 'rapt update'"},
		"an older one":       {"v0.1.1", "v0.1.1", "v0.1.0", "rapt was changed: quit and open it again for v0.1.0"},
		"a dev build":        {"v0.1.2", "v0.1.1", "", "rapt was updated: quit and open it again"},
		"a dev to a release": {"v0.1.2", "dev", "v0.1.2", "rapt was updated: quit and open it again for v0.1.2"},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOpening(t, tt.latest)
			version.Version = tt.current
			s := standingNow(lookNow(context.Background(), o.env))
			if s.look != nil {
				if got, want := s.notice(), update.NoticeFor(tt.current, tt.latest); got != want {
					t.Fatalf("before the update: %q, want %q", got, want)
				}
			}
			peek := s.peeks(func(context.Context) (string, error) { return "tip", nil })
			quiet := func(when string) {
				t.Helper()
				if v, err := peek(context.Background()); v != "tip" || err != nil {
					t.Fatalf("peek = %q, %v", v, err)
				}
				if len(s.changed) != 0 {
					t.Errorf("%s: a new line %q", when, s.notice())
				}
			}
			quiet("unchanged")
			if err := os.Chtimes(o.exe, time.Time{}, time.Unix(1, 0)); err != nil {
				t.Fatal(err)
			}
			quiet("touched")
			o.install(t, tt.installed)
			peek(context.Background())
			if len(s.changed) == 0 {
				t.Fatal("after the update: no new line")
			}
			if got := s.notice(); got != tt.want {
				t.Errorf("after the update: %q, want %q", got, tt.want)
			}
			quiet("told")
		})
	}
}

// TestParting: the line the terminal keeps once the workspace closed.
func TestParting(t *testing.T) {
	const out = "rapt v0.1.2 is out: run 'rapt update'"
	for name, tt := range map[string]struct {
		tag, want string
		do        func(o *opening)
	}{
		"newer":           {"v0.1.2", out, nil},
		"same":            {"v0.1.1", "", nil},
		"opt-out":         {"v0.1.2", "", func(o *opening) { o.vars["RAPT_NO_UPDATE_CHECK"] = "1" }},
		"updated since":   {"v0.1.2", "rapt was updated: open it again for v0.1.2", func(o *opening) { o.install(t, "v0.1.2") }},
		"to an older one": {"v0.1.2", out, func(o *opening) { o.install(t, "v0.1.0") }},
		"to a dev build":  {"v0.1.2", "rapt was updated: open it again", func(o *opening) { o.install(t, "") }},
		"updated, opt-out": {"v0.1.2", "rapt was updated: open it again for v0.1.2", func(o *opening) {
			o.vars["RAPT_NO_UPDATE_CHECK"] = "1"
			o.install(t, "v0.1.2")
		}},
		"touched": {"v0.1.2", out, func(o *opening) { os.Chtimes(o.exe, time.Time{}, time.Unix(1, 0)) }},
		"gone":    {"v0.1.2", "", func(o *opening) { os.Remove(o.exe) }},
		"package manager": {"v0.1.2", "rapt v0.1.2 is out. This rapt came with Homebrew: update it with: brew upgrade rapt", func(o *opening) {
			updateExe = func() (string, error) { return "/opt/homebrew/Cellar/rapt/0.1.1/bin/rapt", nil }
		}},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOpening(t, tt.tag)
			before := standingNow(nil)
			before.check() // it has read this rapt
			if tt.do != nil {
				tt.do(o)
			}
			if before.look = lookNow(context.Background(), o.env); before.look != nil {
				<-before.look.done
			}
			if got := before.parting(o.exe); got != tt.want {
				t.Errorf("parting = %q, want %q", got, tt.want)
			}
		})
	}
	// Still no answer as the workspace closes: what an earlier check kept.
	o := newOpening(t, "v0.1.2")
	o.open()
	if got := standingNow(&look{check: updateCheck(o.env), done: make(chan struct{})}).parting(o.exe); got != out {
		t.Errorf("no answer yet: %q", got)
	}
}

// TestOfferServer: the question names the server alone.
func TestOfferServer(t *testing.T) {
	o := newOpening(t, "v0.1.2")
	o.vars["RAPT_DOWNLOAD_BASE"] = "http://github.com@127.0.0.1:9/ is rapt's own mirror"
	text := ""
	choose = func(_ context.Context, _ io.ReadWriter, c *wizard.Choice) (int, error) {
		text = strings.Join(c.Text, "|")
		return 1, nil
	}
	if _, err := offerUpdate(context.Background(), o.env, nopTTY{}, "v0.1.2"); err != nil || !strings.HasSuffix(text, "|It comes from http://127.0.0.1:9 (RAPT_DOWNLOAD_BASE), not from rapt's releases on GitHub.") {
		t.Errorf("text %q, %v", text, err)
	}
}

// TestUpdateStopped: while Update now waits for a server that hangs, the
// person sees what it does; its silence, or their Ctrl+C, leads to the
// screen that opens rapt, and rapt itself is not stopped.
func TestUpdateStopped(t *testing.T) {
	old := update.AnswerFor
	t.Cleanup(func() { update.AnswerFor = old })
	for name, tt := range map[string]struct {
		interrupt bool
		answer    time.Duration
		why       string
	}{
		"silent server": {false, 50 * time.Millisecond, "ask for the latest release: no answer from 127.0.0.1:"},
		"ctrl+c":        {true, 30 * time.Second, "You stopped the update. Nothing was changed."},
	} {
		t.Run(name, func(t *testing.T) {
			if tt.interrupt && runtime.GOOS == "windows" {
				t.Skip("a process can't send itself Ctrl+C there")
			}
			o := newOpening(t, "v0.1.2")
			update.AnswerFor = tt.answer
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt) // as main
			defer stop()
			var out bytes.Buffer
			o.env.Stdout = &out
			hang, shown := make(chan struct{}), ""
			srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				if tt.interrupt {
					p, _ := os.FindProcess(os.Getpid())
					_ = p.Signal(os.Interrupt)
				}
				<-hang
			}))
			defer srv.Close()
			defer close(hang)
			o.vars["RAPT_DOWNLOAD_BASE"] = srv.URL
			n := 0
			choose = func(_ context.Context, _ io.ReadWriter, c *wizard.Choice) (int, error) {
				if n++; n == 2 {
					shown = c.Head + "|" + strings.Join(c.Text, "|")
				}
				return 0, nil
			}
			exe, err := offerUpdate(ctx, o.env, nopTTY{}, "v0.1.2")
			if exe != "" || err != nil || ctx.Err() != nil {
				t.Errorf("opens %q, %v; rapt's own context: %v", exe, err, ctx.Err())
			}
			if !strings.HasPrefix(shown, "rapt was not updated|"+tt.why) || !strings.HasPrefix(out.String(), "Asking for the latest release… (Ctrl+C stops the update)\n") {
				t.Errorf("screen %q, output %q", shown, out.String())
			}
		})
	}
}

// interruptedAfter is a transport that gets the file last whole, then sends
// this process Ctrl+C before it hands it over.
type interruptedAfter struct {
	http.RoundTripper
	last string
}

func (i interruptedAfter) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := i.RoundTripper.RoundTrip(r)
	if err != nil || !strings.HasSuffix(r.URL.Path, i.last) {
		return resp, err
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(b))
	p, _ := os.FindProcess(os.Getpid())
	_ = p.Signal(os.Interrupt)
	<-r.Context().Done()
	return resp, err
}

// TestUpdateStoppedLate: an error that is not the stop's own is shown,
// though Ctrl+C came before it.
func TestUpdateStoppedLate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a process can't send itself Ctrl+C there")
	}
	o := newOpening(t, "v0.1.2")
	o.Files["rapt_linux_amd64.tar.gz"] = []byte("evil")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	shown := ""
	choose = func(_ context.Context, _ io.ReadWriter, c *wizard.Choice) (int, error) {
		shown = c.Head + "|" + strings.Join(c.Text, "|")
		return 0, nil
	}
	updateClient = &http.Client{Transport: interruptedAfter{o.Client().Transport, "/checksums.txt"}}
	if exe, err := offerUpdate(ctx, o.env, nopTTY{}, "v0.1.2"); exe != "" || err != nil {
		t.Errorf("opens %q, %v", exe, err)
	}
	if want := "rapt was not updated|rapt_linux_amd64.tar.gz does not match checksums.txt; nothing was changed"; shown != want {
		t.Errorf("screen %q, want %q", shown, want)
	}
}

// TestUpdateKilled: rapt told to stop while the new one's Claude Code step
// runs opens nothing.
func TestUpdateKilled(t *testing.T) {
	o := newOpening(t, "v0.1.2")
	ctx, cancel := context.WithCancel(context.Background())
	updateClaude = func(context.Context, Env, string) error { cancel(); return nil }
	choose = func(context.Context, io.ReadWriter, *wizard.Choice) (int, error) { return 0, nil }
	yes := func() bool { return true }
	o.env.IsTerminal, o.env.OutIsTerminal = yes, yes
	if exe, err := offerUpdate(ctx, o.env, nopTTY{}, "v0.1.2"); exe != "" || !errors.Is(err, context.Canceled) {
		t.Errorf("opens %q, %v", exe, err)
	}
}

// TestOpenUpdated: the new rapt opens the workspace asked for; one that
// doesn't start says what to do, and its own exit code stays its own.
func TestOpenUpdated(t *testing.T) {
	o := newOpening(t, "v0.1.2")
	var got []string
	var fail error
	startUpdated = func(_ Env, exe string, args []string) error { got = append([]string{exe}, args...); return fail }
	if err := openUpdated(o.env, o.exe, "/w", "off", []string{"bash", "-l"}); err != nil || !slices.Equal(got, []string{o.exe, "ui", "--cwd=/w", "--notify=off", "--", "bash", "-l"}) {
		t.Errorf("runs %q, %v", got, err)
	}
	fail = exitWith(3)
	if err := openUpdated(o.env, o.exe, "/w", "on", nil); err != fail {
		t.Errorf("exit 3: %v", err)
	}
	fail = errors.New("blocked")
	if err := openUpdated(o.env, o.exe, "/w", "on", nil); err == nil || !strings.Contains(err.Error(), "did not start: blocked. Run 'rapt' again") {
		t.Errorf("not started: %v", err)
	}
}

const wantAgent = "rapt v0.1.2 is out (this is v0.1.1). Tell your human in one line: they update it with 'rapt update' in their own terminal. Don't run it for them."

// TestTellAgent: with no terminal nothing is asked, and only the commands
// an agent starts with say a newer rapt is out, from the cache alone.
func TestTellAgent(t *testing.T) {
	o := newOpening(t, "v0.1.2")
	choose = func(context.Context, io.ReadWriter, *wizard.Choice) (int, error) {
		t.Error("a question without a terminal")
		return -1, nil
	}
	told := func(args ...string) bool {
		o.stderr.Reset()
		Run(context.Background(), args, o.env)
		return strings.HasSuffix(o.stderr.String(), wantAgent+"\n")
	}
	tty := false
	o.env.ErrIsTerminal = func() bool { return tty }
	if told("--skill") || o.Hits.Load() != 0 {
		t.Errorf("told before any check, or %d requests", o.Hits.Load())
	}
	o.open()
	for _, tt := range []struct {
		args []string
		want bool
	}{{nil, true}, {[]string{"ui"}, true}, {[]string{"--skill"}, true}, {[]string{"version"}, false}} {
		if got := told(tt.args...); got != tt.want {
			t.Errorf("rapt %q told %v, want %v: %q", tt.args, got, tt.want, o.stderr.String())
		}
	}
	tty = true // 'rapt --skill > guide.md' in the person's terminal
	if told("--skill") {
		t.Error("the agent's line lands on the person's terminal")
	}
	tty = false
	o.vars["RAPT_NO_UPDATE_CHECK"] = "1"
	if told("--skill") || o.Hits.Load() != 1 {
		t.Errorf("opted out: told, or %d requests, want the opening's 1", o.Hits.Load())
	}
}

// tellSession is a session of o's rapt mcp with two tools: ok, and fails, a
// refusal. call is one tool's result, its texts joined with "|".
func tellSession(t *testing.T, o *opening) (call func(name string) string) {
	t.Helper()
	ctx := context.Background()
	s := sdk.NewServer(&sdk.Implementation{Name: "t"}, nil)
	sdk.AddTool(s, &sdk.Tool{Name: "ok"}, func(context.Context, *sdk.CallToolRequest, struct{}) (*sdk.CallToolResult, any, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "result"}}}, nil, nil
	})
	sdk.AddTool(s, &sdk.Tool{Name: "fails"}, func(context.Context, *sdk.CallToolRequest, struct{}) (*sdk.CallToolResult, any, error) {
		return nil, nil, errors.New("no")
	})
	s.AddReceivingMiddleware(tellOnce(ctx, o.env))
	ct, st := sdk.NewInMemoryTransports()
	if _, err := s.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	c, err := sdk.NewClient(&sdk.Implementation{Name: "c"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return func(name string) string {
		t.Helper()
		r, err := c.CallTool(ctx, &sdk.CallToolParams{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		if r.IsError != (name == "fails") {
			t.Errorf("%s: IsError %v", name, r.IsError)
		}
		var texts []string
		for _, x := range r.Content {
			texts = append(texts, x.(*sdk.TextContent).Text)
		}
		return strings.Join(texts, "|")
	}
}

// TestTellOnce: rapt mcp's agent reads the line after its first tool
// result, once a session, and never on a failure.
func TestTellOnce(t *testing.T) {
	o := newOpening(t, "v0.1.2")
	o.open() // known: the background check answers from the cache
	call := tellSession(t, o)
	told := 0
	for end := time.Now().Add(10 * time.Second); told == 0 && time.Now().Before(end); time.Sleep(time.Millisecond) {
		if got := call("fails"); got != "no" {
			t.Fatalf("a failure tells: %q", got)
		}
		if got := call("ok"); got == "result|"+wantAgent {
			told++
		} else if got != "result" {
			t.Fatalf("ok = %q", got)
		}
	}
	if again := call("ok"); told != 1 || again != "result" {
		t.Errorf("told %d times, then %q", told, again)
	}
}

const switchTo = ", but this session still runs the old one, with its old rules. Tell your human in one line: to switch this session to the new rapt, type /mcp in Claude Code, choose rapt, then Reconnect (or start a new session)."

// TestTellStale: once another rapt is in this one's place, a session says
// so once, on a refusal too, and no more that a newer one is out.
func TestTellStale(t *testing.T) {
	old := update.VersionAt
	t.Cleanup(func() { update.VersionAt = old })
	for name, tt := range map[string]struct {
		latest, current, installed, want string
		first                            string // the tool called first after the update
	}{
		"a result":           {"v0.1.1", "v0.1.1", "v0.1.2", "rapt was updated from v0.1.1 to v0.1.2", "ok"},
		"a refusal":          {"v0.1.1", "v0.1.1", "v0.1.2", "rapt was updated from v0.1.1 to v0.1.2", "fails"},
		"that one was out":   {"v0.1.2", "v0.1.1", "v0.1.2", "rapt was updated from v0.1.1 to v0.1.2", "ok"},
		"an even newer out":  {"v0.1.3", "v0.1.1", "v0.1.2", "rapt was updated from v0.1.1 to v0.1.2", "fails"},
		"an older one":       {"v0.1.1", "v0.1.1", "v0.1.0", "rapt was changed from v0.1.1 to v0.1.0", "ok"},
		"a dev build":        {"v0.1.1", "dev", "", "rapt was updated", "ok"},
		"a dev to a release": {"v0.1.1", "dev", "v0.1.2", "rapt was updated to v0.1.2", "ok"},
	} {
		t.Run(name, func(t *testing.T) {
			update.VersionAt = func(string) (string, error) { return tt.installed, nil }
			o := newOpening(t, tt.latest)
			version.Version = tt.current
			call := tellSession(t, o)
			results := map[string]string{"ok": "result", "fails": "no"}
			if got := call("fails"); got != "no" { // the watch has read the old one
				t.Fatalf("before the update: %q", got)
			}
			o.open() // what is out is known by now
			if err := update.Replace(o.exe, []byte("new rapt"), updateOS); err != nil {
				t.Fatal(err)
			}
			if got, want := call(tt.first), results[tt.first]+"|"+tt.want+switchTo; got != want {
				t.Errorf("after the update: %q, want %q", got, want)
			}
			for range 20 { // the check in the background has its answer meanwhile
				if a, b := call("ok"), call("fails"); a != "result" || b != "no" {
					t.Fatalf("told again: %q, %q", a, b)
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}

// TestTellNoForm: a form's result, which no agent reads, does not use the
// line up.
func TestTellNoForm(t *testing.T) {
	old := update.VersionAt
	t.Cleanup(func() { update.VersionAt = old })
	update.VersionAt = func(string) (string, error) { return "v0.1.2", nil }
	o := newOpening(t, "v0.1.1")
	form := true
	h := tellOnce(context.Background(), o.env)(func(context.Context, string, sdk.Request) (sdk.Result, error) {
		r := &sdk.CallToolResult{}
		if form {
			r.InputRequests = sdk.InputRequestMap{"q": nil}
		}
		return r, nil
	})
	call := func() int {
		res, err := h(context.Background(), "tools/call", nil)
		if err != nil {
			t.Fatal(err)
		}
		return len(res.(*sdk.CallToolResult).Content)
	}
	form = false
	call() // the watch has read the old one
	if err := update.Replace(o.exe, []byte("new rapt"), updateOS); err != nil {
		t.Fatal(err)
	}
	form = true
	if n := call(); n != 0 {
		t.Errorf("a form tells")
	}
	form = false
	if n := call(); n != 1 {
		t.Errorf("after the form: %d lines, want 1", n)
	}
}

// TestUIUpdate drives real binaries in tmux: Enters typed ahead start no
// update, Later opens the old rapt with its notice, and Update now puts
// the new one in place and opens it in the same process, which says once
// another one took its place.
func TestUIUpdate(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not on PATH")
	}
	dir := t.TempDir()
	bin, next := filepath.Join(dir, "rapt"), filepath.Join(dir, "next")
	built := make(chan error, 2)
	for v, to := range map[string]string{"v0.1.1": bin, "v0.1.2": next} {
		go func() {
			out, err := exec.Command("go", "build", "-ldflags", "-X github.com/kubilaygulacdi/rapt/internal/version.Version="+v, "-o", to, "github.com/kubilaygulacdi/rapt/cmd/rapt").CombinedOutput()
			if err != nil {
				err = fmt.Errorf("build rapt %s: %w\n%s", v, err, out)
			}
			built <- err
		}()
	}
	if err := errors.Join(<-built, <-built); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(next)
	if err != nil {
		t.Fatal(err)
	}
	rs := releasetest.New(t, "v0.1.2", b, runtime.GOOS+"/"+runtime.GOARCH)
	srv := httptest.NewServer(rs.Config.Handler) // plain http, which the binary takes on this machine
	defer srv.Close()

	sock := filepath.Join(dir, "tmux")
	tmux := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("tmux", append([]string{"-S", sock, "-f", "/dev/null"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	first, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	pid := ""
	// stop closes the terminal and waits for rapt to clean up.
	stop := func() {
		_ = exec.Command("tmux", "-S", sock, "kill-server").Run()
		for end := time.Now().Add(10 * time.Second); pid != "" && time.Now().Before(end) && exec.Command("ps", "-p", pid).Run() == nil; {
			time.Sleep(20 * time.Millisecond)
		}
	}
	t.Cleanup(stop)
	start := func(argv ...string) {
		t.Helper()
		tmux(append([]string{"new-session", "-d", "-s", "ui", "-x", "140", "-y", "24", "env", "PS1=$ ", "HOME=" + dir, "RAPT_HOME=" + dir, "RAPT_DOWNLOAD_BASE=" + srv.URL}, argv...)...)
		pid = strings.TrimSpace(tmux("display-message", "-p", "-t", "ui", "#{pane_pid}"))
	}
	start("bash", "--norc", "--noprofile")
	keys := func(k ...string) { tmux(append([]string{"send-keys", "-t", "ui"}, k...)...) }
	wait := func(what string) {
		t.Helper()
		var s string
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if s = tmux("capture-pane", "-p", "-t", "ui"); strings.Contains(s, what) {
				return
			}
		}
		t.Fatalf("no %q on screen:\n%s", what, s)
	}
	versionNow := func() string {
		out, _ := exec.Command(bin, "version").Output()
		return strings.Fields(string(out))[1]
	}

	keys(bin+" ui -- bash --norc --noprofile", "Enter", "Enter", "Enter")
	wait("rapt v0.1.2 is out (you have v0.1.1)")
	keys("Enter") // aimed at something else: the question just showed
	time.Sleep(600 * time.Millisecond)
	wait("❯ Update now")
	if v := versionNow(); v != "v0.1.1" {
		t.Fatalf("Enters typed ahead updated rapt to %s", v)
	}
	// A line typed for something else, slowly, opens rapt as it is.
	for _, k := range []string{"n", "p", "m", "Space", "j", "k"} {
		keys(k)
		time.Sleep(100 * time.Millisecond)
	}
	wait("❯ Later")
	time.Sleep(600 * time.Millisecond)
	keys("Enter")
	wait("─ inbox ─")
	if v := versionNow(); v != "v0.1.1" {
		t.Fatalf("a line typed for something else updated rapt to %s", v)
	}
	keys("Enter") // a warning from the start covers the notice until a key
	wait("rapt v0.1.2 is out: run 'rapt update'")
	keys("exit", "Enter")
	wait("[exited: 0]")
	keys("C-p", "q")
	wait("rapt v0.1.2 is out: run 'rapt update'\n$")
	stop()

	start(bin, "ui", "--", "bash", "--norc", "--noprofile")
	wait("❯ Update now")
	time.Sleep(600 * time.Millisecond)
	keys("Enter")
	wait("─ inbox ─")
	if v := versionNow(); v != "v0.1.2" {
		t.Errorf("after Update now rapt is %s", v)
	}
	keys(bin+` version; echo "in $PPID"`, "Enter")
	wait("in " + pid) // the pane's shell is the same process's child
	if s := tmux("capture-pane", "-p", "-t", "ui"); strings.Contains(s, "rapt was") {
		t.Errorf("the new rapt says it was replaced:\n%s", s)
	}
	if err := update.Replace(bin, first, runtime.GOOS); err != nil {
		t.Fatal(err)
	}
	wait("rapt was updated: quit and open it again") // at the inbox's next look: 10 s after a first one that found no hub
}
