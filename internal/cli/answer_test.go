package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/drafts"
	"github.com/kubilaygulacdi/rapt/internal/harness"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/responder"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

// fakeAgent is a responder harness that emits a canned stream: init, a
// Read, a Grep whose pattern holds an escape sequence, and a result with
// status and output. during, if set, runs first, on the snapshot.
type fakeAgent struct {
	status, output string
	during         func(dir string)
	prompt         string // the job's prompt, once run
}

func (a *fakeAgent) ID() string                             { return "fake" }
func (a *fakeAgent) Detect(context.Context) (string, error) { return "2.1.322", nil }
func (a *fakeAgent) RunResponder(_ context.Context, job harness.ResponderJob, emit func(harness.Event) error) error {
	if a.during != nil {
		a.during(job.Dir)
	}
	a.prompt = string(job.Prompt)
	var out json.RawMessage
	if a.output != "" {
		out = json.RawMessage(a.output)
	}
	for _, ev := range []harness.Event{
		{Kind: harness.Init, Model: "test-model", Tools: []string{"Read", "Grep", "Glob"}, Flags: "-p"},
		{Kind: harness.Tool, Tool: "Read", Path: "src/refunds/job.go"},
		{Kind: harness.Tool, Tool: "Grep", Pattern: "refund\x1b[2J", Path: "src"},
		{Kind: harness.Result, Status: a.status, Turns: 3, CostUSD: 0.0123, Output: out},
	} {
		if err := emit(ev); err != nil {
			return err
		}
	}
	return nil
}

// typedLines hands over one line per Read, as a terminal does when each
// line is typed after its prompt, so approve's discarding of what was
// typed ahead keeps the next line.
type typedLines []string

func typed(lines ...string) *typedLines { t := typedLines(lines); return &t }

func (t *typedLines) Read(p []byte) (int, error) {
	if len(*t) == 0 {
		return 0, io.EOF
	}
	n := copy(p, (*t)[0]+"\n")
	*t = (*t)[1:]
	return n, nil
}

// raptAs runs rapt as name with h as the responder harness (nil: Claude
// Code), typed on the terminal (nil: none), and env on top of RAPT_HOME.
func raptAs(tm *team, name string, h harness.Harness, typed io.Reader, env map[string]string, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	environ := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tm.homes[name], "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	if env["REAL"] != "" {
		environ = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	}
	code := Run(context.Background(), args, Env{
		Stdout: &out, Stderr: &errOut, Harness: h,
		Getenv: func(k string) string {
			if k == "RAPT_HOME" {
				return tm.homes[name]
			}
			return env[k]
		},
		Environ: func() []string { return environ },
		TTY: func() (io.ReadWriteCloser, error) {
			if typed == nil {
				return nil, errors.New("no terminal in this test")
			}
			return fakeTTY{typed, &out}, nil
		},
	})
	return code, out.String(), errOut.String()
}

// agentTeam is Ada and Bora on a hub, Bora owning core-api. core-api's
// main has the files the answers cite, and its HEAD is on another branch
// without them. ask has Ada send a request with body and returns its
// thread.
func agentTeam(t *testing.T) (tm *team, core, tip string, ask func(body string) string) {
	return agentTeamOf(t)
}

