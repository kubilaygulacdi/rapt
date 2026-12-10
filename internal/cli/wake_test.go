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
	"github.com/kubilaygulacdi/rapt/internal/message"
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
	ev := wake.Event{Kind: wake.Request, Thread: "T-7f3k9q", From: "ada", Project: "core-api", FromProject: "checkout-web", Session: "sess-2"}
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

func TestWakeGuardCmd(t *testing.T) {
	repo := t.TempDir()
	home := filepath.Join(repo, ".rapt-home")
	env := map[string]string{"RAPT_HOME": home, "CLAUDE_PROJECT_DIR": repo}
	read := func(p string) string {
		b, _ := json.Marshal(map[string]any{"tool_name": "Read", "cwd": repo, "tool_input": map[string]string{"file_path": p}})
		return string(b)
	}
	for _, tt := range []struct {
		name, input string
		env         map[string]string
		code        int
	}{
		{"in a repo that is no project here", read(filepath.Join(repo, "main.go")), env, 2},
		{"outside", read(filepath.Join(filepath.Dir(repo), "x")), env, 2},
		{"rapt's data", read(filepath.Join(home, "data", "key.pem")), env, 2},
		{"rapt's config", read(filepath.Join(home, "config", "key.pem")), env, 2},
		{"no project dir", read(filepath.Join(repo, "main.go")), map[string]string{"RAPT_HOME": home}, 2},
		{"no rapt home", read(filepath.Join(repo, "main.go")), map[string]string{"RAPT_HOME": "relative", "CLAUDE_PROJECT_DIR": repo}, 2},
		{"a secret by rapt's globs", read(filepath.Join(repo, "deploy", ".env.local")), env, 2},
		{"a key by rapt's globs", read(filepath.Join(repo, "certs", "server.pem")), env, 2},
		{"rapt_request in the main session", `{"tool_name":"mcp__rapt__rapt_request","tool_input":{"thread":"T-7f3k9q"}}`, env, 2},
	} {
		code, out, errOut := runHook(t, tt.env, tt.input, "wake", "--guard")
		if code != tt.code || out != "" || (code == 0) != (errOut == "") {
			t.Errorf("%s: %d %q, stderr %q", tt.name, code, out, errOut)
		}
	}
}

