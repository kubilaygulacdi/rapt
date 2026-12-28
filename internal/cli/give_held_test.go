package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
)

const (
	flaggedDoc = "# Keys\n\nAsk ada" + "@" + "refunds.internal for it.\n"
	hiddenDoc  = "# Hidden\n\nAsk\u200b her.\n"
	cleanDoc   = "# Addition\n\nRetries too.\n"
)

// heldThread is a thread ada opened to core-api and bora answered, then
// ada's documents bodies, from seq 3 on.
type heldThread struct {
	tm     *team
	ada    *sdk.ClientSession
	bora   *sdk.ClientSession
	data   string // bora's data directory
	thread string
}

func newHeldThread(t *testing.T, bodies ...string) *heldThread {
	t.Helper()
	tm := newReview(t).tm
	h := &heldThread{tm: tm, ada: mcpSession(t, tm, "ada"), bora: mcpSession(t, tm, "bora"), data: filepath.Join(tm.homes["bora"], "data")}
	h.thread = sendDocument(t, tm, h.ada, "ada", "", docBody)
	sendDocument(t, tm, h.bora, "bora", h.thread, "# Re\n\nPending and paid.\n")
	for _, b := range bodies {
		tm.document("ada", h.thread, b)
	}
	return h
}

// read is bora's agent's rapt_read of seq (0: the thread), which must hold
// want.
func (h *heldThread) read(t *testing.T, seq int, want string) string {
	t.Helper()
	args := map[string]any{"thread": h.thread}
	if seq > 0 {
		args["seq"] = seq
	}
	return callTool(t, h.bora, "rapt_read", args, false, want)
}

// next is b's next check, a second on.
func next(b *tui) { b.now = b.now.Add(time.Second); b.poll() }

// giveIt chooses Give to agent (Give 2 to agent) in the selected row's menu.
func giveIt(b *tui) {
	b.t.Helper()
	chooseGive(b, "Give")
}

// chooseGive chooses item in the selected row's menu.
func chooseGive(b *tui, item string) {
	b.t.Helper()
	b.keys("m")
	n := -1
	for l := range strings.Lines(b.view()) {
		_, l, ok := strings.Cut(l, "│ ")
		if !ok || strings.HasPrefix(l, "│") {
			continue
		}
		for _, it := range []string{"Open ", "Approve ", "Edit ", "Delete ", "Retry ", "Give ", "Delete for me "} {
			if strings.HasPrefix(l, it) {
				n++
				if strings.HasPrefix(l, item+" ") {
					for range n {
						b.keys("down")
					}
					b.keys("enter")
					return
				}
				break
			}
		}
	}
	b.t.Fatalf("no %q in the menu:\n%s", item, b.view())
}

// TestGiveHeldBehindNewer: a document held for its person is given with
// Give to agent though a newer one came after it: what rapt_read says the
// person must do works, for a scanner flag and for hidden characters.
func TestGiveHeldBehindNewer(t *testing.T) {
	for name, body := range map[string]string{"flagged": flaggedDoc, "hidden": hiddenDoc} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHeldThread(t, body, cleanDoc)
			if out := h.read(t, 0, "ada 3, from ada, is held: "); !strings.Contains(out, "Retries too.") || strings.Contains(out, "Ask") {
				t.Fatalf("want seq 4 shown and seq 3 held:\n%s", out)
			}
			b := newTUI(t, h.tm, "bora")
			b.pick(h.thread, "· agent read it")
			b.keys("enter") // the latest, and the held one's title
			b.want("Retries too.", "· held for you")
			b.not("Ask")
			giveIt(b) // which shows it first
			b.want("This document is held for you: read first", "Ask", "Retries too.")
			h.wantRecords(t, nil, "")
			giveIt(b)
			out := h.read(t, 3, "document given to you by your human in rapt\nnumber: ada 3\nfrom: ada\n")
			check(t, "seq 3", out, strings.SplitAfter(body, "\n")[0])
			callToolLacks(t, h, "is held")
		})
	}
}

func callToolLacks(t *testing.T, h *heldThread, lacks string) {
	t.Helper()
	if out := callTool(t, h.bora, "rapt_status", map[string]any{"thread": h.thread}, false, "  open  documents with core-api, opened by ada\n  ada 1: "); strings.Contains(out, lacks) {
		t.Errorf("rapt_status still says %q:\n%s", lacks, out)
	}
}

