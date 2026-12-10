package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/responder"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
	"github.com/kubilaygulacdi/rapt/internal/wake"
)

// runHook runs rapt with args, a fake environment and stdin.
func runHook(t *testing.T, env map[string]string, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = Run(context.Background(), args, Env{
		Stdout: &out, Stderr: &errOut, Stdin: strings.NewReader(stdin),
		Getenv: func(k string) string { return env[k] },
	})
	return code, out.String(), errOut.String()
}

func TestWakeCmd(t *testing.T) {
	home := t.TempDir()
	const token = "ABCDEFGHIJKLMNOPQRSTUVWX23"
	shim := filepath.Join(home, "data", "shim", token)
	if err := os.MkdirAll(shim, 0o700); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"RAPT_HOME": home, "RAPT_SHIM": token, "RAPT_PANE": "1:2", "CLAUDE_PROJECT_DIR": filepath.Join(home, "core-api")}
	dir, _ := wake.Dir(shim, "1:2")
	lock, err := wake.Arm(dir)
	if err != nil {
		t.Fatal(err)
	}
	ev := wake.Event{Kind: wake.Answer, Thread: "T-7f3k9q", From: "bora", Project: "core-api", Session: "sess-2"}
	if err := wake.Queue(dir, ev); err != nil {
		t.Fatal(err)
	}
	// Another watcher serves the pane: this one ends at once, silently.
	if code, out, errOut := runHook(t, env, `{"hook_event_name":"Stop"}`, "wake"); code != 0 || out != "" || errOut != "" {
		t.Errorf("with the pane armed: %d %q %q", code, out, errOut)
	}
	lock.Close()
	// The watcher serves the session its hook input names: the event
	// queued for it shows.
	code, out, errOut := runHook(t, env, `{"hook_event_name":"SessionStart","session_id":"sess-2"}`, "wake")
	if code != 2 || out != "" || errOut != wake.Message([]wake.Event{ev}) {
		t.Errorf("rapt wake: %d %q, stderr %q", code, out, errOut)
	}
	if got := wake.Session(dir); got != "sess-2" {
		t.Errorf("the watcher recorded session %q, want sess-2", got)
	}
	if got := wake.Root(dir); got != env["CLAUDE_PROJECT_DIR"] {
		t.Errorf("the watcher recorded the session's project %q, want %q", got, env["CLAUDE_PROJECT_DIR"])
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 3 || ents[0].Name() != "lock" || ents[1].Name() != "root" || ents[2].Name() != "session" {
		t.Errorf("the queue still holds %v", ents)
	}

	// Not a claude of a rapt ui pane: exit 0 at once, and nothing made.
	other := filepath.Join(home, "data", "shim", "ZZZZZZZZZZZZZZZZZZZZZZZZZZ")
	for name, e := range map[string]map[string]string{
		"no RAPT_SHIM":           {"RAPT_HOME": home, "RAPT_PANE": "1:2"},
		"a RAPT_SHIM path":       {"RAPT_HOME": home, "RAPT_SHIM": "../shim/" + token, "RAPT_PANE": "1:2"},
		"no RAPT_PANE":           {"RAPT_HOME": home, "RAPT_SHIM": token},
		"a RAPT_PANE path":       {"RAPT_HOME": home, "RAPT_SHIM": token, "RAPT_PANE": "../../x"},
		"a workspace gone":       {"RAPT_HOME": home, "RAPT_SHIM": filepath.Base(other), "RAPT_PANE": "1:2"},
		"no rapt home":           {"RAPT_HOME": "relative", "RAPT_SHIM": token, "RAPT_PANE": "1:2"},
		"another rapt home":      {"RAPT_HOME": t.TempDir(), "RAPT_SHIM": token, "RAPT_PANE": "1:2"},
		"a pane id out of range": {"RAPT_HOME": home, "RAPT_SHIM": token, "RAPT_PANE": "1:12345678901"},
	} {
		if code, out, errOut := runHook(t, e, "", "wake"); code != 0 || out != "" || errOut != "" {
			t.Errorf("%s: %d %q %q", name, code, out, errOut)
		}
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Errorf("rapt wake made a gone workspace's shim: %v", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(shim, 0o755); err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := runHook(t, env, "", "wake"); code != 0 || errOut != "" {
			t.Errorf("a shim others can read: %d %q", code, errOut)
		}
	}
}

func TestWakeHidden(t *testing.T) {
	if _, out, _ := run(t, nil, "help"); strings.Contains(out, "wake") {
		t.Errorf("rapt help lists wake:\n%s", out)
	}
	if code, out, _ := run(t, nil, "help", "wake"); code != 0 || !strings.Contains(out, "Usage: rapt wake\n") {
		t.Errorf("rapt help wake: %d\n%s", code, out)
	}
}

func TestWakeSettings(t *testing.T) {
	const exe = "/opt/rapt bin/rapt"
	type hooks map[string][]struct {
		Matcher string
		Hooks   []map[string]any
	}
	var s struct {
		Hooks           hooks
		Permissions     struct{ Allow, Deny []string }
		Sandbox         struct{ Enabled bool }
		DisableAllHooks *bool
	}
	for _, rules := range []string{`{"permissions":{"deny":["Read(//data/**)"]},"sandbox":{"enabled":true}}`, ""} {
		s.Hooks, s.Permissions.Deny = nil, nil
		if err := json.Unmarshal([]byte(wakeSettings(exe, rules)), &s); err != nil {
			t.Fatal(err)
		}
		if rules != "" && (!slices.Equal(s.Permissions.Deny, []string{"Read(//data/**)"}) || !s.Sandbox.Enabled) {
			t.Errorf("rapt's rules lost: %+v", s)
		}
		if !slices.Equal(s.Permissions.Allow, []string{"mcp__rapt__rapt_read", "mcp__rapt__rapt_known"}) || len(s.Hooks) != 3 {
			t.Errorf("allow %q, hooks %v", s.Permissions.Allow, s.Hooks)
		}
		// A repo's settings, below --settings, can't turn rapt's hooks off.
		if s.DisableAllHooks == nil || *s.DisableAllHooks {
			t.Errorf("disableAllHooks %v, want false", s.DisableAllHooks)
		}
		for _, ev := range []string{"SessionStart", "UserPromptSubmit", "Stop"} { // the watcher
			h := s.Hooks[ev]
			if len(h) != 1 || len(h[0].Hooks) != 1 || h[0].Matcher != "" {
				t.Fatalf("%s: %+v", ev, h)
			}
			got, _ := json.Marshal(h[0].Hooks[0])
			if want := `{"args":["wake"],"asyncRewake":true,"command":"/opt/rapt bin/rapt","timeout":604800,"type":"command"}`; string(got) != want {
				t.Errorf("%s hook %s, want %s", ev, got, want)
			}
		}
	}
}

// TestParentAlive: the watcher's session ends when its claude does. On
// Unix an orphan gets another parent PID. Windows keeps the dead parent's
// PID, so there the process under it must still run and be the one
// created when the watcher started, not a newer one given the PID.
func TestParentAlive(t *testing.T) {
	t0 := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	type state struct {
		at      time.Time
		running bool
	}
	for _, c := range []struct {
		name  string
		start state   // the parent when the watcher starts
		then  []state // later polls
		want  []bool
	}{
		{"claude runs", state{t0, true}, []state{{t0, true}, {t0, true}}, []bool{true, true}},
		{"claude exits", state{t0, true}, []state{{t0, true}, {time.Time{}, false}}, []bool{true, false}},
		{"its PID taken by another", state{t0, true}, []state{{t0.Add(time.Minute), true}}, []bool{false}},
		{"gone before the watcher looked", state{time.Time{}, false}, []state{{t0, true}}, []bool{false}},
	} {
		polls := append([]state{c.start}, c.then...)
		n := 0
		created := func(pid int) (time.Time, bool) {
			if pid != 4242 {
				t.Fatalf("%s: asked for pid %d", c.name, pid)
			}
			s := polls[min(n, len(polls)-1)]
			n++
			return s.at, s.running
		}
		// The parent PID stays 4242 on Windows, whatever became of it.
		alive := parentAlive("windows", func() int { return 4242 }, created)
		for i, want := range c.want {
			if got := alive(); got != want {
				t.Errorf("%s: poll %d alive %v, want %v", c.name, i, got, want)
			}
		}
	}
	ppid := 4242
	alive := parentAlive("linux", func() int { return ppid }, func(int) (time.Time, bool) { t.Fatal("Unix asked for a creation time"); return time.Time{}, false })
	if !alive() {
		t.Error("linux: the parent reads gone")
	}
	ppid = 1 // an orphan's new parent
	if alive() {
		t.Error("linux: an orphan reads alive")
	}
}

// TestSessionAttend: an attention event goes to the session that drafted
// in the thread, else to the first armed one in the project on my side,
// else to the first armed one; never to a pane whose foreground is no
// claude with rapt's rules or whose session does not wait. A draft a
// pane's claude made itself waits untold: that session tells the person.
func TestSessionAttend(t *testing.T) {
	home := t.TempDir()
	core, billing := repo(t, "core-api", "https://example.com/team/core-api.git"), repo(t, "billing", "https://example.com/team/billing.git")
	paths := config.Paths{Config: filepath.Join(home, "config")}
	for slug, dir := range map[string]string{"core-api": core, "billing": billing} {
		if err := responder.SaveProject(paths, slug, responder.LocalProject{Path: dir, Branch: "main"}); err != nil {
			t.Fatal(err)
		}
	}
	shim := filepath.Join(home, "data", "shim", "ABCDEFGHIJKLMNOPQRSTUVWX23")
	if err := os.MkdirAll(shim, 0o700); err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{}
	for id, p := range map[string]struct {
		root  string
		armed bool
	}{"1:2": {core, true}, "1:3": {billing, true}, "1:4": {core, false}, "1:6": {"", true}} {
		dir, _ := wake.Dir(shim, id)
		lock, err := wake.Arm(dir)
		if err != nil {
			t.Fatal(err)
		}
		if p.root != "" {
			wake.SetRoot(dir, p.root)
		}
		if p.armed {
			t.Cleanup(func() { lock.Close() })
		} else {
			lock.Close()
		}
		dirs[id] = dir
	}
	if err := wake.Asked(dirs["1:3"], "T-7f3k9q"); err != nil {
		t.Fatal(err)
	}
	if err := wake.Drafted(dirs["1:3"], "T-9c2d5e", 2); err != nil {
		t.Fatal(err)
	}
	env := Env{
		Getenv: func(k string) string { return map[string]string{"RAPT_HOME": home}[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		},
	}
	for _, c := range []struct {
		name    string
		thread  string
		need    string
		seq     int
		mine    string
		claudes []string
		to      string // "" none
	}{
		{"the pane that asked", "T-7f3k9q", "reply", 2, "core-api", []string{"1:6", "1:2", "1:3"}, "1:3"},
		{"the pane that asked runs no claude now", "T-7f3k9q", "reply", 2, "core-api", []string{"1:6", "1:2"}, "1:2"},
		{"a pane of my project", "T-9c2d5e", "reply", 3, "core-api", []string{"1:6", "1:4", "1:2"}, "1:2"},
		{"any pane", "T-9c2d5e", "reply", 3, "", []string{"1:6", "1:2"}, "1:6"},
		{"none waits", "T-9c2d5e", "reply", 3, "core-api", []string{"1:4"}, ""},
		{"a reply claude drafted", "T-9c2d5e", "reply", 2, "core-api", []string{"1:2", "1:3"}, ""},
		{"a request claude drafted", "T-9c2d5e", "send", 2, "core-api", []string{"1:2", "1:3"}, ""},
		{"an answer to deliver there", "T-9c2d5e", "deliver", 2, "core-api", []string{"1:2"}, "1:2"},
	} {
		a := inbox.Attention{Thread: c.thread, Need: c.need, Seq: c.seq, Other: "ada", Project: "core-api", Mine: c.mine}
		sessionAttend(env, shim, func() []string { return c.claudes })(context.Background(), a)
		for id, dir := range dirs {
			ents, _ := filepath.Glob(filepath.Join(dir, "*.event"))
			want := 0
			if id == c.to {
				want = 1
			}
			if len(ents) != want {
				t.Errorf("%s: pane %s holds %d events, want %d", c.name, id, len(ents), want)
			}
			for _, e := range ents {
				b, _ := os.ReadFile(e)
				if w := `{"kind":"attention","need":"` + c.need + `","thread":"` + c.thread + `","from":"ada","project":"core-api"}`; string(b) != w {
					t.Errorf("%s: event %s, want %s", c.name, b, w)
				}
				os.Remove(e)
			}
		}
	}
}

// TestTUIAttend: a draft that newly waits for my OK in the inbox is told
// to my session with the other side's handle, the project asked and the
// project on my side: Bora's answer in his Inbox, Ada's note in her Outbox.
func TestTUIAttend(t *testing.T) {
	tm := newTeam(t, "ada", "bora")
	tm.run("ada", "", exitOK, "", "", "hub", "init", tm.remote)
	tm.run("bora", "", exitOK, "", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
	tm.run("ada", "", exitOK, "", "", "team", "approve", "--fingerprint", tm.fp("bora"), "bora")
	tm.wd["bora"] = repo(t, "core-api", "https://example.com/team/core-api.git")
	tm.run("bora", "", exitOK, "", "", "register", "project", "--allow", "ada,bora", "--description", "Refunds and payments.")
	tm.run("ada", "", exitOK, "Approved core-api v1.", "", "project", "approve", "--fingerprint", tm.fp("bora"), "core-api")
	thread := threadRe.FindString(callTool(t, mcpSession(t, tm, "ada"), "rapt_draft_request", goodArgs, false, ""))
	tm.run("ada", thread+"\n", exitOK, "Sent threads/", "", "approve", thread)
	var told []inbox.Attention
	attend := func(d *inbox.Deps) {
		d.Attend = func(_ context.Context, a inbox.Attention) { told = append(told, a) }
	}
	bora, ada := newTUIWith(t, tm, "bora", nil, attend), newTUIWith(t, tm, "ada", nil, attend)
	dir := t.TempDir()
	for name, body := range map[string]string{"ans.md": ansBody, "note.md": "Thanks.\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tm.run("bora", "", exitOK, "Drafted the answer in thread "+thread, "", "reply", "--file", filepath.Join(dir, "ans.md"), thread)
	tm.run("ada", "", exitOK, "at seq 2", "", "note", "--file", filepath.Join(dir, "note.md"), thread)
	bora.poll()
	ada.poll()
	want := []inbox.Attention{
		{Thread: thread, Need: "reply", Seq: 2, Other: "ada", Project: "core-api", Mine: "core-api"},
		{Thread: thread, Need: "send", Seq: 2, Other: "bora", Project: "core-api"},
	}
	if !slices.Equal(told, want) {
		t.Errorf("told %+v\nwant %+v", told, want)
	}
}

// TestSessionHand: a document the person gave to their agent goes to their
// claude waiting for rapt in the project on their side, first one that
// drafted in the thread, as an event with ids only; with none waiting, it
// says the project's folder to open a claude in.
func TestSessionHand(t *testing.T) {
	home := t.TempDir()
	core, billing := repo(t, "core-api", "https://example.com/team/core-api.git"), repo(t, "billing", "https://example.com/team/billing.git")
	paths := config.Paths{Config: filepath.Join(home, "config")}
	for slug, dir := range map[string]string{"core-api": core, "billing": billing} {
		if err := responder.SaveProject(paths, slug, responder.LocalProject{Path: dir, Branch: "main"}); err != nil {
			t.Fatal(err)
		}
	}
	shim := filepath.Join(home, "data", "shim", "ABCDEFGHIJKLMNOPQRSTUVWX23")
	if err := os.MkdirAll(shim, 0o700); err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{}
	for id, p := range map[string]struct {
		root  string
		armed bool
	}{"1:2": {core, true}, "1:3": {core, true}, "1:4": {billing, true}, "1:5": {core, false}} {
		dir, _ := wake.Dir(shim, id)
		lock, err := wake.Arm(dir)
		if err != nil {
			t.Fatal(err)
		}
		wake.SetRoot(dir, p.root)
		if p.armed {
			t.Cleanup(func() { lock.Close() })
		} else {
			lock.Close()
		}
		dirs[id] = dir
	}
	if err := wake.Asked(dirs["1:3"], "T-d0c5aa"); err != nil {
		t.Fatal(err)
	}
	env := Env{
		Getenv: func(k string) string { return map[string]string{"RAPT_HOME": home}[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		},
	}
	for _, c := range []struct {
		name    string
		mine    string
		claudes []string
		to      string // "" none
		open    string
	}{
		{"the pane that drafted in the thread", "core-api", []string{"1:4", "1:2", "1:3"}, "1:3", ""},
		{"a pane of my project", "core-api", []string{"1:4", "1:2"}, "1:2", ""},
		{"none of my project waits", "core-api", []string{"1:4", "1:5"}, "", core},
		{"no project on my side: any", "", []string{"1:4"}, "1:4", ""},
		{"no project, no claude", "", nil, "", ""},
	} {
		h := inbox.Handover{Thread: "T-d0c5aa", Seq: 2, From: "ada", By: "bora", Project: "core-api", Mine: c.mine}
		pane, open := sessionHand(env, shim, func() []string { return c.claudes })(context.Background(), h)
		if pane != c.to || open != c.open {
			t.Errorf("%s: pane %q, open %q; want %q, %q", c.name, pane, open, c.to, c.open)
		}
		for id, dir := range dirs {
			ents, _ := filepath.Glob(filepath.Join(dir, "*.event"))
			if want := map[bool]int{true: 1}[id == c.to]; len(ents) != want {
				t.Errorf("%s: pane %s holds %d events, want %d", c.name, id, len(ents), want)
			}
			for _, e := range ents {
				b, _ := os.ReadFile(e)
				if w := `{"kind":"document","thread":"T-d0c5aa","from":"ada","project":"core-api","seq":2,"by":"bora"}`; string(b) != w {
					t.Errorf("%s: event %s, want %s", c.name, b, w)
				}
				os.Remove(e)
			}
		}
	}
	// Each hand to a session is audited, naming the pane.
	es, err := audit.New(audit.Path(config.Paths{Data: filepath.Join(home, "data")})).Read()
	var got []string
	for _, e := range es {
		got = append(got, string(e.Event)+" "+e.Thread+" "+e.Detail)
	}
	if want := []string{
		"document.handed_to_session T-d0c5aa seq 2, to the claude of pane 1:3",
		"document.handed_to_session T-d0c5aa seq 2, to the claude of pane 1:2",
		"document.handed_to_session T-d0c5aa seq 2, to the claude of pane 1:4",
	}; err != nil || !slices.Equal(got, want) {
		t.Errorf("audit log %q (%v), want %q", got, err, want)
	}
}
