package cli

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// TestKnown: rapt_known and 'rapt known' show only answers delivered to
// me from my threads to the project, newest first, framed; never one only
// arrived, nor one no longer valid as delivered.
func TestKnown(t *testing.T) {
	tm, thread, blob, core := reviewThread(t)
	ada, bora := mcpSession(t, tm, "ada"), mcpSession(t, tm, "bora")
	known := func(args map[string]any, want string) string {
		t.Helper()
		return callTool(t, ada, "rapt_known", args, false, want)
	}

	// Bora's answer at seq 2 arrived but is not delivered: nothing shows.
	out := known(map[string]any{"project": "core-api"}, "Nothing from core-api has been delivered to you yet: ask it with rapt_draft_request.\n")
	if strings.Contains(out, "advance()") {
		t.Fatalf("rapt_known shows an answer not delivered:\n%s", out)
	}
	tm.run("ada", "", exitOK, "Nothing from core-api has been delivered to you yet.\n", "", "known", "core-api")
	for args, want := range map[[2]string]string{
		{"nope-api", ""}:          "there is no project nope-api on the hub: rapt_directory lists them",
		{"../core", ""}:           `project "../core" is not a project slug`,
		{"core-api", "two words"}: `topic "two words" is not one plain word`,
		{"core-api", "a​b"}:       "is not one plain word",
	} {
		callTool(t, ada, "rapt_known", map[string]any{"project": args[0], "topic": args[1]}, true, want)
	}
	tm.run("ada", "", exitUsage, "", "want a <project> slug, and at most one <topic> word", "known")

	// Ada delivers seq 2, and seq 3, an older answer; seq 4 stays arrived.
	head := strings.TrimSpace(gitIn(t, core, "rev-parse", "HEAD"))
	ref := message.Ref{Project: "core-api", Commit: head}
	tm.run("ada", thread+"\n", exitOK, "Delivered seq 2 of "+thread, "", "deliver", thread)
	answerAt(t, tm, "bora", blob, 3, ref, strings.Replace(ansBody, "In advance()", "In OLDER-3()", 1), time.Now().UTC().Add(-50*time.Hour).Truncate(time.Second))
	tm.run("ada", thread+"\n", exitOK, "Delivered seq 3 of "+thread, "", "deliver", "--seq", "3", thread)
	answerBy(t, tm, "bora", blob, 4, ref, strings.Replace(ansBody, "In advance()", "In UNDELIVERED-4()", 1))

	out = known(map[string]any{"project": "core-api"}, "What core-api answered you: 2 answer(s) delivered to you, newest first; page 1 of 1.\n\nanswer delivered to you by your human\nfrom: bora\ncommit: "+head+"\n")
	t.Logf("ada: rapt_known(core-api)\n%s", out)
	frames := regexp.MustCompile(`(?s)<<<RAPT-DATA-([A-Z2-7]{26})\n(.*?)RAPT-DATA-([A-Z2-7]{26})>>>`).FindAllStringSubmatch(out, -1)
	item := "title: Refund webhook: checkout-web and core-api\n\nQ1. Where does a refund change state?\nA1. In %s(), src/refunds/job.go:40.\n\nQ2. Which refund fields are safe to send?\nA2. (not found) There is no field list yet.\n"
	if len(frames) != 2 || frames[0][2] != strings.Replace(item, "%s", "advance", 1) || frames[1][2] != strings.Replace(item, "%s", "OLDER-3", 1) ||
		frames[0][1] != frames[0][3] || frames[1][1] != frames[0][1] || strings.Contains(out, "UNDELIVERED-4") || !strings.Contains(out, "seq: 3\nanswered at: ") {
		t.Fatalf("rapt_known returned\n%s", out)
	}
	if again := known(map[string]any{"project": "core-api"}, ""); strings.Contains(again, frames[0][1]) {
		t.Errorf("a second rapt_known reused the nonce %s", frames[0][1])
	}
	out = known(map[string]any{"project": "core-api", "topic": "older"}, "What core-api answered you about \"older\": 1 answer(s)")
	if !strings.Contains(out, "Q1. Where") || strings.Contains(out, "Q2.") || strings.Contains(out, "advance") {
		t.Errorf("rapt_known about older returned\n%s", out)
	}
	known(map[string]any{"project": "core-api", "topic": "zzz"}, "Nothing from core-api about \"zzz\" has been delivered to you yet")
	callTool(t, ada, "rapt_known", map[string]any{"project": "core-api", "page": 2}, true, "there is no page 2: what core-api answered you fills 1")
	callTool(t, bora, "rapt_known", map[string]any{"project": "core-api"}, false, "Nothing from core-api has been delivered to you yet")
	// Another project of Bora's: what core-api answered is not its.
	tm.wd["bora"] = repo(t, "billing-api", "https://example.com/team/billing-api.git")
	tm.run("bora", "", exitOK, "", "", "register", "project", "--allow", "ada,bora")
	tm.run("ada", "", exitOK, "Approved billing-api v1.", "", "project", "approve", "--fingerprint", tm.fp("bora"), "billing-api")
	known(map[string]any{"project": "billing-api"}, "Nothing from billing-api has been delivered to you yet")

	// The person's view: one line per question, newest first.
	out = tm.run("ada", "", exitOK, "", "", "known", "core-api")
	t.Logf("ada: rapt known core-api\n%s", out)
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	want := []string{" · Q1 Where does a refund change state? → In advance(), src/refunds/job.go:40.", " · Q2 Which refund fields are safe to send? → not found: There is no field list yet.",
		" · 2d ago · Q1 Where does a refund change state? → In OLDER-3(), src/refunds/job.go:40.", " · 2d ago · Q2 Which refund fields are safe to send? → not found: There is no field list yet."}
	if len(lines) != len(want) {
		t.Fatalf("rapt known printed\n%s", out)
	}
	for i, l := range lines {
		if !strings.HasPrefix(l, "Refund webhook: checkout-web… · ") || !strings.HasSuffix(l, want[i]) {
			t.Errorf("line %d = %q, want …%q", i+1, l, want[i])
		}
	}
	if out = tm.run("ada", "", exitOK, "", "", "known", "core-api", "OLDER"); strings.Count(out, "\n") != 1 || !strings.Contains(out, "Q1 Where does a refund change state? → In OLDER-3()") {
		t.Errorf("rapt known core-api OLDER printed\n%s", out)
	}

	// A record whose bytes are no longer the answer's: counted, not shown.
	if err := delivery.Mark(filepath.Join(tm.homes["ada"], "data", "delivered"), delivery.Record{Thread: thread, Seq: 2, Path: "x", SHA256: "00", Delivered: time.Now()}); err != nil {
		t.Fatal(err)
	}
	out = known(map[string]any{"project": "core-api"}, "1 delivered answer(s) are not shown: no longer a valid answer to your request on the hub, byte for byte as delivered.\n")
	if strings.Contains(out, "advance()") || strings.Contains(out, "seq: 2\n") {
		t.Errorf("rapt_known shows a stale delivery:\n%s", out)
	}
	tm.run("ada", "", exitOK, "1 delivered answer(s) not shown", "", "known", "core-api")
}