// records are the seqs bora gave or was delivered, oldest record first by
// seq, and given how many times his audit log says he gave each.
func (h *heldThread) records(t *testing.T) (seqs []int, given string) {
	t.Helper()
	recs, err := delivery.Of(delivery.Dir(h.data), h.thread)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		seqs = append(seqs, r.Seq)
	}
	var es []string
	for _, e := range auditOf(t, h.tm, "bora") {
		if e.Event == audit.DocumentGivenToAgent {
			seq, _, _ := strings.Cut(e.Detail, ",")
			es = append(es, seq)
		}
	}
	return seqs, strings.Join(es, " · ")
}

func (h *heldThread) wantRecords(t *testing.T, want []int, given string) {
	t.Helper()
	if seqs, g := h.records(t); !slices.Equal(seqs, want) || g != given {
		t.Fatalf("records of seqs %v, given %q; want %v, %q", seqs, g, want, given)
	}
}

// TestGiveHeldSeveral: one choice gives every held document and the latest
// one, each with its record and audit entry. Held ones not opened are shown
// first, and nothing is given. The row waits until the agent read them all:
// one read of them is not enough, and fails in time; Retry, standalone, says
// what to type again.
func TestGiveHeldSeveral(t *testing.T) {
	t.Parallel()
	h := newHeldThread(t, flaggedDoc, hiddenDoc, cleanDoc)
	b := newTUI(t, h.tm, "bora")
	b.m.SetSize(240, 400)
	b.pick(h.thread, "· replied")
	b.want("Ada replied · give your agent the 2 held documents")
	b.keys("m")
	b.want("│ Give 3 to agent │")
	b.keys("esc")
	giveIt(b)
	b.want("2 documents here are held for you: read first, then choose Give 3 to agent again (m).", "refunds.internal")
	h.wantRecords(t, nil, "")
	if !b.m.Wide() {
		t.Error("the thread is not on the reading screen")
	}
	giveIt(b)
	b.want("3 documents given to your agent: in your Claude in core-api, type /rapt read ada 5.", "· waiting for agent…", "Waiting for your agent to read all you gave it")
	b.not("held", "WITH AGENT")
	h.wantRecords(t, []int{3, 4, 5}, "seq 3 · seq 4 · seq 5")
	callToolLacks(t, h, "is held")

	h.read(t, 5, "Retries too.")
	next(b)
	b.want("· waiting for agent…")
	b.not("WITH AGENT")
	b.now = b.now.Add(3 * time.Minute)
	b.tickOnce()
	b.pick(h.thread, "· delivery failed · Retry")
	b.want("Your agent did not read all you gave it: choose Retry, or in your Claude in core-api, type /rapt read ada 5")
	chooseGive(b, "Retry")
	b.want("3 documents given to your agent: ", "· waiting for agent…")
	h.wantRecords(t, []int{3, 4, 5}, "seq 3 · seq 4 · seq 5") // the same records
	h.read(t, 0, "Retries too.")
	next(b)
	b.want("Ada #1 · agent read it", "▸ #1 · Ada") // he never opened the first one
	b.click("▸ #1 · Ada", false)
	b.want("WITH AGENT (1)", "· with agent")
	b.not("documents given to your agent", "held", "Delivery failed", "delivery failed")
}

// TestGiveHeldLatest: a held document that is the latest is given as
// before, once it was opened.
func TestGiveHeldLatest(t *testing.T) {
	t.Parallel()
	h := newHeldThread(t, flaggedDoc)
	b := newTUI(t, h.tm, "bora")
	b.pick(h.thread, "· replied")
	b.not("held") // new to him, as before
	giveIt(b)
	b.want("This document is held for you: read first, then choose Give to agent again (m).")
	h.wantRecords(t, nil, "")
	giveIt(b)
	b.want("Given to your agent: in your Claude in core-api, type /rapt read ada 3.", "Waiting for your agent to read it")
	h.wantRecords(t, []int{3}, "seq 3")
	h.read(t, 3, "# Keys")
	next(b)
	b.want("· with agent")
	b.not("held")
}

