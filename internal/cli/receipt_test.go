package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
)

// tickOnce turns the spinners' ticks scheduled so far, once each: the
// inbox's retries and its read timeouts.
func (u *tui) tickOnce() {
	ts := u.ticks
	u.ticks = nil
	for _, f := range ts {
		u.send(f(u.now))
	}
}

// foot is the inbox's last line: its status and note.
func (u *tui) foot() string {
	lines := strings.Split(strings.TrimRight(u.view(), "\n"), "\n")
	return lines[len(lines)-1]
}

// TestDeliveryReceipt: in rapt ui, a given document is with the person's
// agent only once rapt_read showed it. A hand-over cancelled fails at
// once and stops trying; Retry, from the menu, hands the same record over
// again, once, with nothing more to read; one no agent read within the
// time fails; a refused read changes nothing; a late read still counts,
// and clears the hand-over's note; a document given again needs a new
// read.
func TestDeliveryReceipt(t *testing.T) {
	r := newReview(t)
	tm := r.tm
	ada, bora := mcpSession(t, tm, "ada"), mcpSession(t, tm, "bora")
	thread := sendDocument(t, tm, ada, "ada", "", docBody)
	hands := 0
	pane, open := "", inbox.Cancelled
	b := newTUIWith(t, tm, "bora", func(d *inbox.Deps) {
		d.Hand = func(context.Context, inbox.Handover) (string, string) { hands++; return pane, open }
	})

	// Cancelled: failed at once, under NEEDS YOU; no more tries.
	b.pick(thread, "· new document")
	b.menu(1)
	b.want("· delivery failed · Retry", "NEEDS YOU (1)", "Delivery failed: your agent did not read it. Choose Retry")
	b.not("WITH AGENT", "WAITING")
	b.now = b.now.Add(10 * time.Second)
	b.tickOnce()
	b.tickOnce()
	if hands != 1 {
		t.Fatalf("%d hands after a cancel, want 1", hands)
	}

	// Retry, in place of Give to agent: a Claude takes it, and the row
	// waits for its read, handed once.
	b.keys("m")
	b.want("│ Retry   ")
	b.not("Give to agent")
	b.keys("esc")
	pane, open = "2:3", ""
	b.menu(1)
	b.want("· waiting for agent…", "WAITING (1)", "Waiting for your Claude in core-api to read it…")
	b.not("WITH AGENT", "Delivery failed", "delivery failed")
	for range 3 {
		b.now = b.now.Add(20 * time.Second)
		b.tickOnce()
	}
	if hands != 2 {
		t.Fatalf("%d hands while it waits for the read, want 2: no second wake", hands)
	}

	// Not read in time: failed again.
	b.now = b.now.Add(2 * time.Minute)
	b.tickOnce()
	b.want("· delivery failed · Retry", "NEEDS YOU (1)")

	// A read rapt_read refuses records nothing.
	callTool(t, bora, "rapt_read", map[string]any{"thread": thread, "seq": 5}, true, "seq 5 of that thread is not a valid document on the hub")
	b.now = b.now.Add(time.Second)
	b.poll()
	b.want("· delivery failed · Retry")

	// A late read counts: with his agent, the failure's note gone.
	callTool(t, bora, "rapt_read", map[string]any{"thread": thread}, false, "document given to you by your human in rapt\n")
	b.now = b.now.Add(time.Second)
	b.poll()
	b.want("WITH AGENT (1)", "· with agent")
	b.not("Delivery failed", "delivery failed", "Retry", "to read it")
	if f := b.foot(); strings.Contains(f, "Delivery failed") || strings.Contains(f, "your agent") {
		t.Errorf("a stale hand-over note: %q", f)
	}

	// Given again: the old receipt does not count for the new record.
	b.pick(thread, "· with agent")
	b.menu(1)
	b.want("· waiting for agent…", "Waiting for your Claude in core-api to read it…")
	// While it is handed over: neither Give to agent, a no-op, nor Retry.
	b.keys("m")
	b.want("│ Open ")
	b.not("Give to agent", "│ Retry ")
	b.keys("esc")
	b.now = b.now.Add(time.Second)
	b.poll()
	b.want("· waiting for agent…")
	b.not("WITH AGENT")
	// Its read clears the waiting note; another note stays.
	callTool(t, bora, "rapt_read", map[string]any{"thread": thread}, false, "from: ada\n")
	b.now = b.now.Add(time.Second)
	b.poll()
	b.want("· with agent")
	if f := b.foot(); strings.Contains(f, "to read it") {
		t.Errorf("the waiting note stays after the read: %q", f)
	}
}

