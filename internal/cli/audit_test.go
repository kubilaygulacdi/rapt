package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/drafts"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// bodyMarker is in every draft body; no audit output may contain it.
const bodyMarker = "BODY-MARKER-9c41e7"

func TestAudit(t *testing.T) {
	home := t.TempDir()
	env := map[string]string{"RAPT_HOME": home}
	data := filepath.Join(home, "data")
	logPath := filepath.Join(data, "audit.jsonl")

	code, stdout, stderr := run(t, env, "audit", "verify")
	if code != exitOK || stdout != logPath+": 0 entries, chain intact\n" || stderr != "" {
		t.Fatalf("verify on no log: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if code, stdout, _ = run(t, env, "audit"); code != exitOK || stdout != "No audit entries.\n" {
		t.Fatalf("audit on no log: code %d, stdout %q", code, stdout)
	}

	store := drafts.New(filepath.Join(data, "drafts"), audit.New(logPath))
	m := message.Message{
		ID: message.NewID(time.Now()), Thread: "T-7f3k9q", Kind: message.KindNote, Seq: 4, Version: 1,
		From: "bora", To: message.To{Project: "checkout-web", Owners: []string{"ada"}},
		Created: time.Date(2026, 11, 10, 16, 30, 11, 0, time.UTC), Body: "Secret plan " + bodyMarker + "\n",
	}
	if err := store.Save(m); err != nil {
		t.Fatal(err)
	}
	m.Body = "Edited plan " + bodyMarker + "\n"
	if err := store.Save(m); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(m.Thread, 4, 1); err != nil {
		t.Fatal(err)
	}
	other := m
	other.Thread, other.Seq = "T-abcdef", 1
	if err := store.Save(other); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout []string
		notStdout  string
		wantStderr string
	}{
		{"all", []string{"audit"}, exitOK, []string{
			"SEQ  TIME (UTC)", "draft.created", "draft.edited", "draft.deleted", "T-abcdef",
			"drafts/T-7f3k9q/004-note.v1.md", "replaces sha256:", "msg " + m.ID,
		}, "", ""},
		{"one thread", []string{"audit", "--thread", "T-7f3k9q"}, exitOK, []string{"draft.deleted"}, "T-abcdef", ""},
		{"no such thread", []string{"audit", "--thread", "T-zzzzzz"}, exitOK, []string{"No audit entries."}, "", ""},
		{"bad thread", []string{"audit", "--thread", "../x"}, exitUsage, nil, "", "is not a document's number"},
		{"verify", []string{"audit", "verify"}, exitOK, []string{logPath + ": 4 entries, chain intact\n"}, "", ""},
		{"verify extra arg", []string{"audit", "verify", "x"}, exitUsage, nil, "", `unexpected argument "x"`},
		{"flag before subcommand", []string{"audit", "--thread", "../x", "verify"}, exitUsage, nil, "",
			`rapt audit: flag -thread of "rapt audit" cannot be used with "verify"`},
		{"help", []string{"help", "audit"}, exitOK, []string{"Usage: rapt audit [flags]", "verify  Check the audit log's hash chain"}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := run(t, env, tt.args...)
			if code != tt.wantCode {
				t.Errorf("exit code %d, want %d (stderr %q)", code, tt.wantCode, stderr)
			}
			for _, want := range tt.wantStdout {
				check(t, "stdout", stdout, want)
			}
			if tt.notStdout != "" && strings.Contains(stdout, tt.notStdout) {
				t.Errorf("stdout contains %q:\n%s", tt.notStdout, stdout)
			}
			check(t, "stderr", stderr, tt.wantStderr)
			if strings.Contains(stdout+stderr, bodyMarker) {
				t.Errorf("output contains a draft body:\n%s%s", stdout, stderr)
			}
		})
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(bodyMarker)) {
		t.Error("the audit log contains a draft body")
	}

	// Edit line 2 and garble line 4: verify lists both, and audit prints but fails.
	ls := bytes.Split(bytes.Replace(raw, []byte(`"seq":2,`), []byte(`"seq":9,`), 1), []byte("\n"))
	ls[3] = []byte("garbage")
	if err := os.WriteFile(logPath, bytes.Join(ls, []byte("\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = run(t, env, "audit", "verify")
	if want := "rapt audit verify: audit chain broken in 2 places:\n" +
		"  line 2 [unexplained]: the hash does not match the entry (the line was edited)\n" +
		"  line 4 [unexplained]: not a JSON entry with the known fields\n" +
		"[marked]: "; code != exitError || stdout != "" || !strings.HasPrefix(stderr, want) {
		t.Errorf("verify on an edited log: code %d, stdout %q, stderr\n%s\nwant it to start with\n%s", code, stdout, stderr, want)
	}
	code, stdout, stderr = run(t, env, "audit")
	if code != exitError || !strings.Contains(stdout, "draft.deleted") || !strings.Contains(stderr, "line 2") ||
		strings.Contains(stdout+stderr, bodyMarker) {
		t.Errorf("audit on an edited log: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}
