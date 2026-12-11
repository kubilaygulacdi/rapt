package cli

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/integration"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// person answers rapt's dialogs in a test: the next of answers for each.
type person struct {
	t     *testing.T
	shown []*sdk.ElicitParams
	next  func(p *sdk.ElicitParams) *sdk.ElicitResult
}

func (h *person) opts() *sdk.ClientOptions {
	return &sdk.ClientOptions{ElicitationHandler: func(_ context.Context, r *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
		h.shown = append(h.shown, r.Params)
		if h.next == nil {
			h.t.Errorf("a dialog showed: %q", r.Params.Message)
			return &sdk.ElicitResult{Action: "cancel"}, nil
		}
		return h.next(r.Params), nil
	}}
}

func choose(c string) func(*sdk.ElicitParams) *sdk.ElicitResult {
	return func(*sdk.ElicitParams) *sdk.ElicitResult {
		return &sdk.ElicitResult{Action: "accept", Content: map[string]any{"choice": c}}
	}
}

func act(a string) func(*sdk.ElicitParams) *sdk.ElicitResult {
	return func(*sdk.ElicitParams) *sdk.ElicitResult { return &sdk.ElicitResult{Action: a} }
}

func sum(s string) string {
	b := sha256.Sum256([]byte(s))
	return hex.EncodeToString(b[:])
}

func init() {
	passwdHome = func() string { return "" } // never the real home
	gateNow = slowClock()                    // every Accept read first, unless a test says otherwise
}

// slowClock is a clock an hour later at each reading.
func slowClock() func() time.Time {
	var mu sync.Mutex
	t := time.Now()
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		t = t.Add(time.Hour)
		return t
	}
}

