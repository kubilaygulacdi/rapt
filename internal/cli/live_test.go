package cli

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
)

// TestTUILive: Ada's and Bora's inboxes each check by themselves. What one
// side sends from the CLI shows in both within one check, with a notice
// once; a check with nothing new reads nothing and says nothing.
func TestTUILive(t *testing.T) {
	r := newReview(t)
	ada, bora := newTUI(t, r.tm, "ada"), newTUI(t, r.tm, "bora")
	var thread string
	for _, c := range []struct {
		name      string
		do        func()
		ada, bora string // the notice each gets, "" none
	}{
		{"nothing", func() {}, "", ""},
		{"Ada asks", func() { thread, _, _ = r.send(reqBody) }, "Your request to Bora was sent", "New request from Ada: Refund webhook: checkout-web and core-api"},
		{"Bora answers", func() {
			r.tm.run("bora", "", exitOK, "Drafted the answer", "", "reply", "--file", r.file(ansBody), thread)
			r.tm.run("bora", thread+"\n", exitOK, "Sent threads/", "", "approve", thread)
		}, "Bora answered: Refund webhook: checkout-web and core-api", "Your answer to Ada was sent"},
		{"Ada drafts a note", func() { r.tm.run("ada", "", exitOK, "", "", "note", "--file", r.file("Thanks.\n"), thread) }, "", ""},
	} {
		c.do()
		for _, u := range []struct {
			*tui
			want string
		}{{ada, c.ada}, {bora, c.bora}} {
			n := len(u.notices)
			u.poll()
			if got := u.notices[n:]; !slices.Equal(got, slices.DeleteFunc([]string{u.want}, func(s string) bool { return s == "" })) {
				t.Errorf("%s: one check gave the notices %q, want %q", c.name, got, u.want)
			}
			if u.want != "" {
				u.tui.want(u.want)
				u.keys("down") // a key here clears it
				u.not(u.want)
			}
			u.poll() // the read audited what it received: a check sees that as new
			opens, n := u.opens, len(u.notices)
			u.poll()
			if u.opens != opens || len(u.notices) != n {
				t.Errorf("%s: a check with nothing new read %d times and gave %q", c.name, u.opens-opens, u.notices[n:])
			}
		}
	}
	ada.pick(thread, "! core-api") // the note, listed with no notice
}

// TestTUISendSyncs: a sync asked for while a check runs follows it, here
// the one after Back on the approve screen. A send through the inbox's own
// gate syncs at once, with no tick: the sent request shows, with its
// notice.
func TestTUISendSyncs(t *testing.T) {
	r := newReview(t)
	thread := r.ask(reqBody)
	u := newTUI(t, r.tm, "ada")
	_, pending := u.m.Update(inbox.TickMsg(clock)) // a check, still running
	u.pick(thread, "! core-api")
	u.menu(1)
	u.keys("esc", "q")
	second := r.ask(reqBody)
	opens := u.opens
	u.send(pending())
	if u.opens != opens+2 {
		t.Errorf("the check and the sync after Back read %d times, want 2", u.opens-opens)
	}
	u.pick(second, "! core-api")

	u.pick(thread, "! core-api")
	opens, waits := u.opens, len(u.waits)
	u.menu(1) // all of it fits: the confirm line at once
	u.keys("y")
	u.want("Sent threads/", "Your request to Bora was sent", "waiting for Bora")
	if v := u.view(); strings.Index(v, "check and send") > strings.Index(v, "waiting for Bora") {
		t.Errorf("the newer draft is not first:\n%s", v)
	}
	if u.opens != opens+2 || len(u.waits) != waits || !slices.Equal(u.notices, []string{"Your request to Bora was sent"}) {
		t.Errorf("the send read %d times (want 2: the gate, the sync), ticked %d times, noticed %q", u.opens-opens, len(u.waits)-waits, u.notices)
	}
}

// TestTUIBackoff: each failed check doubles the wait for the next, up to
// inbox.MaxWait, and opens nothing; a good one starts again at inbox.Every.
// Under a gate screen a tick checks nothing and waits for the next.
func TestTUIBackoff(t *testing.T) {
	r := newReview(t)
	thread := r.ask(reqBody)
	u := newTUI(t, r.tm, "ada")
	if !slices.Equal(u.waits, []time.Duration{inbox.Every}) {
		t.Fatalf("the first sync waits %v for the next check, want %v", u.waits, inbox.Every)
	}
	u.peekErr = errors.New("the hub is down")
	opens := u.opens
	for _, want := range []time.Duration{10, 20, 40, 80, 160, 300, 300} {
		u.poll()
		if got := u.waits[len(u.waits)-1]; got != want*time.Second {
			t.Fatalf("after a failed check the next waits %v, want %v", got, want*time.Second)
		}
	}
	u.want("the last sync failed: the hub is down")
	if u.opens != opens {
		t.Errorf("failed checks read %d times, want none", u.opens-opens)
	}
	u.peekErr = nil
	u.poll()
	u.not("the last sync failed")
	if got := u.waits[len(u.waits)-1]; got != inbox.Every {
		t.Errorf("after a good check the next waits %v, want %v", got, inbox.Every)
	}

	u.pick(thread, "! core-api")
	u.menu(1)
	peeks, opens, waits := u.peeks, u.opens, len(u.waits)
	r.ask(reqBody)
	u.poll()
	if u.peeks != peeks || u.opens != opens || len(u.waits) != waits+1 || !strings.Contains(u.view(), "sha256 ") {
		t.Errorf("a tick under the gate looked %d times and read %d times, ticked %d times", u.peeks-peeks, u.opens-opens, len(u.waits)-waits)
	}
	u.keys("esc", "q")
	if n := strings.Count(u.view(), "· Bora"); n != 2 {
		t.Errorf("%d rows, want 2:\n%s", n, u.view())
	}
}