// TestWakeGuardPolicy: in a project mapped here, the research agent reads
// only what a responder's snapshot holds: the tip of its mapped branch,
// with, while the folder is on that branch, what the folder holds over it
// (local changes, untracked files, ignored .md files), not under .git, not
// named by rapt's globs or by the tip's .rapt/deny (an uncommitted edit of
// it changes nothing), and, for several projects of one repo, what each of
// them may read: one whose folder is on another branch, only files of its
// tip unchanged on disk. A policy the guard can't read refuses all.
func TestWakeGuardPolicy(t *testing.T) {
	tm, core, _, _ := agentTeam(t)
	gitDo(t, core, "checkout", "-q", "main")
	writeRepo(t, core, map[string]string{".rapt/deny": "config/\n", ".gitignore": "*.sql\nplan.md\n", "config/app.yml": "a: 1\n", "docs/api.md": "x\n"})
	gitDo(t, core, "add", ".")
	gitDo(t, core, "commit", "-q", "-m", "policy")
	gitDo(t, core, "checkout", "-q", "-b", "other")
	writeRepo(t, core, map[string]string{".rapt/deny": "docs/\n"})
	gitDo(t, core, "commit", "-q", "-am", "another policy")
	gitDo(t, core, "checkout", "-q", "main")
	writeRepo(t, core, map[string]string{".rapt/deny": "# loosened, not committed\n", "dump.sql": "insert\n", "notes.txt": "draft\n", "plan.md": "# ignored, read\n"})
	// A second project of the same repo, answered from branch other.
	if err := responder.SaveProject(config.Paths{Config: filepath.Join(tm.homes["bora"], "config")}, "core-api-v2", responder.LocalProject{Path: core, Branch: "other"}); err != nil {
		t.Fatal(err)
	}
	read := func(rel string) string {
		b, _ := json.Marshal(map[string]any{"tool_name": "Read", "cwd": core, "tool_input": map[string]string{"file_path": filepath.Join(core, rel)}})
		return string(b)
	}
	env := map[string]string{"CLAUDE_PROJECT_DIR": core}
	// .rapt/deny, changed on disk, and notes.txt, untracked, are in what
	// core-api reads, on main, but not in what core-api-v2 reads: other's tip.
	for rel, want := range map[string]int{"src/refunds/job.go": 0, ".rapt/deny": 2, "config/app.yml": 2, "Config/App.yml": 2, "docs/api.md": 2,
		"dump.sql": 2, "notes.txt": 2, "plan.md": 2, ".git/config": 2, ".git/HEAD": 2} {
		if code, _, errOut := raptHook(tm, "bora", env, read(rel), "wake", "--guard"); code != want {
			t.Errorf("Read %s: %d %q, want %d", rel, code, errOut, want)
		}
	}
	// Each refusal says its own reason.
	for rel, why := range map[string]string{
		"dump.sql":       "git ignores it, and it is neither a .md file nor named in the tip's .rapt/include",
		"config/app.yml": "the project's .rapt/deny",
		"notes.txt":      "it is not in the tip of other, and " + core + " is on main: only other's committed files were read",
		".rapt/deny":     "it differs on disk from the tip of other",
	} {
		if _, _, errOut := raptHook(tm, "bora", env, read(rel), "wake", "--guard"); !strings.Contains(errOut, why) || rel == "dump.sql" && strings.Contains(errOut, ".rapt/deny") {
			t.Errorf("Read %s: %q, want the reason %q", rel, errOut, why)
		}
	}
	// With core-api alone, on main: its folder over its tip.
	if err := responder.SaveProject(config.Paths{Config: filepath.Join(tm.homes["bora"], "config")}, "core-api-v2", responder.LocalProject{Path: core, Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]int{".rapt/deny": 0, "notes.txt": 0, "plan.md": 0, "dump.sql": 2, "config/app.yml": 2} {
		if code, _, errOut := raptHook(tm, "bora", env, read(rel), "wake", "--guard"); code != want {
			t.Errorf("on main: Read %s: %d %q, want %d", rel, code, errOut, want)
		}
	}
	if err := responder.SaveProject(config.Paths{Config: filepath.Join(tm.homes["bora"], "config")}, "core-api-v2", responder.LocalProject{Path: core, Branch: "other"}); err != nil {
		t.Fatal(err)
	}
	// A Grep of a directory reads every file below it: each must be one
	// the agent may read, untracked and denied ones included.
	grep := func(path, glob string) string {
		in := map[string]string{"pattern": "a", "output_mode": "count", "path": path}
		if glob != "" {
			in["glob"] = glob
		}
		b, _ := json.Marshal(map[string]any{"tool_name": "Grep", "cwd": core, "tool_input": in})
		return string(b)
	}
	for _, c := range []struct {
		path, glob, why string
	}{
		{"src", "", ""},
		{".", "", "may Grep a directory only when"},
		{".", "*.yml", "the project's .rapt/deny"},
		{".", "*.go", ""},
		{".", "*.txt", "not in the mapped branch's tip"}, // notes.txt: untracked, not in other's tip
		{".", "*.sql", ""}, // ignored: Grep skips it
	} {
		code, _, errOut := raptHook(tm, "bora", env, grep(c.path, c.glob), "wake", "--guard")
		if code != map[bool]int{true: 0, false: 2}[c.why == ""] || !strings.Contains(errOut, c.why) {
			t.Errorf("Grep %s %q: %d %q, want %q", c.path, c.glob, code, errOut, c.why)
		}
	}
	// The tip's file list of a project whose folder is on another branch
	// is kept for the guard's next calls; one on its branch needs none.
	trees, _ := filepath.Glob(filepath.Join(tm.homes["bora"], "data", "cache", "trees", "*"))
	if len(trees) != 1 {
		t.Errorf("kept file lists: %q, want other's tip's only", trees)
	}
	// One that doesn't hold its tip's tree id isn't trusted: one that
	// lists src/scratch.go, untracked, as in the tip.
	for _, f := range trees {
		writeRepo(t, filepath.Dir(f), map[string]string{filepath.Base(f): strings.Repeat("0", 40) + "\n100644 blob " + strings.Repeat("0", 40) + "\tsrc/scratch.go\x00"})
	}
	writeRepo(t, core, map[string]string{"src/scratch.go": "package x\n"})
	if code, _, errOut := raptHook(tm, "bora", env, grep("src", ""), "wake", "--guard"); code != 2 || !strings.Contains(errOut, "src/scratch.go") {
		t.Errorf("Grep src with an untracked file: %d %q", code, errOut)
	}
	os.Remove(filepath.Join(core, "src", "scratch.go"))
	// A repository inside, untracked: git lists it as one entry and doesn't
	// go in, Grep does, so no glob narrows it.
	nested := filepath.Join(core, "src", "vendored")
	gitDo(t, filepath.Dir(nested), "init", "-q", filepath.Base(nested))
	writeRepo(t, nested, map[string]string{"x.go": "package x\n", "secret.txt": "k\n"})
	for _, glob := range []string{"", "*.go", "*.md"} {
		if code, _, errOut := raptHook(tm, "bora", env, grep("src", glob), "wake", "--guard"); code != 2 || !strings.Contains(errOut, "src/vendored/") {
			t.Errorf("Grep src %q with a repository inside: %d %q", glob, code, errOut)
		}
	}
	os.RemoveAll(nested)
	gate := `{"tool_name":"mcp__rapt__rapt_request","agent_type":"rapt-research","tool_input":{"thread":"T-7f3k9q"}}`
	if code, _, errOut := raptHook(tm, "bora", env, gate, "wake", "--guard"); code != 0 {
		t.Errorf("rapt_request in rapt-research: %d %q", code, errOut)
	}

	// macOS and Windows ignore case: the same file by another case of the
	// repo's path is denied, or allowed, as by its own.
	p := config.Paths{Config: filepath.Join(tm.homes["bora"], "config"), Data: filepath.Join(tm.homes["bora"], "data")}
	e := Env{Getenv: func(k string) string { return map[string]string{"RAPT_HOME": tm.homes["bora"]}[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tm.homes["bora"], "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		}}
	upper := filepath.Join(filepath.Dir(core), strings.ToUpper(filepath.Base(core)))
	for _, c := range []struct {
		goos, rel string
		denied    bool
	}{
		{"darwin", "config/app.yml", true},
		{"darwin", "src/refunds/job.go", false},
		{"linux", "src/refunds/job.go", true}, // another directory there
	} {
		denied, err := projectDeny(context.Background(), e, c.goos, p, core)
		if err != nil {
			t.Fatal(err)
		}
		if got := denied(filepath.Join(upper, filepath.FromSlash(c.rel)), nil) != ""; got != c.denied {
			t.Errorf("%s: %s under %s denied %v, want %v", c.goos, c.rel, upper, got, c.denied)
		}
	}
	writeRepo(t, core, map[string]string{".rapt/deny": "!config/\n"})
	gitDo(t, core, "commit", "-q", "-am", "a policy that can't load")
	if code, _, errOut := raptHook(tm, "bora", env, read("src/refunds/job.go"), "wake", "--guard"); code != 2 || !strings.Contains(errOut, "so the research agent reads nothing") {
		t.Errorf("with a policy that can't load: %d %q", code, errOut)
	}
}

// raptHook runs rapt as name of tm with stdin, as Claude Code runs a hook.
func raptHook(tm *team, name string, env map[string]string, stdin string, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := Run(context.Background(), args, Env{
		Stdout: &out, Stderr: &errOut, Stdin: strings.NewReader(stdin),
		Getenv: func(k string) string {
			if k == "RAPT_HOME" {
				return tm.homes[name]
			}
			return env[k]
		},
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tm.homes[name], "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		},
	})
	return code, out.String(), errOut.String()
}

func TestWakeHidden(t *testing.T) {
	if _, out, _ := run(t, nil, "help"); strings.Contains(out, "wake") {
		t.Errorf("rapt help lists wake:\n%s", out)
	}
	if code, out, _ := run(t, nil, "help", "wake"); code != 0 || !strings.Contains(out, "Usage: rapt wake [flags]") {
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
		if !slices.Equal(s.Permissions.Allow, []string{"mcp__rapt__rapt_read", "mcp__rapt__rapt_known", "mcp__rapt__rapt_request", "mcp__rapt__rapt_draft_answer", "mcp__rapt__rapt_draft_status", "mcp__rapt__rapt_answer_left", "mcp__rapt__rapt_recheck", "mcp__rapt__rapt_propose", "mcp__rapt__rapt_read_incoming"}) || len(s.Hooks) != 4 {
			t.Errorf("allow %q, hooks %v", s.Permissions.Allow, s.Hooks)
		}
		// A repo's settings, below --settings, can't turn the guard off.
		if s.DisableAllHooks == nil || *s.DisableAllHooks {
			t.Errorf("disableAllHooks %v, want false", s.DisableAllHooks)
		}
		pre := s.Hooks["PreToolUse"]
		if len(pre) != 1 || pre[0].Matcher != "mcp__rapt__rapt_request|mcp__rapt__rapt_draft_answer|mcp__rapt__rapt_read_incoming" || len(pre[0].Hooks) != 1 {
			t.Fatalf("the tools' gate: %+v", pre)
		}
		if got, _ := json.Marshal(pre[0].Hooks[0]); string(got) != `{"args":["wake","--guard"],"command":"/opt/rapt bin/rapt","type":"command"}` {
			t.Errorf("the tools' gate hook %s", got)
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

	var a map[string]struct {
		Description, Prompt, Model string
		Tools                      []string
		Hooks                      hooks
	}
	if err := json.Unmarshal([]byte(researchAgent(exe)), &a); err != nil || len(a) != 1 {
		t.Fatalf("agents %v: %v", a, err)
	}
	r := a["rapt-research"]
	if !slices.Equal(r.Tools, []string{"Read", "Grep", "Glob", "mcp__rapt__rapt_request", "mcp__rapt__rapt_draft_answer", "mcp__rapt__rapt_read_incoming"}) || r.Model != "sonnet" ||
		!strings.Contains(r.Prompt, "rapt_request") || !strings.Contains(r.Prompt, "rapt_draft_answer") || !strings.Contains(r.Description, "only the thread id") ||
		!strings.Contains(r.Prompt, "Always in this order: first the rapt_draft_answer call, then, only once rapt_draft_answer has accepted it, your final reply to the main agent (your hand-back), never before that call or instead of it. Your final reply to the main agent is exactly one word: done. rapt tells it the outcome itself. ") ||
		!strings.HasSuffix(r.Prompt, "The one exception: if you were asked to read a thread, call only rapt_read_incoming with the thread id, research nothing, make no rapt_draft_answer call, and reply in a few plain lines with what it says to reply.") ||
		!strings.Contains(r.Description, `pass the thread id and "read the thread", and it tells you`) ||
		!strings.Contains(r.Prompt, "Grep across files with output_mode files_with_matches or count, and with output_mode content only in one file") {
		t.Errorf("rapt-research: %+v", r)
	}
	pre := r.Hooks["PreToolUse"]
	if len(pre) != 1 || len(r.Hooks) != 1 || pre[0].Matcher != "Read|Grep|Glob" || len(pre[0].Hooks) != 1 {
		t.Fatalf("guard hooks: %+v", r.Hooks)
	}
	if got, _ := json.Marshal(pre[0].Hooks[0]); string(got) != `{"args":["wake","--guard"],"command":"/opt/rapt bin/rapt","type":"command"}` {
		t.Errorf("guard hook %s", got)
	}
}

// TestSessionRoute: a request goes to the first pane, of those whose
// foreground runs claude with rapt's rules, whose session waits for rapt
// (its watcher holds the lock) in the request's project, by the project
// directory it recorded, a subdirectory too; to no other pane, and to none
// when none waits there.
func TestSessionRoute(t *testing.T) {
	home := t.TempDir()
	core, billing := repo(t, "core-api", "https://example.com/team/core-api.git"), repo(t, "billing", "https://example.com/team/billing.git")
	paths := config.Paths{Config: filepath.Join(home, "config")}
	for slug, dir := range map[string]string{"core-api": core, "billing": billing} {
		if err := responder.SaveProject(paths, slug, responder.LocalProject{Path: dir, Branch: "main"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(core, "internal"), 0o700); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(home, "data", "shim", "ABCDEFGHIJKLMNOPQRSTUVWX23")
	if err := os.MkdirAll(shim, 0o700); err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{}
	for id, p := range map[string]struct {
		root  string
		armed bool
	}{"1:2": {core, true}, "1:3": {billing, true}, "1:4": {core, false}, "1:5": {filepath.Join(core, "internal"), true}, "1:6": {"", true}} {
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
	env := Env{
		Getenv: func(k string) string { return map[string]string{"RAPT_HOME": home}[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		},
	}
	req := message.Message{Thread: "T-7f3k9q", Kind: message.KindRequest, From: "ada", To: message.To{Project: "core-api"}, Ref: message.Ref{Project: "checkout-web"}}
	queued := func(id string) []string {
		ents, _ := os.ReadDir(dirs[id])
		var out []string
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".event") {
				b, _ := os.ReadFile(filepath.Join(dirs[id], e.Name()))
				out = append(out, string(b))
				os.Remove(filepath.Join(dirs[id], e.Name()))
			}
		}
		return out
	}
	const event = `{"kind":"request","thread":"T-7f3k9q","from":"ada","project":"core-api","from_project":"checkout-web"}`
	for _, c := range []struct {
		name    string
		claudes []string
		to      string // "" none
	}{
		{"the armed pane of the project", []string{"1:3", "1:4", "1:6", "1:2"}, "1:2"},
		{"its session started in a subdirectory", []string{"1:5", "1:2"}, "1:5"},
		{"none armed in the project", []string{"1:3", "1:4", "1:6"}, ""},
		{"no claude in front", nil, ""},
	} {
		got := sessionRoute(context.Background(), env, shim, func() []string { return c.claudes })(req)
		for id := range dirs {
			want := []string(nil)
			if id == c.to {
				want = []string{event}
			}
			if q := queued(id); !slices.Equal(q, want) {
				t.Errorf("%s: pane %s holds %q, want %q", c.name, id, q, want)
			}
		}
		if got != (c.to != "") {
			t.Errorf("%s: routed %v", c.name, got)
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
		taken, open := sessionHand(env, shim, func() []string { return c.claudes })(context.Background(), h)
		if taken != (c.to != "") || open != c.open {
			t.Errorf("%s: taken %v, open %q; want %v, %q", c.name, taken, open, c.to != "", c.open)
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
