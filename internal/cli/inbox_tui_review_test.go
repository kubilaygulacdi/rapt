package cli

// Regression tests from the independent review of PRs #16 and #17 (the
// inbox TUI): each states a property the TUI claims.

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/poke/internal/identity"
	"github.com/kubilaygulacdi/poke/internal/message"
)

// TestReview17ManyInvalidSync: a pusher adds 6,000 junk files to one
// thread folder, each listed invalid. The TUI's sync lists them in about
// the time 'poke inbox' does, not in quadratic time.
func TestReview17ManyInvalidSync(t *testing.T) {
	tm, _, _, _ := reviewThread(t)
	files := map[string][]byte{}
	for i := range 6000 {
		files[fmt.Sprintf("threads/2026/T-zzzzzz/%03d-note.v1.md", i+2)] = []byte("junk\n")
	}
	tm.push(files, nil)
	start := time.Now()
	tm.run("ada", "", exitOK, "Invalid, never acted on (6000)", "", "inbox")
	cli := time.Since(start)
	start = time.Now()
	u := newTUI(t, tm, "ada")
	tui := time.Since(start)
	u.want("Invalid (6000)")
	t.Logf("poke inbox: %v; the TUI's first sync: %v", cli, tui)
	if tui > 3*cli+2*time.Second {
		t.Errorf("the TUI's sync took %v where 'poke inbox' took %v: the Invalid dedupe is quadratic", tui, cli)
	}
}

// TestReview17HugeThreadView: Bora answers Ada's request and adds 40
// notes, each a valid message of about 255 KiB whose second line is spaces,
// each one Printable marks. A frame of Ada's TUI lays out only the lines of
// the selected thread it shows, once per width.
func TestReview17HugeThreadView(t *testing.T) {
	tm, thread, reqBlob, _ := reviewThread(t)
	req, err := message.Parse([]byte(reqBlob))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	hubID := hubOf(t, tm, "ada").ID()
	now := time.Now().UTC().Truncate(time.Second)
	for i := range 40 {
		n := message.Message{ID: message.NewID(now.Add(time.Duration(i) * time.Millisecond)), Thread: thread, Kind: message.KindNote, Seq: 3 + i, Version: 1,
			From: "bora", To: req.To, Created: now, InReplyTo: req.ID, Body: "Note.\n" + strings.Repeat(" ", message.MaxSize-1024) + "\n"}
		b, err := message.Render(n)
		if err != nil {
			t.Fatal(err)
		}
		p := message.LocationOf(req.Created.Year(), n).Path()
		sig, err := tm.ids["bora"].Sign(identity.Target{Hub: hubID, Path: p, Purpose: identity.Author}, b)
		if err != nil {
			t.Fatal(err)
		}
		files[p], files[p+".sig"] = b, sig
	}
	tm.push(files, nil)
	tm.run("ada", "", exitOK, "/042-note.v1.md\nvalid, signed by bora", "", "show", thread)
	u := newTUI(t, tm, "ada")
	u.m.SetSize(120, 40)
	start := time.Now()
	if v := u.m.View().Content; !strings.Contains(v, thread) {
		t.Fatalf("the frame lacks the thread:\n%s", v)
	} else if took := time.Since(start); took > 200*time.Millisecond {
		t.Errorf("the first frame took %v: it laid out more of the thread's %d messages than it shows", took, len(files)/2+2)
	}
	for range 1600 { // about three notes down
		u.keys("pgdown")
	}
	start = time.Now()
	u.m.View()
	first := time.Since(start)
	start = time.Now()
	if v := u.m.View().Content; !strings.Contains(v, "<U+0020><U+0020>") {
		t.Fatalf("the frame is not in the notes:\n%s", v)
	} else if again := time.Since(start); again > first/10 {
		t.Errorf("a frame took %v, laying out the lines it shows again (%v the first time)", again, first)
	}
}

// TestReview17FixtureDomains: the open-source rule allows only generic
// names and reserved domains in fixtures, so an email in the TUI's tests
// uses a reserved name (RFC 2606/6761: example.com, .example, .test,
// .invalid, .localhost; ICANN's .internal).
func TestReview17FixtureDomains(t *testing.T) {
	email := regexp.MustCompile(`[A-Za-z0-9._-]+@([A-Za-z0-9.-]+\.[a-z]+)`)
	for _, name := range []string{"inbox_tui_test.go", "inbox_tui_review_test.go"} {
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range email.FindAllStringSubmatch(string(src), -1) {
			d := m[1]
			if d != "example.com" && d != "example.org" && d != "example.net" && !strings.HasSuffix(d, ".example") && !strings.HasSuffix(d, ".test") &&
				!strings.HasSuffix(d, ".invalid") && !strings.HasSuffix(d, ".localhost") && !strings.HasSuffix(d, ".internal") {
				t.Errorf("%s: fixture %q uses %s, a name that can be registered", name, m[0], d)
			}
		}
	}
}