// agentTeamOf is agentTeam with more members, who may ask core-api too.
func agentTeamOf(t *testing.T, more ...string) (tm *team, core, tip string, ask func(body string) string) {
	tm = newTeam(t, append([]string{"ada", "bora"}, more...)...)
	tm.run("ada", "", exitOK, "", "", "hub", "init", tm.remote)
	for _, name := range append([]string{"bora"}, more...) {
		tm.run(name, "", exitOK, "", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
		tm.run("ada", "", exitOK, "", "", "team", "approve", "--fingerprint", tm.fp(name), name)
	}
	core = repo(t, "core-api", "https://example.com/team/core-api.git")
	job := "package refunds\n" + strings.Repeat("\n", 38) + "func advance(r *Refund, to State) error { return nil }\n" + strings.Repeat("\n", 20)
	writeRepo(t, core, map[string]string{"src/refunds/job.go": job, "src/refunds/model.go": "package refunds\n\ntype Refund struct{ ID, State string }\n"})
	gitDo(t, core, "add", ".")
	gitDo(t, core, "commit", "-q", "-m", "refunds")
	tm.wd["bora"] = core
	tm.run("bora", "", exitOK, `(branch "main")`, "", "register", "project", "--allow", strings.Join(append([]string{"ada", "bora"}, more...), ","))
	tm.run("ada", "", exitOK, "Approved core-api v1.", "", "project", "approve", "--fingerprint", tm.fp("bora"), "core-api")
	tip = strings.TrimSpace(gitIn(t, core, "rev-parse", "main"))
	gitDo(t, core, "checkout", "-q", "-b", "elsewhere")
	gitDo(t, core, "rm", "-q", "-r", "src")
	gitDo(t, core, "commit", "-q", "-m", "gone")
	dir := t.TempDir()
	ask = func(body string) string {
		p := filepath.Join(dir, "req.md")
		writeRepo(t, dir, map[string]string{"req.md": body})
		thread := threadRe.FindString(tm.run("ada", "", exitOK, "Drafted the request", "", "ask", "--file", p, "core-api"))
		tm.run("ada", thread+"\n", exitOK, "Sent threads/", "", "approve", thread)
		return thread
	}
	return tm, core, tip, ask
}

func writeRepo(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func gitDo(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgSign=false", "-C", dir}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// draftOf is name's draft in thread as its file, "" if none.
func draftOf(t *testing.T, tm *team, name, thread string) string {
	t.Helper()
	ds, err := drafts.New(drafts.Dir(config.Paths{Data: filepath.Join(tm.homes[name], "data")}), nil).List()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if d.Thread == thread {
			b, err := message.Render(d)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
	}
	return ""
}

func wantAll(t *testing.T, name, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s has no %q:\n%s", name, w, got)
		}
	}
}

const answered = `{"answers":[{"id":"Q1","status":"answered","answer":"In advance(), which every state change goes through.","sources":["src/refunds/job.go:40"]},` +
	`{"id":"Q2","status":"%s","answer":"%s","sources":["src/refunds/model.go:3"]}]}`

// TestReplyAgent: an answer that fails rapt's checks makes no draft; one
// that passes becomes the draft, with sources at the tip of the mapped
// branch (HEAD is elsewhere), the agent, and the SHA-256 of the
// transcript, which stays local, 0600. The agent's progress shows on
// stderr through Printable. Approve sends it.
func TestReplyAgent(t *testing.T) {
	tm, core, tip, ask := agentTeam(t)
	thread := ask(reqBody)
	code, _, stderr := raptAs(tm, "bora", &fakeAgent{status: "success", output: `{"answers": "none"}`}, nil, nil, "reply", "--agent", thread)
	if code != exitError || !strings.Contains(stderr, "no draft: responder run ") || !strings.Contains(stderr, "the answer did not validate: the answer does not match the schema") || draftOf(t, tm, "bora", thread) != "" {
		t.Fatalf("invalid output: code %d, stderr:\n%s", code, stderr)
	}
	tm.run("bora", "", exitUsage, "", "want one argument, <thread>, and --agent or --file", "reply", "--agent", "--file", "x.md", thread)
	paths := config.Paths{Config: filepath.Join(tm.homes["bora"], "config")}
	for _, branch := range []string{"", "main"} { // no branch: no HEAD fallback
		if err := responder.SaveProject(paths, "core-api", responder.LocalProject{Path: core, Branch: branch}); err != nil {
			t.Fatal(err)
		}
		if branch == "" {
			tm.run("bora", "", exitError, "", "core-api is mapped to "+core+" with no branch, and the agent answers only from a branch's tip", "reply", "--agent", thread)
		}
	}

	var snapshot []string
	agent := &fakeAgent{status: "success", output: fmt.Sprintf(answered, "answered", "id and state."), during: func(dir string) {
		filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if !d.IsDir() {
				snapshot = append(snapshot, strings.TrimPrefix(p, dir+"/"))
			}
			return nil
		})
	}}
	code, stdout, stderr := raptAs(tm, "bora", agent, nil, nil, "reply", "--agent", thread)
	t.Logf("bora: rapt reply --agent %s\nstdout:\n%s\nstderr:\n%s", thread, stdout, stderr)
	if head := strings.TrimSpace(gitIn(t, core, "rev-parse", "HEAD")); code != exitOK || head == tip || strings.Join(snapshot, " ") != "src/refunds/job.go src/refunds/model.go" {
		t.Fatalf("code %d, HEAD %s, tip %s, snapshot %v", code, head, tip, snapshot)
	}
	wantAll(t, "stdout", stdout, "Drafted the answer in thread "+thread+" at seq 2", "Nothing was sent; review it with 'rapt approve "+thread+"'.")
	wantAll(t, "stderr", stderr, "The agent answers Q1, Q2 of "+thread+" from core-api at "+tip[:12]+", the tip of main, only its committed files: "+core+" is on elsewhere, for at most $0.50. Nothing is sent.\n",
		"  agent: started, model test-model\n  agent: Read src/refunds/job.go\n  agent: Grep refund<U+001B>[2J src\n  agent: finished: success after 3 turns, $0.0123\n")
	transcript := regexp.MustCompile(`Its transcript stays on this machine: (\S+)\n`).FindStringSubmatch(stderr)
	if transcript == nil {
		t.Fatal("no transcript path on stderr")
	}
	tb, err := os.ReadFile(transcript[1])
	st, serr := os.Stat(transcript[1])
	if err != nil || serr != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("transcript: %v, %v, %v", err, serr, st.Mode())
	}
	// The folder is on another branch: the transcript says so, once, first.
	note := `{"kind":"note","why":"` + core + ` is on elsewhere: only main's committed files were read"}` + "\n"
	if !strings.HasPrefix(string(tb), note) || strings.Count(string(tb), "only main's committed files") != 1 {
		t.Errorf("transcript starts %.300q, want the one note %q", tb, note)
	}
	sum := sha256.Sum256(tb)
	draft := draftOf(t, tm, "bora", thread)
	wantAll(t, "the draft", draft, "\nref: { project: core-api, commit: "+tip+" }\n", "\nanswers: { Q1: answered, Q2: answered }\n",
		"\nagent: { harness: fake, version: \"2.1.322\", model: test-model }\ntranscript_sha256: "+hex.EncodeToString(sum[:])+"\n",
		"\n**A1.** [answered] In advance(), which every state change goes through.\n  Sources: src/refunds/job.go:40@"+tip[:7]+"\n")

	code, stdout, stderr = raptAs(tm, "bora", nil, typed(thread), nil, "approve", thread)
	if code != exitOK || !strings.Contains(stdout, "/002-answer.v1.md (hub commit") || strings.Contains(hubFiles(t, tm), "transcript") {
		t.Fatalf("approve: code %d\n%s\n%s", code, stdout, stderr)
	}
	sent(t, tm, stdout)
}