// gateEnv turns the experiment on for name, and makes the 'rapt mcp' it
// runs one of a rapt ui pane's claude that 'rapt claude-start' recorded
// with hook (claudeStartCmd), with Claude Code's user directory at
// claude.
func gateEnv(t *testing.T, tm *team, name, claude, hook string) map[string]string {
	t.Helper()
	home := tm.homes[name]
	if code := Run(context.Background(), []string{"experiment", "on", "claude-gate"}, Env{Stdout: io.Discard, Stderr: io.Discard,
		Getenv: func(k string) string { return map[string]string{"RAPT_HOME": home}[k] }}); code != 0 {
		t.Fatalf("rapt experiment on: %d", code)
	}
	token := rand.Text()
	shim := filepath.Join(home, "data", "shim", token)
	start, ok := procStart(os.Getppid())
	if !ok {
		t.Fatal("no start time for the test's parent")
	}
	b, _ := json.Marshal(gateRecord{Hook: hook, Start: start})
	writeRepo(t, shim, map[string]string{".lock": "", "gate/on": "", "gate/" + strconv.Itoa(os.Getppid()): string(b)})
	for _, d := range []string{filepath.Join(home, "data"), filepath.Join(home, "data", "shim"), shim, filepath.Join(shim, "gate")} {
		if err := os.Chmod(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	lock, err := os.Open(filepath.Join(shim, ".lock"))
	if err == nil {
		err = safefs.Lock(lock, safefs.LockEx|safefs.LockNB)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close() })
	return map[string]string{"RAPT_SHIM": token, "CLAUDE_CONFIG_DIR": claude, "HOME": t.TempDir()}
}

// grepLine is the line of s holding each of subs.
func grepLine(s string, subs ...string) string {
	for l := range strings.Lines(s) {
		all := true
		for _, sub := range subs {
			all = all && strings.Contains(l, sub)
		}
		if all {
			return l
		}
	}
	return ""
}

// TestClaudeStart: 'rapt claude-start', which a gate workspace's claude
// script runs right before exec, records that claude (its parent) with the
// hook Claude Code reads at its start, only with the experiment on, in a
// live gate workspace, and without a flag of the person's that adds to or
// replaces rapt's.
func TestClaudeStart(t *testing.T) {
	tm, _, _, _ := agentTeam(t)
	claude := t.TempDir()
	e := gateEnv(t, tm, "ada", claude, "old")
	record := filepath.Join(tm.homes["ada"], "data", "shim", e["RAPT_SHIM"], "gate", strconv.Itoa(os.Getppid()))
	noTTY := false // claude's standard input is no terminal
	start := func(args ...string) (hook string, ok bool) {
		t.Helper()
		writeRepo(t, filepath.Dir(record), map[string]string{filepath.Base(record): `{"hook":"","start":"stale"}`})
		if code := Run(context.Background(), append([]string{"claude-start", "--"}, args...), Env{Stdout: io.Discard, Stderr: io.Discard,
			Getenv: func(k string) string {
				if v, ok := e[k]; ok {
					return v
				}
				return map[string]string{"RAPT_HOME": tm.homes["ada"]}[k]
			},
			Getwd:      func() (string, error) { return claude, nil },
			IsTerminal: func() bool { return !noTTY },
		}); code != 0 {
			t.Fatalf("claude-start %q: %d", args, code)
		}
		b, err := os.ReadFile(record)
		var r gateRecord
		if err == nil {
			err = json.Unmarshal(b, &r)
		}
		if now, _ := procStart(os.Getppid()); err == nil && r.Start != now {
			t.Errorf("claude-start %q: recorded start %q, want %q", args, r.Start, now)
		}
		return r.Hook, err == nil
	}
	on := filepath.Join(filepath.Dir(record), "on")
	// Only in a directory whose .claude rapt ui guards: none listed (a
	// gate/on of an older rapt), then another one.
	for _, dirs := range []string{"", filepath.Join(t.TempDir(), "other") + "\n"} {
		writeRepo(t, filepath.Dir(on), map[string]string{"on": dirs})
		if _, ok := start(); ok {
			t.Errorf("recorded in %s, with gate/on %q", claude, dirs)
		}
	}
	writeRepo(t, filepath.Dir(on), map[string]string{"on": t.TempDir() + "\n" + claude + "\n"})
	if hook, ok := start("--model", "x", "a prompt"); !ok || hook != "" {
		t.Errorf("no hook: %q, %v", hook, ok)
	}
	// A permission mode keeps the gate: no mode answers a dialog, auto
	// included (Claude Code 2.1.329 waits for the person).
	for _, m := range [][]string{{"--permission-mode", "auto"}, {"--permission-mode=auto"}} {
		if _, ok := start(m...); !ok {
			t.Errorf("%q: not recorded", m)
		}
	}
	writeRepo(t, claude, map[string]string{"settings.json": `{"hooks":{"Elicitation":[]}}`})
	if hook, ok := start(); !ok || hook != filepath.Join(claude, "settings.json") {
		t.Errorf("a hook: %q, %v", hook, ok)
	}
	for _, f := range []string{"--settings={}", "--settings", "--add-dir=/x", "--plugin-dir", "--agents={}", "--setting-sources=user",
		"-p", "--print", "--input-format=stream-json", "--output-format", "--output-format=json"} {
		if _, ok := start("-c", f); ok {
			t.Errorf("%s: recorded", f)
		}
	}
	// A claude whose input is no terminal is a headless one, run through
	// the shim by a command: no person sits at its dialog.
	noTTY = true
	if _, ok := start(); ok {
		t.Error("recorded with no terminal")
	}
	noTTY = false
	Run(context.Background(), []string{"experiment", "off", "claude-gate"}, Env{Stdout: io.Discard, Stderr: io.Discard,
		Getenv: func(k string) string { return map[string]string{"RAPT_HOME": tm.homes["ada"]}[k] }})
	if _, ok := start(); ok {
		t.Error("recorded with the experiment off")
	}
	gateEnv(t, tm, "ada", claude, "") // on again
	os.Remove(filepath.Join(filepath.Dir(record), "on"))
	if _, ok := start(); ok {
		t.Error("recorded without the workspace's gate")
	}
}

// TestClaudeHooks: rapt reads ~/.claude by the user database too, so an
// environment's $HOME or $CLAUDE_CONFIG_DIR can't move it away.
func TestClaudeHooks(t *testing.T) {
	passwd, env := t.TempDir(), t.TempDir()
	defer func(old func() string) { passwdHome = old }(passwdHome)
	passwdHome = func() string { return passwd }
	s := claudeHooks(context.Background(), Env{Getenv: func(k string) string {
		return map[string]string{"HOME": env, "USERPROFILE": env, "CLAUDE_CONFIG_DIR": filepath.Join(env, "c")}[k]
	}})
	want := []string{filepath.Join(env, ".claude"), filepath.Join(passwd, ".claude"), filepath.Join(env, "c")}
	if !slices.Equal(s.Homes, want) {
		t.Errorf("Homes = %q, want %q", s.Homes, want)
	}
}

// TestExperiment: claude-gate is on by default; 'rapt experiment' turns it on and off in rapt's
// config directory, 0600, and lists what is on.
func TestExperiment(t *testing.T) {
	home := t.TempDir()
	run := func(args ...string) (string, int) {
		var out strings.Builder
		code := Run(context.Background(), append([]string{"experiment"}, args...), Env{Stdout: &out, Stderr: io.Discard,
			Getenv: func(k string) string { return map[string]string{"RAPT_HOME": home}[k] }})
		return out.String(), code
	}
	p := config.Paths{Config: filepath.Join(home, "config")}
	if out, _ := run(); !experimentOn(p, "claude-gate") || out != "claude-gate\n" {
		t.Errorf("not on by default: %q", out)
	}
	for _, c := range []struct {
		args []string
		code int
		on   bool
	}{
		{[]string{"on", "claude-gate"}, 0, true}, {[]string{"on", "claude-gate"}, 0, true}, {[]string{"on", "other"}, 2, true},
		{[]string{"on"}, 2, true}, {[]string{"off", "claude-gate"}, 0, false}, {[]string{"maybe", "claude-gate"}, 2, false},
	} {
		if _, code := run(c.args...); code != c.code || experimentOn(p, "claude-gate") != c.on {
			t.Errorf("%q: exit %d, on %v", c.args, code, experimentOn(p, "claude-gate"))
		}
	}
	if out, _ := run(); out != "" {
		t.Errorf("list, off: %q", out)
	}
	run("on", "claude-gate")
	if out, _ := run(); out != "claude-gate\n" {
		t.Errorf("list: %q", out)
	}
	if st, err := os.Stat(filepath.Join(p.Config, "experiments")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("experiments: %v, %v", st, err)
	}
	// Only no file at all is the default: an empty one, as 'rapt experiment
	// off' left it before claude-gate was on by default, and one rapt can't
	// read are off.
	for name, make := range map[string]func(string) error{
		"empty":      func(f string) error { return os.WriteFile(f, nil, 0o600) },
		"unreadable": func(f string) error { return os.Mkdir(f, 0o700) },
	} {
		f := filepath.Join(p.Config, "experiments")
		os.RemoveAll(f)
		if err := make(f); err != nil {
			t.Fatal(err)
		}
		if experimentOn(p, "claude-gate") {
			t.Errorf("an %s experiments file: on", name)
		}
	}
}

// TestGateOn: rapt ui gives the gate on Linux and macOS, turned on,
// whatever Claude Code's sandbox does there; never on Windows.
func TestGateOn(t *testing.T) {
	for _, c := range []struct {
		goos     string
		on, want bool
	}{
		{"linux", true, true},
		{"darwin", true, true},
		{"windows", true, false},
		{"linux", false, false},
		{"darwin", false, false},
	} {
		if got := gateOn(c.goos, c.on); got != c.want {
			t.Errorf("gateOn(%+v) = %v", c, got)
		}
	}
}

// TestProcStart: a process's start time is known while it runs, the same
// each time, and differs between processes started apart; none for a PID
// that runs nothing.
func TestProcStart(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no start times here")
	}
	me, ok := procStart(os.Getpid())
	again, _ := procStart(os.Getpid())
	if !ok || me == "" || me != again {
		t.Fatalf("procStart(me) = %q, %v; again %q", me, ok, again)
	}
	cmd := exec.Command("sleep", "5")
	time.Sleep(50 * time.Millisecond) // Linux counts in ticks, 1/100 s
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	child, ok := procStart(cmd.Process.Pid)
	a, errA := strconv.ParseFloat(me, 64)
	b, errB := strconv.ParseFloat(child, 64)
	if !ok || errA != nil || errB != nil || b <= a {
		t.Errorf("child started at %q, %v, not after me at %q", child, ok, me)
	}
	if _, ok := procStart(1 << 30); ok {
		t.Error("a start time for no process")
	}
}