// TestStuckGrant: a document given by an older rapt, and never read under
// a receipt, says its delivery failed, rings no bell at the start, and
// Retry, with the mouse, hands it over again. Standalone, Retry says
// again what to type in Claude, and the note stays until the read.
func TestStuckGrant(t *testing.T) {
	r := newReview(t)
	tm := r.tm
	ada, bora := mcpSession(t, tm, "ada"), mcpSession(t, tm, "bora")
	thread := sendDocument(t, tm, ada, "ada", "", docBody)
	home := tm.homes["bora"]
	env := Env{Getenv: func(k string) string { return map[string]string{"RAPT_HOME": home}[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		}}
	f, err := openFlow(context.Background(), env)
	var docs []flow.Msg
	if err == nil {
		docs, err = delivery.Documents(f, thread)
	}
	if err != nil {
		t.Fatal(err)
	}
	open := func() (*flow.Flow, error) { return openFlow(context.Background(), env) }
	if _, err := delivery.Give(open, thread, []delivery.Choice{{Seq: 1, Sum: docs[0].Sum}}, clock.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	var got []inbox.Handover
	b := newTUIWith(t, tm, "bora", func(d *inbox.Deps) {
		d.Hand = func(_ context.Context, h inbox.Handover) (string, string) { got = append(got, h); return "2:3", "" }
	})
	b.want("· delivery failed · Retry", "NEEDS YOU (1)")
	if len(b.alerts) != 0 {
		t.Errorf("bells at the start: %q", b.alerts)
	}
	// A right click on its row, then a click on Retry.
	y := -1
	for i, l := range strings.Split(b.view(), "\n") {
		if strings.Contains(l, "· delivery failed · Retry") {
			y = i
		}
	}
	b.send(tea.MouseClickMsg{X: 4, Y: y, Button: tea.MouseRight})
	b.want("│ Retry   ")
	for i, l := range strings.Split(b.view(), "\n") {
		if x := strings.Index(l, "│ Retry "); x >= 0 {
			b.send(tea.MouseClickMsg{X: len([]rune(l[:x])) + 2, Y: i, Button: tea.MouseLeft})
			break
		}
	}
	if len(got) != 1 || got[0].Thread != thread || got[0].Seq != 1 || got[0].By != "bora" || got[0].Sum != docs[0].Sum || got[0].Path != docs[0].Path || got[0].ID == "" {
		t.Fatalf("Retry handed %+v", got)
	}
	b.want("· waiting for agent…", "WAITING (1)")
	if recs, _ := delivery.Of(delivery.Dir(filepath.Join(home, "data")), thread); len(recs) != 1 || !recs[0].Delivered.Equal(clock.Add(-time.Hour)) {
		t.Errorf("Retry changed the record: %+v", recs)
	}

	// Standalone: Retry tells what to type, which stays until the read.
	s := newTUI(t, tm, "bora")
	s.pick(thread, "· delivery failed · Retry")
	s.menu(1)
	s.want("· waiting for agent…", "Given to your agent: in your Claude in core-api, type /rapt read ada 1.")
	s.now = s.now.Add(time.Second)
	s.poll()
	s.want("type /rapt read ada 1")
	callTool(t, bora, "rapt_read", map[string]any{"thread": thread}, false, "from: ada\n")
	s.now = s.now.Add(time.Second)
	s.poll()
	s.want("· with agent")
	if f := s.foot(); strings.Contains(f, "/rapt read") {
		t.Errorf("the read's guidance stays after the read: %q", f)
	}
}

// TestReplyReceipt: a reply that came back by itself to my Claude waits
// for its read under WAITING, fails past the time, and is with my agent
// once read.
func TestReplyReceipt(t *testing.T) {
	r := newReview(t)
	tm := r.tm
	ada, bora := mcpSession(t, tm, "ada"), mcpSession(t, tm, "bora")
	thread := sendDocument(t, tm, ada, "ada", "", docBody)
	home := tm.homes["ada"]
	env := Env{Getenv: func(k string) string { return map[string]string{"RAPT_HOME": home}[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		}}
	open := func() (*flow.Flow, error) { return openFlow(context.Background(), env) }
	var u *tui
	u = newTUIWith(t, tm, "ada", func(d *inbox.Deps) {
		d.Reply = func(_ context.Context, h inbox.Handover) (bool, string) {
			f, err := open()
			var docs []flow.Msg
			if err == nil {
				docs, err = delivery.Documents(f, h.Thread)
			}
			if err != nil {
				return false, ""
			}
			raw := []byte(gitIn(t, tm.remote, "cat-file", "blob", "main:"+docs[len(docs)-1].Path))
			return delivery.ArriveDocument(open, h.Thread, h.Seq, h.Sum, raw, u.now, func() error { return nil }) == nil, ""
		}
	})
	sendDocument(t, tm, bora, "bora", thread, "# Re: refund webhook\n\nWe send pending, paid and failed.\n")
	u.now = u.now.Add(time.Minute)
	u.poll()
	u.want("· waiting for agent…", "WAITING (1)")
	u.not("WITH AGENT", "Bora replied ·")
	u.now = u.now.Add(3 * time.Minute)
	u.tickOnce()
	u.want("· delivery failed · Retry", "NEEDS YOU (1)")
	callTool(t, ada, "rapt_read", map[string]any{"thread": thread}, false, "delivered to you by rapt as it arrived")
	u.now = u.now.Add(time.Second)
	u.poll()
	u.want("WITH AGENT (1)", "· with agent")
}

// TestPeekReceipts: the inbox's cheap look moves when a read receipt
// lands, though the audit entry before it was seen already: a sync
// between them would otherwise miss it for good.
func TestPeekReceipts(t *testing.T) {
	r := newReview(t)
	home := r.tm.homes["bora"]
	env := Env{Getenv: func(k string) string { return map[string]string{"RAPT_HOME": home}[k] },
		Environ: func() []string {
			return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		}}
	peek := tuiDeps(env, fakeTTY{strings.NewReader(""), io.Discard}).Peek
	before, err := peek(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dir := delivery.ReceiptDir(filepath.Join(home, "data"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dir, clock, clock); err != nil {
		t.Fatal(err)
	}
	made, _ := peek(context.Background())
	if err := os.Chtimes(dir, clock.Add(time.Second), clock.Add(time.Second)); err != nil { // a receipt renamed into it
		t.Fatal(err)
	}
	landed, _ := peek(context.Background())
	if made == before || landed == made {
		t.Errorf("peek did not move with the receipts: %q, %q, %q", before, made, landed)
	}
}