// TestReplyAgentNeedsHuman: a needs_human answer can't be sent until the
// human writes it; the refusal names the A-numbers left. Edited into
// by_human, it is sent.
func TestReplyAgentNeedsHuman(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	thread := ask(reqBody)
	agent := &fakeAgent{status: "success", output: fmt.Sprintf(answered, "needs_human", "Which fields may leave core-api is the owners' call.")}
	_, stdout, _ := raptAs(tm, "bora", agent, nil, nil, "reply", "--agent", thread)
	wantAll(t, "stdout", stdout, "left for you: A2. Run 'rapt approve --edit "+thread+"'")
	wantAll(t, "the draft", draftOf(t, tm, "bora", thread), "\nanswers: { Q1: answered, Q2: not_found }\n",
		"\n**A2.** [needs_human]\nTODO(rapt) A2: the agent's note: Which fields may leave core-api is the owners' call.\nTODO(rapt) A2: the agent's sources: src/refunds/model.go:3@",
		"\nTODO(rapt) A2: change [needs_human] to [by_human] and write your own answer after it")

	refusal := "rapt approve: the draft may not be sent yet: the answer is not finished: left for you: A2. Run 'rapt approve --edit " + thread + "': on each such **A<n>.** line, change [needs_human] to [by_human] and write your own answer after it, or change it to [not_found]; then delete every TODO(rapt) mark"
	dir := t.TempDir()
	status, both := filepath.Join(dir, "status"), filepath.Join(dir, "both")
	writeRepo(t, dir, map[string]string{
		"status": "#!/bin/sh\nsed 's/^\\*\\*A2\\.\\*\\* \\[needs_human\\].*/**A2.** [by_human] id and state; never the amount./' \"$1\" >\"$1.new\" && mv \"$1.new\" \"$1\"\n",
		"both":   "#!/bin/sh\nsed '/^TODO(rapt)/d' \"$1\" >\"$1.new\" && mv \"$1.new\" \"$1\"\n",
	})
	for _, run := range []struct {
		editor string
		code   int
		want   string
	}{{"", exitError, refusal}, {status, exitError, "left for you: A2."}, {both, exitOK, ""}} {
		args := []string{"approve", thread}
		if run.editor != "" {
			args = []string{"approve", "--edit", thread}
		}
		code, stdout, stderr := raptAs(tm, "bora", nil, typed(thread), map[string]string{"EDITOR": run.editor}, args...)
		if code != run.code || !strings.Contains(stderr, run.want) {
			t.Fatalf("rapt %v: code %d, stderr %q, want %q", args, code, stderr, run.want)
		}
		if code == exitOK {
			wantAll(t, "the answer sent", sent(t, tm, stdout), "\nanswers: { Q1: answered, Q2: by_human }\n", "\n**A2.** [by_human] id and state; never the amount.\n")
		} else if strings.Contains(hubFiles(t, tm), "002-answer") {
			t.Fatal("a needs_human answer reached the hub")
		}
	}
}

