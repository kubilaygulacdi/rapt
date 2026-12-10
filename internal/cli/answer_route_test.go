package cli

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/projects"
	"github.com/kubilaygulacdi/rapt/internal/scan"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
	"github.com/kubilaygulacdi/rapt/internal/wake"
)

// TestSessionAnswer: an answer to my request goes, as it arrives, to my own
// claude session waiting for it, with no deliver screen: first the pane
// whose agent drafted in the thread (as an older rapt's rapt_draft_request
// recorded it), else
// one whose session works in the project I asked from. It is delivered
// (Arrive: audited answer.delivered_to_session, recorded as arrived, which
// rapt_read says), and the session is woken to read it. An answer the
// scanner flags, or one no waiting session takes, is not delivered.
func TestSessionAnswer(t *testing.T) {
	r := newReview(t)
	ada := r.tm.homes["ada"]
	web := repo(t, "checkout-web", "https://example.com/team/checkout-web.git")
	if err := projects.SaveProject(config.Paths{Config: filepath.Join(ada, "config")}, "checkout-web", projects.LocalProject{Path: web, Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	r.tm.wd["ada"] = web
	const token = "ABCDEFGHIJKLMNOPQRSTUVWX23"
	shim := filepath.Join(ada, "data", "shim", token)
	if err := os.MkdirAll(shim, 0o700); err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{}
	for _, id := range []string{"1:2", "1:3", "1:4", "1:5"} {
		dir, _ := wake.Dir(shim, id)
		lock, err := wake.Arm(dir)
		if err != nil {
			t.Fatal(err)
		}
		if id == "1:4" {
			lock.Close() // its session ended
		} else {
			t.Cleanup(func() { lock.Close() })
		}
		dirs[id] = dir
	}
	wake.SetRoot(dirs["1:2"], web) // a session in checkout-web, the project Ada asks from
	wake.SetRoot(dirs["1:3"], web)
	wake.SetRoot(dirs["1:5"], t.TempDir()) // a claude started in another repo since

	// Ada's agent in pane 1:3 drafted the request with an older rapt, whose
	// rapt mcp recorded the pane, as it records a document's.
	cs := mcpSessionAt(t, r.tm, "ada", web, map[string]string{"RAPT_SHIM": token, "RAPT_PANE": "1:3"})
	asked := r.tm.draftAsk("ada", "core-api", "# Refund webhook\n\n## Context\n\nWe poll.\n\n## What we plan\n\nA webhook.\n\n## What we need from core-api\n\nWhere states change.\n\n"+
		"## Questions\n\n**Q1.** Where does a refund change state?\n\n## Rules for the answering agent\n\nNone beyond rapt's mandatory rules.\n\n## Answer format\n\nShort.\n")
	if err := cmp.Or(wake.Asked(dirs["1:3"], asked), wake.Drafted(dirs["1:3"], asked, 1)); err != nil {
		t.Fatal(err)
	}
	if got := wake.AskedFrom(shim, asked); !slices.Equal(got, []string{dirs["1:3"]}) {
		t.Fatalf("the asking pane recorded: %q", got)
	}
	if !wake.DraftedHere(shim, asked, 1) || wake.DraftedHere(shim, asked, 2) {
		t.Fatal("the request is not recorded as drafted in its pane at seq 1, alone")
	}
	answerTo := func(thread, body string) {
		t.Helper()
		r.tm.draftReply("bora", thread, body)
		if n := len(scan.Scan(draftOf(t, r.tm, "bora", thread))); n > 0 {
			if code, stdout, stderr := raptAs(r.tm, "bora", typed(fmt.Sprintf("ack %d", n), thread), nil, "approve", thread); code != exitOK {
				t.Fatalf("bora approves the flagged answer: %d\n%s\n%s", code, stdout, stderr)
			}
			return
		}
		r.tm.run("bora", thread+"\n", exitOK, "Sent threads/", "", "approve", thread)
	}
	r.tm.run("ada", asked+"\n", exitOK, "Sent threads/", "", "approve", asked)
	answerTo(asked, strings.Replace(ansBody, "**A2.** [not_found] There is no field list yet.\n", "", 1))
	byProject, _, _ := r.send(reqBody)
	answerTo(byProject, ansBody)
	flagged, _, _ := r.send(reqBody)
	answerTo(flagged, strings.Replace(ansBody, "src/refunds/job.go drives every state change.", "src/refunds/job.go drives every state change.\n\n    api_key = \"Zx9Qw3Er7Ty1Ui5Op2AsDf\"", 1))
	lonely, _, _ := r.send(reqBody)
	answerTo(lonely, ansBody)
	behind, _, _ := r.send(reqBody) // asked from pane 1:3, whose claude is no longer in front
	wake.Asked(dirs["1:3"], behind)
	answerTo(behind, ansBody)
	moved, _, _ := r.send(reqBody) // asked from pane 1:5, whose session now works in another repo
	wake.Asked(dirs["1:5"], moved)
	answerTo(moved, ansBody)

	env := Env{
		Getenv: func(k string) string { return map[string]string{"RAPT_HOME": ada}[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + ada, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		},
	}
	events := func(id string) []string {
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
	all := func() []string { return []string{"1:2", "1:3", "1:4", "1:5"} }
	for _, c := range []struct {
		name, thread string
		claudes      func() []string
		to           string // "": not delivered
	}{
		{"to the pane that asked", asked, all, "1:3"},
		{"to a session of the project asked from", byProject, func() []string { return []string{"1:5", "1:2"} }, "1:2"},
		{"the asking pane's claude not in front", behind, func() []string { return []string{"1:2"} }, "1:2"},
		{"the asking pane's session in another repo now", moved, func() []string { return []string{"1:5", "1:2"} }, "1:2"},
		{"flagged by the scanner", flagged, all, ""},
		{"no session in front", lonely, func() []string { return nil }, ""},
	} {
		got := sessionAnswer(env, shim, c.claudes)(context.Background(), c.thread, 0)
		recs, _ := delivery.Of(delivery.Dir(filepath.Join(ada, "data")), c.thread)
		if got != (c.to != "") || len(recs) != map[bool]int{false: 0, true: 1}[c.to != ""] || len(recs) == 1 && !recs[0].Arrived {
			t.Errorf("%s: handed %v, records %+v", c.name, got, recs)
		}
		for _, id := range all() {
			var want []string
			if id == c.to {
				want = []string{`{"kind":"answer","thread":"` + c.thread + `","from":"bora","project":"core-api"}`}
			}
			if e := events(id); !slices.Equal(e, want) {
				t.Errorf("%s: pane %s got %q, want %q", c.name, id, e, want)
			}
		}
	}
	es, err := audit.New(audit.Path(config.Paths{Data: filepath.Join(ada, "data")})).Read()
	var to []string
	for _, e := range es {
		if e.Event == audit.AnswerDeliveredToSession {
			to = append(to, e.Thread)
		}
	}
	if err != nil || !slices.Equal(to, []string{asked, byProject, behind, moved}) {
		t.Errorf("answer.delivered_to_session for %q (%v), want %q", to, err, []string{asked, byProject, behind, moved})
	}
	// Arrive delivers only the bytes Pick read.
	f, err := openFlow(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	// The deliver screen's y after rapt handed the answer delivers nothing
	// again: no second audit entry, and the record stays the arrived one.
	open := func() (*flow.Flow, error) { return openFlow(context.Background(), env) }
	handedAnswer, _, _, err := delivery.Pick(f, asked, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := delivery.Deliver(open, handedAnswer, asked, now()); err == nil || !strings.Contains(err.Error(), "already delivered this answer") {
		t.Errorf("Deliver after Arrive: %v", err)
	}
	if recs, _ := delivery.Of(delivery.Dir(filepath.Join(ada, "data")), asked); len(recs) != 1 || !recs[0].Arrived {
		t.Errorf("after Deliver refused, the record is %+v", recs)
	}
	es, _ = audit.New(audit.Path(config.Paths{Data: filepath.Join(ada, "data")})).Read()
	if n := slices.IndexFunc(es, func(e audit.Entry) bool { return e.Thread == asked && e.Event == audit.AnswerDeliveredToAgent }); n >= 0 {
		t.Errorf("Deliver after Arrive audited %+v", es[n])
	}
	// And an answer its human delivered is not handed after.
	lonelyAnswer, lonelyRaw, _, err := delivery.Pick(f, lonely, 0)
	if err != nil || delivery.Deliver(open, lonelyAnswer, lonely, now()) != nil {
		t.Fatal(err)
	}
	if err := delivery.Arrive(open, lonelyAnswer, lonelyRaw, now(), func() error { return nil }); err == nil || !strings.Contains(err.Error(), "already delivered this answer") {
		t.Errorf("Arrive after Deliver: %v", err)
	}
	if recs, _ := delivery.Of(delivery.Dir(filepath.Join(ada, "data")), lonely); len(recs) != 1 || recs[0].Arrived {
		t.Errorf("after Arrive refused, the record is %+v", recs)
	}
	if err := delivery.Arrive(open, lonelyAnswer, append(lonelyRaw, '\n'), now(), func() error { return nil }); err == nil || !strings.Contains(err.Error(), "not the answer's") {
		t.Errorf("Arrive took other bytes than the answer's (%v)", err)
	}
	callTool(t, cs, "rapt_read", map[string]any{"thread": asked}, false, "answer delivered to you by rapt as it arrived, not read by your human first\nfrom: bora\n")
	callTool(t, cs, "rapt_read", map[string]any{"thread": flagged}, true, "")
}

// TestTUIAnswer: in rapt ui (Answer set), an answer to my request that
// arrives is handed to my own session, once, and the inbox reads again; one
// there at the first read is not, and 'rapt inbox --tui' hands none.
func TestTUIAnswer(t *testing.T) {
	r := newReview(t)
	before, _, _ := r.send(reqBody)
	r.tm.draftReply("bora", before, ansBody)
	r.tm.run("bora", before+"\n", exitOK, "Sent threads/", "", "approve", before)
	var handed []string
	u := newTUIWith(t, r.tm, "ada", func(d *inbox.Deps) {
		d.Answer = func(_ context.Context, thread string, seq int) bool {
			handed = append(handed, fmt.Sprintf("%s %d", thread, seq))
			return true
		}
	})
	plain := newTUI(t, r.tm, "ada")
	thread, _, _ := r.send(reqBody)
	u.poll()
	r.tm.draftReply("bora", thread, ansBody)
	r.tm.run("bora", thread+"\n", exitOK, "Sent threads/", "", "approve", thread)
	opens := u.opens
	u.poll()
	plain.poll()
	if !slices.Equal(handed, []string{thread + " 2"}) || u.opens != opens+2 {
		t.Fatalf("handed %q, %d reads; want the new answer once and a read after it", handed, u.opens-opens)
	}
	u.poll()
	if len(handed) != 1 {
		t.Errorf("a read with nothing new handed again: %q", handed)
	}
	plain.pick(thread, "  deliver")
}
