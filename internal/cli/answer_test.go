package cli

import (
	"bytes"
	"context"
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
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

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

// raptAs runs rapt as name, typed on the terminal (nil: none), and env on
// top of RAPT_HOME.
func raptAs(tm *team, name string, typed io.Reader, env map[string]string, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	environ := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tm.homes[name], "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	if env["REAL"] != "" {
		environ = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	}
	code := Run(context.Background(), args, Env{
		Stdout: &out, Stderr: &errOut,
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
// without them. ask has Ada send a request with body, as an older rapt
// did, and returns its thread.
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
	tm.run("bora", "", exitOK, "Mapped core-api to ", "", "register", "project", "--allow", strings.Join(append([]string{"ada", "bora"}, more...), ","))
	tm.run("ada", "", exitOK, "Approved core-api v1.", "", "project", "approve", "--fingerprint", tm.fp("bora"), "core-api")
	tip = strings.TrimSpace(gitIn(t, core, "rev-parse", "main"))
	gitDo(t, core, "checkout", "-q", "-b", "elsewhere")
	gitDo(t, core, "rm", "-q", "-r", "src")
	gitDo(t, core, "commit", "-q", "-m", "gone")
	ask = func(body string) string { return tm.ask("ada", "core-api", body) }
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

// agentDraft saves Bora's draft answer in thread as an older rapt's agent
// left it, at commit: Q1 answered, Q2 left to Bora with the agent's note,
// kept on her machine as that rapt kept it; stopped, a run that gave no
// answer, with every question left to her.
func agentDraft(tm *team, thread, commit, note string, stopped bool) message.Message {
	tm.t.Helper()
	_, msgs, err := tm.flowOf("bora").Thread(thread)
	if err != nil {
		tm.t.Fatal(err)
	}
	short := commit[:7]
	todo := func(n int) string {
		return fmt.Sprintf("TODO(rapt) A%d: change [needs_human] to [by_human] and write your own answer after it, or change it to [not_found] and add Q%d to Still open; then delete these TODO(rapt) lines.\n", n, n)
	}
	body := "# Answers to Q1-Q2 of " + thread + "\n\n## Sources used\n\nEach at commit " + short + ".\n\n- src/refunds/job.go (A1)\n\n## Read first\n\n" +
		"- src/refunds/job.go, cited by 1 of the answers\n\n## Answers\n\n**A1.** [answered] In advance(), which every state change goes through.\n  Sources: src/refunds/job.go:40@" + short + "\n\n" +
		"**A2.** [needs_human]\nTODO(rapt) A2: the agent's note: " + note + "\nTODO(rapt) A2: the agent's sources: src/refunds/model.go:3@" + short + "\n" + todo(2) + "\n## Still open\n\nNone.\n"
	if stopped {
		body = "# Answers to Q1-Q2 of " + thread + "\n\nTODO(rapt): the agent's run stopped (the agent's run ended with error_max_budget_usd) and gave no answer. Answer each question yourself, or discard this draft and run 'rapt reply --agent " + thread + "' again.\n\n" +
			"## Sources used\n\nEach at commit " + short + ".\n\nNone.\n\n## Read first\n\nNone.\n\n## Answers\n\n" +
			"**A1.** [needs_human]\nTODO(rapt) A1: the agent gave no answer.\n" + todo(1) + "\n**A2.** [needs_human]\nTODO(rapt) A2: the agent gave no answer.\n" + todo(2) + "\n## Still open\n\nNone.\n"
	} else {
		notes := filepath.Join(tm.homes["bora"], "data", "agent-notes", thread, msgs[len(msgs)-1].Msg.ID+".json")
		b, _ := json.Marshal([]map[string]any{{"a": 2, "note": note}})
		if err := os.MkdirAll(filepath.Dir(notes), 0o700); err != nil {
			tm.t.Fatal(err)
		}
		if err := os.WriteFile(notes, b, 0o600); err != nil {
			tm.t.Fatal(err)
		}
	}
	return tm.draftReply("bora", thread, body)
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
	writeRepo(t, filepath.Dir(req), map[string]string{"add": fmt.Sprintf("#!/bin/sh\necho '    secret = %q' >>\"$1\"\n", keys[2])})
	thread := tm.draftDocument("ada", "core-api", body)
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
		code, stdout, stderr := raptAs(tm, "ada", typed(run.typed...), map[string]string{"EDITOR": filepath.Join(filepath.Dir(req), "add")}, args...)
		if code != exitError || !strings.Contains(stderr, run.want) || strings.Contains(hubFiles(t, tm), "threads/") {
			t.Fatalf("rapt %v, typed %q: code %d, stderr %q, want %q", args, run.typed, code, stderr, run.want)
		}
		if !run.edit {
			wantAll(t, "approve stdout", stdout, fmt.Sprintf("\n%s    api_key = %q\n  ⚑ secret secret-assignment at line ", "│ ", keys[0]),
				": Zx9Q…(22)\n", "The scanner flagged 2 places, each marked ⚑ after its line: check each. Type ack 2 to acknowledge them, anything else to stop: ")
		}
	}
	code, stdout, stderr := raptAs(tm, "ada", typed("ack 3", thread), nil, "approve", thread)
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

// TestReviewNeedsHumanTextSentAsByHuman: an owner who follows the
// TODO(rapt) lines of a draft answer an older rapt's agent left
// mechanically (marks the answer [by_human] and turns the TODO lines into
// text, or copies the agent's note or rapt's placeholder after
// [by_human]) never sends text they did not write as their answer.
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
		stopped      bool
		why          string // approve's refusal
	}{
		{"agent note", follow, false, "left for you: A2."},
		{"stopped placeholder", follow, true, "left for you: A1, A2."},
		{"note copied", copyNote, false, "the text holds the agent's note to you on A2: write your own answer"},
		{"placeholder copied", copyPlaceholder, true, "left for you: A1, A2."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tm, _, tip, ask := agentTeam(t)
			thread := ask(reqBody)
			agentDraft(tm, thread, tip, note, tt.stopped)
			dir := t.TempDir()
			editor := filepath.Join(dir, "editor")
			writeRepo(t, dir, map[string]string{"editor": tt.editor})
			code, stdout, stderr := raptAs(tm, "bora", typed(thread), map[string]string{"EDITOR": editor}, "approve", "--edit", thread)
			if code == exitOK {
				t.Fatalf("approve sent text Bora never wrote as her answer:\n%s", sent(t, tm, stdout))
			}
			if !strings.Contains(stderr, tt.why) || strings.Contains(hubFiles(t, tm), "002-answer") {
				t.Errorf("approve: code %d, stderr %q, want %q", code, stderr, tt.why)
			}
		})
	}
}

// TestReviewNoteVariants: an edit that carries an older rapt's agent's
// needs_human note, kept on the owner's machine, into the answer in any other shape than an exact copy (with a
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
			tm, _, tip, ask := agentTeam(t)
			thread := ask(reqBody)
			agentDraft(tm, thread, tip, note, false)
			dir := t.TempDir()
			writeRepo(t, dir, map[string]string{"ed": "#!/bin/sh\n" + tt.script + tail})
			code, stdout, stderr := raptAs(tm, "bora", typed(thread), map[string]string{"EDITOR": filepath.Join(dir, "ed")}, "approve", "--edit", thread)
			if code == exitOK {
				t.Fatalf("sent with the agent's note:\n%s", sent(t, tm, stdout))
			}
			if !strings.Contains(stderr, tt.why) || strings.Contains(hubFiles(t, tm), "002-answer") {
				t.Errorf("approve: code %d, stderr %q, want %q", code, stderr, tt.why)
			}
		})
	}
}