// TestReplyAgentStopped: a run that stops (out of budget) gives no answer,
// and none is invented: the draft has every question needs_human, a line
// saying why the run stopped, and no agent.
func TestReplyAgentStopped(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	thread := ask(reqBody)
	code, stdout, stderr := raptAs(tm, "bora", &fakeAgent{status: "error_max_budget_usd"}, nil, nil, "reply", "--agent", thread)
	if code != exitError || !strings.Contains(stdout, "Drafted the answer in thread "+thread) {
		t.Fatalf("code %d\n%s\n%s", code, stdout, stderr)
	}
	wantAll(t, "stderr", stderr, "the agent's run stopped (the agent's run ended with error_max_budget_usd), so the draft has no answer: answer each question with 'rapt approve --edit "+thread+"'")
	draft := draftOf(t, tm, "bora", thread)
	wantAll(t, "the draft", draft, "\nanswers: { Q1: not_found, Q2: not_found }\n", "\nTODO(rapt): the agent's run stopped (the agent's run ended with error_max_budget_usd) and gave no answer.",
		"\n**A1.** [needs_human]\nTODO(rapt) A1: the agent gave no answer.\n", "\n**A2.** [needs_human]\nTODO(rapt) A2: the agent gave no answer.\n")
	if strings.Contains(draft, "agent: {") || strings.Contains(draft, "transcript_sha256") {
		t.Errorf("a draft the agent wrote nothing of names it:\n%s", draft)
	}
	_, _, stderr = raptAs(tm, "bora", nil, typed(thread), nil, "approve", thread)
	wantAll(t, "approve stderr", stderr, "left for you: A1, A2.")
}