// TestGiveHeldChanged: a document whose bytes on the hub are not those the
// person saw is not given, nor any other of the choice; the inbox shows a
// held one opened with other bytes first. (A hub whose history changed a
// file is refused whole before that.)
func TestGiveHeldChanged(t *testing.T) {
	t.Parallel()
	h := newHeldThread(t, flaggedDoc, cleanDoc)
	docs, err := delivery.Documents(h.tm.flowOf("bora"), h.thread)
	if err != nil {
		t.Fatal(err)
	}
	other := strings.Repeat("0", 64)
	open := func() (*flow.Flow, error) { return openFlow(context.Background(), h.tm.envOf("bora")) }
	for _, sums := range [][2]string{{other, docs[3].Sum}, {docs[2].Sum, other}} {
		seq := map[bool]int{true: 3, false: 4}[sums[0] == other]
		want := fmt.Sprintf("nothing was given to your agent: Ada #%d changed on the hub since you saw it: open it again", seq)
		if ds, err := delivery.Give(open, h.thread, []delivery.Choice{{Seq: 3, Sum: sums[0]}, {Seq: 4, Sum: sums[1]}}, clock); len(ds) != 0 || err == nil || err.Error() != want {
			t.Errorf("seq %d of other bytes: %+v, %v", seq, ds, err)
		}
	}
	h.wantRecords(t, nil, "")

	raw, _ := json.Marshal(map[string]string{docs[2].Path: docs[2].Sum, "held:" + docs[2].Path: other, docs[3].Path: docs[3].Sum})
	if err := os.WriteFile(filepath.Join(h.data, "opened.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	b := newTUI(t, h.tm, "bora")
	b.pick(h.thread, "· replied")
	giveIt(b)
	b.want("This document is held for you: read first")
	h.wantRecords(t, nil, "")
	giveIt(b)
	h.wantRecords(t, []int{3, 4}, "seq 3 · seq 4")
}

// TestGiveHeldLeft: a thread whose latest document the agent read, with an
// older one still held, needs the person and says so, whole at 30 columns,
// here and after a restart, until they give it; so does its thread once
// they replied, in its details, and while their reply is a draft.
func TestGiveHeldLeft(t *testing.T) {
	t.Parallel()
	h := newHeldThread(t, flaggedDoc, cleanDoc)
	b := newTUI(t, h.tm, "bora")
	b.m.SetSize(240, 400)
	h.read(t, 0, "ada 3, from ada, is held")
	next(b)
	b.pick(h.thread, "· agent read it")
	b.want("open it to read it too · give your agent the held document")
	b.keys("enter")
	b.want("Retries too.", "NEEDS YOU (1)", "· agent read it") // only the latest was opened
	b.not("WITH AGENT", "refunds.internal")
	b.keys("tab", "enter", "tab", "tab", "enter") // the two others his agent and rapt name
	b.keys("esc")
	b.m.SetSize(30, 40)
	b.want("\n   Ada #3 · give held · ", "\nGive your agent the held")
	for l := range strings.Lines(b.view()) {
		if strings.Contains(l, "give held") {
			t.Logf("at 30 columns: %q", strings.TrimRight(l, "\n"))
		}
	}
	b.m.SetSize(160, 400)
	b = newTUI(t, h.tm, "bora")
	b.want("NEEDS YOU (1)", "· give held document")

	// His agent drafts a reply first: he can give it all the same.
	callTool(t, h.bora, "rapt_draft_document", map[string]any{"thread": h.thread, "body": "# Re 2\n\nRetries: yes.\n"}, false, "saved")
	next(b)
	b.pick(h.thread, "Approve draft")
	b.want("Your document, not sent yet · give your agent the held document")
	b.menu(1)
	b.read()
	b.keys("a")
	b.click("[ Yes ]", false)
	b.want("Sent ", "WAITING (1)", "· waiting for reply", "Give your agent the held document · Sent · waiting for Ada's reply")
	b.pick(h.thread, "· waiting for reply")
	giveIt(b)
	h.wantRecords(t, []int{3, 4}, "seq 3 · seq 4")
	b.want("· waiting for agent…")
	h.read(t, 4, "Retries too.")
	b.now = b.now.Add(3 * time.Minute) // seq 3 not read: a restart says so too
	b.poll()
	b.want("· delivery failed · Retry")
	b = newTUI(t, h.tm, "bora")
	b.want("· waiting for agent…")
	b.now = b.now.Add(time.Hour)
	b.want("· delivery failed · Retry")
	h.read(t, 3, "# Keys")
	next(b)
	b.want("WAITING (1)", "· waiting for reply")
	b.not("held", "Delivery failed", "delivery failed")
}

// TestGiveHeldDraft: with a draft of mine in the thread, Give to agent is
// in its menu only while a document is held; the hand-over, its failure and
// Retry show in the draft's details, the draft first.
func TestGiveHeldDraft(t *testing.T) {
	t.Parallel()
	h := newHeldThread(t, flaggedDoc, cleanDoc)
	pane := inbox.Cancelled
	var got []inbox.Handover
	b := newTUIWith(t, h.tm, "bora", func(d *inbox.Deps) {
		d.Hand = func(_ context.Context, x inbox.Handover) (string, string) {
			if got = append(got, x); pane == inbox.Cancelled {
				return "", pane
			}
			return pane, ""
		}
	})
	callTool(t, h.bora, "rapt_draft_document", map[string]any{"thread": h.thread, "body": "# Re 2\n\nRetries: yes.\n"}, false, "saved")
	next(b)
	b.pick(h.thread, "Approve draft")
	b.keys("enter")
	giveIt(b) // shows the held one first
	giveIt(b)
	b.want("NEEDS YOU (1)", "Approve draft", "Your document, not sent yet · your agent did not read what you gave it: choose Retry", "Choose Retry in its actions (m)")
	b.keys("m")
	b.want("│ Approve ", "│ Retry ")
	b.not("│ Give ")
	b.keys("esc")
	pane = "2:3"
	chooseGive(b, "Retry")
	b.want("Approve draft", "what you gave is on its way to your agent", "Waiting for your Claude in core-api to read 2 documents…")
	b.keys("m")
	b.not("│ Give ", "│ Retry ")
	b.keys("esc")
	if len(got) != 2 || !slices.Equal(got[1].Before(), []int{3}) || got[1].Seq != 4 {
		t.Errorf("handed %+v", got)
	}
	h.read(t, 0, "# Keys")
	next(b)
	b.pick(h.thread, "Approve draft")
	b.not("on its way", "to read 2 documents", "held")
	b.keys("m")
	b.not("│ Give ", "│ Retry ")
}

// TestGiveHeldRetry: in rapt ui one hand-over names both documents; it
// fails when the agent read none or only the latest, and Retry hands both
// over again, under their records.
func TestGiveHeldRetry(t *testing.T) {
	t.Parallel()
	h := newHeldThread(t, flaggedDoc, cleanDoc)
	pane := inbox.Cancelled
	var got []inbox.Handover
	b := newTUIWith(t, h.tm, "bora", func(d *inbox.Deps) {
		d.Hand = func(_ context.Context, x inbox.Handover) (string, string) {
			if got = append(got, x); pane == inbox.Cancelled {
				return "", pane
			}
			return pane, ""
		}
	})
	b.pick(h.thread, "· replied")
	b.keys("enter")
	giveIt(b) // shows the held one first
	giveIt(b)
	b.want("· delivery failed · Retry", "Delivery failed: your agent did not read all you gave it. Choose Retry in its actions (m)")
	b.keys("m")
	b.not("│ Give ")
	b.keys("esc")
	pane = "2:3"
	chooseGive(b, "Retry")
	b.want("· waiting for agent…", "Waiting for your Claude in core-api to read 2 documents…")
	if len(got) != 2 || !reflect.DeepEqual(got[0], got[1]) {
		t.Fatalf("Retry handed %+v", got)
	}
	d := got[1].Docs()
	if len(d) != 2 || d[0].Seq != 3 || d[1].Seq != 4 || d[0].ID == "" || d[0].ID == d[1].ID || !strings.HasSuffix(d[0].Path, "/003-document.v1.md") || len(d[0].Sum) != 64 {
		t.Errorf("handed %+v", d)
	}
	h.read(t, 4, "Retries too.")
	next(b)
	b.want("· waiting for agent…")
	b.now = b.now.Add(3 * time.Minute)
	b.tickOnce()
	b.want("· delivery failed · Retry", "Your agent did not read all you gave it: choose Retry")
	h.read(t, 3, "# Keys") // late, it counts
	next(b)
	b.want("· with agent")
	b.not("Delivery failed", "delivery failed", "held")
	h.wantRecords(t, []int{3, 4}, "seq 3 · seq 4")
}

// TestGiveHeldUpgrade: v0.7.0's files say no more than they did: a held
// document given on its own there and never read, before a later one that
// the agent read, leaves the thread with the agent; one never given is
// held. v0.7.0 kept held documents as opened that it never showed, so its
// opened.json does not count for them: they are shown first, once, a restart
// after it or not. The records Give writes have only v0.7.0's fields, and
// what v0.7.0 reads in opened.json stays.
func TestGiveHeldUpgrade(t *testing.T) {
	t.Parallel()
	h := newHeldThread(t, flaggedDoc, cleanDoc)
	docs, err := delivery.Documents(h.tm.flowOf("bora"), h.thread)
	if err != nil {
		t.Fatal(err)
	}
	open := func() (*flow.Flow, error) { return openFlow(context.Background(), h.tm.envOf("bora")) }
	for i, d := range docs[2:] { // seq 3, then seq 4, as v0.7.0 gave each when it was the latest
		if _, err := delivery.Give(open, h.thread, []delivery.Choice{{Seq: d.Msg.Seq, Sum: d.Sum}}, clock.Add(time.Duration(i-5)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	h.read(t, 4, "Retries too.")
	b := newTUI(t, h.tm, "bora")
	b.want("WITH AGENT (1)", "· with agent")
	b.not("held", "Delivery failed", "delivery failed")

	h.tm.document("ada", h.thread, flaggedDoc)
	h.tm.document("ada", h.thread, cleanDoc)
	docs, err = delivery.Documents(h.tm.flowOf("bora"), h.thread)
	if err != nil {
		t.Fatal(err)
	}
	opened := map[string]string{}
	for _, d := range docs {
		opened[d.Path] = d.Sum
	}
	raw, _ := json.Marshal(opened)
	if err := os.WriteFile(filepath.Join(h.data, "opened.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	b = newTUI(t, h.tm, "bora")
	b.pick(h.thread, "· replied")
	giveIt(b)
	b.want("This document is held for you: read first, then choose Give 3 to agent again (m).", "refunds.internal")
	h.wantRecords(t, []int{3, 4}, "seq 3 · seq 4")
	b = newTUI(t, h.tm, "bora") // shown: given at once now, seq 3, never read, again too
	b.pick(h.thread, "· replied")
	giveIt(b)
	h.wantRecords(t, []int{3, 4, 5, 6}, "seq 3 · seq 4 · seq 3 · seq 5 · seq 6")
	raw, err = os.ReadFile(filepath.Join(h.data, "opened.json"))
	var kept map[string]string
	if err != nil || json.Unmarshal(raw, &kept) != nil {
		t.Fatal(err)
	}
	maps.DeleteFunc(kept, func(p, _ string) bool { _, err := message.ParsePath(p); return err != nil }) // as v0.7.0 reads it
	if !maps.Equal(kept, opened) {
		t.Errorf("v0.7.0 reads %q as opened, want %q", kept, opened)
	}
	raw, err = os.ReadFile(filepath.Join(delivery.Dir(h.data), fmt.Sprintf("%s-5.json", h.thread)))
	var rec map[string]any
	if err != nil || json.Unmarshal(raw, &rec) != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(rec)); !slices.Equal(got, []string{"delivered", "path", "seq", "sha256", "thread"}) {
		t.Errorf("a record's fields: %q", got)
	}
}

// TestGiveHeldClosed: nothing can be given in a closed thread, and its row
// says only that it is closed.
func TestGiveHeldClosed(t *testing.T) {
	t.Parallel()
	h := newHeldThread(t, flaggedDoc, cleanDoc)
	h.tm.run("ada", "", exitOK, "Drafted the close", "", "close", "--reason", "Done.", h.thread)
	h.tm.run("ada", h.thread+"\n", exitOK, "Sent ", "", "approve", h.thread)
	h.read(t, 0, "ada 3, from ada, is held: the scanner flagged 1 line(s) in it; the thread is closed, so your human can only read it in rapt\n")
	b := newTUI(t, h.tm, "bora")
	b.want("NEEDS YOU (0)", "CLOSED (1)")
	b.pick("", "CLOSED")
	b.keys("enter")
	b.pick(h.thread, "· closed")
	b.keys("m")
	b.want("│ Open ")
	b.not("│ Give ", "held", "Retry")
}

// TestGiveHeldCount: the menu says how many documents the choice gives when
// more than one, though one was read and not given on purpose; one that
// arrives while the menu is open is not given under the older words.
func TestGiveHeldCount(t *testing.T) {
	t.Parallel()
	h := newHeldThread(t, flaggedDoc)
	b := newTUI(t, h.tm, "bora")
	b.pick(h.thread, "· replied")
	b.keys("enter", "esc", "m") // read, and not given
	b.want("│ Give to agent │")
	h.tm.document("ada", h.thread, cleanDoc)
	next(b)
	b.keys("down", "enter")
	b.want("That row changed meanwhile: open its menu again.")
	h.wantRecords(t, nil, "")
	b.keys("m")
	b.want("│ Give 2 to agent │")
	b.keys("down", "enter")
	b.want("2 documents given to your agent: ")
	h.wantRecords(t, []int{3, 4}, "seq 3 · seq 4")
	h.read(t, 0, "# Keys")
	next(b)
	b.pick(h.thread, "Ada #1 · agent read it")
	b.click("▸ #1 · Ada", false)
	b.pick(h.thread, "· with agent")
	b.keys("m")
	b.want("│ Give to agent │") // the latest alone, as before
}