// TestGateCheck: with the experiment on, 'rapt integration status' has a
// claude-gate line that names the hook file keeping rapt's dialog closed,
// which the dialog's fallback line leaves out; none with it off.
func TestGateCheck(t *testing.T) {
	home, claude, wd := t.TempDir(), t.TempDir(), t.TempDir()
	vars := map[string]string{"RAPT_HOME": home, "CLAUDE_CONFIG_DIR": claude, "HOME": wd}
	env := Env{Stdout: io.Discard, Stderr: io.Discard,
		Getenv: func(k string) string { return vars[k] },
		Getwd:  func() (string, error) { return wd, nil },
	}
	want := integration.Check{Name: "claude-gate", OK: true, Detail: "on: no hook file here could answer its dialog in a rapt ui pane"}
	if c := gateCheck(context.Background(), env); runtime.GOOS == "windows" && c != nil || runtime.GOOS != "windows" && (len(c) != 1 || !reflect.DeepEqual(c[0], want)) {
		t.Errorf("on by default: %+v", c) // on Windows, no line
	}
	if code := Run(context.Background(), []string{"experiment", "off", "claude-gate"}, env); code != 0 {
		t.Fatalf("rapt experiment off: %d", code)
	}
	if c := gateCheck(context.Background(), env); c != nil {
		t.Errorf("experiment off: %+v", c)
	}
	if code := Run(context.Background(), []string{"experiment", "on", "claude-gate"}, env); code != 0 {
		t.Fatalf("rapt experiment on: %d", code)
	}
	if runtime.GOOS == "windows" {
		want = integration.Check{Name: "claude-gate", Detail: "on, but not on Windows: drafts wait in rapt's inbox"}
	}
	if c := gateCheck(context.Background(), env); len(c) != 1 || !reflect.DeepEqual(c[0], want) {
		t.Errorf("no hook: %+v", c)
	}
	if runtime.GOOS == "windows" {
		return
	}
	writeRepo(t, claude, map[string]string{"settings.json": `{"hooks":{"Elicitation":[]}}`})
	if c := gateCheck(context.Background(), env); len(c) != 1 || c[0].OK || c[0].Detail != filepath.Join(claude, "settings.json")+" could name an Elicitation hook, which could answer its dialog in your place, so the dialog stays closed: change or remove it, then restart claude" {
		t.Errorf("a hook: %+v", c)
	}
	os.Remove(filepath.Join(claude, "settings.json"))
	vars["CLAUDE_CODE_PLUGIN_SEED_DIR"] = filepath.Join(wd, "seed")
	if c := gateCheck(context.Background(), env); len(c) != 1 || c[0].OK || !strings.HasPrefix(c[0].Detail, "$CLAUDE_CODE_PLUGIN_SEED_DIR could name") {
		t.Errorf("plugins moved: %+v", c)
	}
}