// TestReplyAgentThreadChanged: if the message the agent answers is
// answered while it runs, its answer is not drafted.
func TestReplyAgentThreadChanged(t *testing.T) {
	tm, _, _, ask := agentTeam(t)
	thread := ask(reqBody)
	ans := filepath.Join(t.TempDir(), "ans.md")
	writeRepo(t, filepath.Dir(ans), map[string]string{"ans.md": ansBody})
	agent := &fakeAgent{status: "success", output: fmt.Sprintf(answered, "answered", "id and state."), during: func(string) {
		tm.run("bora", "", exitOK, "", "", "reply", "--file", ans, thread)
		tm.run("bora", thread+"\n", exitOK, "Sent threads/", "", "approve", thread)
	}}
	code, _, stderr := raptAs(tm, "bora", agent, nil, nil, "reply", "--agent", thread)
	if code != exitError || !strings.Contains(stderr, "thread "+thread+" changed while the agent ran") || draftOf(t, tm, "bora", thread) != "" {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
}

// TestApproveScannerFlags: approve shows each scanner flag after its line,
// outside the gutter. Without "ack N", N the count, nothing is sent; an
// edit counts the flags anew; with it and the thread id, approve sends and
// audits one flag.acknowledged per flag, with no value in any entry.
func TestApproveScannerFlags(t *testing.T) {
	tm, _, _, _ := agentTeam(t)
	keys := []string{"Zx9Qw3Er7Ty1Ui5Op2AsDf", "Mn4Bv8Cx2Zl6Kj0Hg3FdSa", "Qp8Wo7Ei6Ru5Ty4Lk3JhGf"}
	body := strings.Replace(reqBody, "Cite file:line.\n", fmt.Sprintf("Cite file:line.\n\n    api_key = %q\n    token = %q\n", keys[0], keys[1]), 1)
	req := filepath.Join(t.TempDir(), "req.md")
	writeRepo(t, filepath.Dir(req), map[string]string{"req.md": body, "add": fmt.Sprintf("#!/bin/sh\necho '    secret = %q' >>\"$1\"\n", keys[2])})
	thread := threadRe.FindString(tm.run("ada", "", exitOK, "Drafted the request", "", "ask", "--file", req, "core-api"))
	if n := len(scan.Scan(draftOf(t, tm, "ada", thread))); n != 2 {
		t.Fatalf("the scanner flags %d places, want 2", n)
	}
	for _, run := range []struct {
		typed []string
		edit  bool
		want  string
	}{
		{[]string{thread}, false, `you typed "` + thread + `", not ack 2: nothing was sent and the draft is kept`},
		{[]string{"ack 1", thread}, false, `you typed "ack 1", not ack 2`},
		{[]string{"ack 2", thread}, true, `you typed "ack 2", not ack 3`},
	} {
		args := []string{"approve", thread}
		if run.edit {
			args = []string{"approve", "--edit", thread}
		}
		code, stdout, stderr := raptAs(tm, "ada", nil, typed(run.typed...), map[string]string{"EDITOR": filepath.Join(filepath.Dir(req), "add")}, args...)
		if code != exitError || !strings.Contains(stderr, run.want) || strings.Contains(hubFiles(t, tm), "threads/") {
			t.Fatalf("rapt %v, typed %q: code %d, stderr %q, want %q", args, run.typed, code, stderr, run.want)
		}
		if !run.edit {
			wantAll(t, "approve stdout", stdout, fmt.Sprintf("\n%s    api_key = %q\n  ⚑ secret secret-assignment at line ", "│ ", keys[0]),
				": Zx9Q…(22)\n", "The scanner flagged 2 places, each marked ⚑ after its line: check each. Type ack 2 to acknowledge them, anything else to stop: ")
		}
	}
	code, stdout, stderr := raptAs(tm, "ada", nil, typed("ack 3", thread), nil, "approve", thread)
	t.Logf("ada: rapt approve %s (typed ack 3, %s)\n%s", thread, thread, stdout)
	if code != exitOK || !strings.Contains(stdout, "Type ack 3 to acknowledge them, anything else to stop: Type "+thread+" to sign and send it") {
		t.Fatalf("code %d\n%s\n%s", code, stdout, stderr)
	}
	es, err := audit.New(filepath.Join(tm.homes["ada"], "data", "audit.jsonl")).Read()
	var acked []string
	for _, e := range es {
		line := fmt.Sprintf("%+v", e)
		for _, k := range keys {
			if strings.Contains(line, k) || strings.Contains(line, k[:8]) {
				t.Errorf("the audit holds a flagged value: %s", line)
			}
		}
		if e.Thread == thread && e.Event == audit.FlagAcknowledged {
			acked = append(acked, e.Detail)
		}
	}
	if err != nil || len(acked) != 3 || !regexp.MustCompile(`^secret-assignment line \d+$`).MatchString(acked[2]) || !strings.HasPrefix(es[len(es)-3].Detail, "scanner flags acknowledged: 3, list sha256 ") {
		t.Errorf("flag.acknowledged entries %q (%v), approval %q", acked, err, es[len(es)-3].Detail)
	}
}

// TestReviewSnapshotTagNamedLikeBranch: the mapping says branch "main",
// but the clone has no local main (as after 'git clone --branch dev').
// "refs/heads/main" would then resolve, by git's rules, to the tag
// refs/tags/refs/heads/main, which anyone who can push a tag controls,
// pointing at an old commit. The branch is looked up exactly, so nothing
// is drafted, and register project warns about such a mapping.
func TestReviewSnapshotTagNamedLikeBranch(t *testing.T) {
	tm, core, tip, ask := agentTeam(t)
	thread := ask(reqBody)
	gitDo(t, core, "checkout", "-q", "main")
	writeRepo(t, core, map[string]string{"ops/legacy.txt": "staging password: example-only\n"})
	gitDo(t, core, "add", ".")
	gitDo(t, core, "commit", "-q", "-m", "legacy")
	old := strings.TrimSpace(gitIn(t, core, "rev-parse", "HEAD"))
	gitDo(t, core, "rm", "-q", "ops/legacy.txt")
	gitDo(t, core, "commit", "-q", "-m", "drop legacy")
	gitDo(t, core, "checkout", "-q", "elsewhere")
	gitDo(t, core, "branch", "-q", "-D", "main")
	gitDo(t, core, "tag", "refs/heads/main", old)

	ran := false
	agent := &fakeAgent{status: "success", output: fmt.Sprintf(answered, "answered", "id and state."), during: func(string) { ran = true }}
	code, _, stderr := raptAs(tm, "bora", agent, nil, nil, "reply", "--agent", thread)
	t.Logf("tip of main at register %s, tag commit %s\nstderr:\n%s", tip[:12], old[:12], stderr)
	if code != exitError || ran || draftOf(t, tm, "bora", thread) != "" ||
		!strings.Contains(stderr, "core-api: "+core+` has no local branch "main": check it out, or map the project to an existing local branch`) {
		t.Errorf("with no local main, reply --agent ran (%v) or drafted from the tag at %s: code %d, stderr %s", ran, old[:12], code, stderr)
	}

	// origin/HEAD names a branch this clone does not have: register warns.
	gitDo(t, core, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/dev")
	_, stdout, stderr := runIn(t, tm.homes["bora"], core, nil, "register", "project", "--allow", "ada,bora")
	if !strings.Contains(stdout, `(branch "dev")`) || !strings.Contains(stderr, "warning: 'rapt reply --agent' answers only from a local branch's tip, and "+core+` has no local branch "dev"`) {
		t.Errorf("register project in a clone without the default branch: stdout %q, stderr %q", stdout, stderr)
	}
}

// TestReviewNeedsHumanTextSentAsByHuman: an owner who follows rapt's
// TODO(rapt) lines mechanically (marks the answer [by_human] and turns the
// TODO lines into text, or copies the agent's note or rapt's placeholder
// after [by_human]) never sends text they did not write as their answer.
func TestReviewNeedsHumanTextSentAsByHuman(t *testing.T) {
	const note = "Before I answer: model.go also has the internal hold reason codes; may I list them for Ada?"
	const tail = ` "$1" >"$1.new" && mv "$1.new" "$1"` + "\n"
	follow := `#!/bin/sh
sed -e '/^TODO(rapt): /d' -e 's/^TODO(rapt) A\([0-9]*\): .*/Answer \1, written by Bora./' -e 's/^\(\*\*A[0-9]*\.\*\*\) \[needs_human\]/\1 [by_human]/'` + tail
	copyNote := `#!/bin/sh
sed -e '/^TODO(rapt)/d' -e 's/^\*\*A2\.\*\* \[needs_human\]$/**A2.** [by_human] ` + note + `/'` + tail
	copyPlaceholder := `#!/bin/sh
sed -e '/^TODO(rapt)/d' -e 's/^\(\*\*A[0-9]*\.\*\*\) \[needs_human\]$/\1 [by_human] The agent gave no answer./'` + tail
	for _, tt := range []struct {
		name, editor string
		agent        *fakeAgent
		why          string // approve's refusal
	}{
		{"agent note", follow, &fakeAgent{status: "success", output: fmt.Sprintf(answered, "needs_human", note)}, "left for you: A2."},
		{"stopped placeholder", follow, &fakeAgent{status: "error_max_budget_usd"}, "left for you: A1, A2."},
		{"note copied", copyNote, &fakeAgent{status: "success", output: fmt.Sprintf(answered, "needs_human", note)}, "the text holds the agent's note to you on A2: write your own answer"},
		{"placeholder copied", copyPlaceholder, &fakeAgent{status: "error_max_budget_usd"}, "left for you: A1, A2."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tm, _, _, ask := agentTeam(t)
			thread := ask(reqBody)
			raptAs(tm, "bora", tt.agent, nil, nil, "reply", "--agent", thread)
			dir := t.TempDir()
			editor := filepath.Join(dir, "editor")
			writeRepo(t, dir, map[string]string{"editor": tt.editor})
			code, stdout, stderr := raptAs(tm, "bora", nil, typed(thread), map[string]string{"EDITOR": editor}, "approve", "--edit", thread)
			if code == exitOK {
				t.Fatalf("approve sent text Bora never wrote as her answer:\n%s", sent(t, tm, stdout))
			}
			if !strings.Contains(stderr, tt.why) || strings.Contains(hubFiles(t, tm), "002-answer") {
				t.Errorf("approve: code %d, stderr %q, want %q", code, stderr, tt.why)
			}
		})
	}
}

// TestReviewNoteVariants: an edit that carries the agent's needs_human
// note into the answer in any other shape than an exact copy (with a
// suffix, without its punctuation, joined onto the status line, on its own
// line, in another section) is refused at approve as well.
func TestReviewNoteVariants(t *testing.T) {
	const note = "Before I answer: model.go also has the internal hold reason codes; may I list them for Ada?"
	const tail = ` "$1" >"$1.new" && mv "$1.new" "$1"` + "\n"
	const holds = "the text holds the agent's note to you on A2: write your own answer"
	flip := `-e 's/^\*\*A2\.\*\* \[needs_human\]$/**A2.** [by_human] `
	for _, tt := range []struct{ name, script, why string }{
		{"suffix", `sed -e '/^TODO(rapt)/d' ` + flip + note + ` Yes./'`, holds},
		{"punctuation", `sed -e '/^TODO(rapt)/d' ` + flip + strings.TrimSuffix(note, "?") + `/'`, holds},
		// vim J on the status line and the note line, then the other TODO lines deleted
		{"joined TODO line", `sed -e '/^TODO(rapt) A2: the agent.s sources/d' -e '/^TODO(rapt) A2: change/d' -e '/^\*\*A2\.\*\* \[needs_human\]$/{N;s/\[needs_human\]\n/[by_human] /;}'`, "left for you: A2."},
		// own one-line answer, note kept on the next line with its prefix removed
		{"next line", `sed -e '/^TODO(rapt) A2: the agent.s sources/d' -e '/^TODO(rapt) A2: change/d' -e 's/^TODO(rapt) A2: the agent.s note: //' ` + flip + `Yes:/'`, holds},
		// note moved to Still open, own answer typed
		{"other section", `sed -e '/^TODO(rapt)/d' ` + flip + `Yes./' -e 's/^## Still open$/## Still open\n\n` + note + `/'`, holds},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tm, _, _, ask := agentTeam(t)
			thread := ask(reqBody)
			raptAs(tm, "bora", &fakeAgent{status: "success", output: fmt.Sprintf(answered, "needs_human", note)}, nil, nil, "reply", "--agent", thread)
			dir := t.TempDir()
			writeRepo(t, dir, map[string]string{"ed": "#!/bin/sh\n" + tt.script + tail})
			code, stdout, stderr := raptAs(tm, "bora", nil, typed(thread), map[string]string{"EDITOR": filepath.Join(dir, "ed")}, "approve", "--edit", thread)
			if code == exitOK {
				t.Fatalf("sent with the agent's note:\n%s", sent(t, tm, stdout))
			}
			if !strings.Contains(stderr, tt.why) || strings.Contains(hubFiles(t, tm), "002-answer") {
				t.Errorf("approve: code %d, stderr %q, want %q", code, stderr, tt.why)
			}
		})
	}
}

// TestReplyAgentRealClaude runs the responder with the real claude CLI and
// the account it is logged in to. It spends money, so it runs only with
// RAPT_REAL_CLAUDE=1.
func TestReplyAgentRealClaude(t *testing.T) {
	if os.Getenv("RAPT_REAL_CLAUDE") != "1" {
		t.Skip("set RAPT_REAL_CLAUDE=1 to run the responder with the real claude; it spends from its account")
	}
	tm, _, tip, ask := agentTeam(t)
	thread := ask(reqBody)
	code, stdout, stderr := raptAs(tm, "bora", nil, nil, map[string]string{"REAL": "1"}, "reply", "--agent", "--budget", "0.30", thread)
	t.Logf("code %d\nstdout:\n%s\nstderr:\n%s\ndraft:\n%s", code, stdout, stderr, draftOf(t, tm, "bora", thread))
	if !strings.Contains(stdout, "Drafted the answer in thread "+thread) || !strings.Contains(draftOf(t, tm, "bora", thread), "commit: "+tip) {
		t.Fatal("no draft at the tip of main")
	}
}
