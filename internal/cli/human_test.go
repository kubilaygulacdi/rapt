package cli

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// TestShowHuman: on a terminal 'rapt show' says in short, plain words what
// each message says; --full, or output that is no terminal (an agent's
// shell), is each message's exact text, as before.
func TestShowHuman(t *testing.T) {
	tm, thread, _, _ := reviewThread(t)
	show := func(term bool, args ...string) string {
		var out bytes.Buffer
		home := tm.homes["ada"]
		code := Run(context.Background(), append([]string{"show"}, append(args, thread)...), Env{
			Stdout: &out, Stderr: &out, OutIsTerminal: func() bool { return term },
			Getenv: func(k string) string { return map[string]string{"RAPT_HOME": home}[k] },
			Environ: func() []string {
				return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
			},
		})
		if code != exitOK {
			t.Fatalf("rapt show: code %d:\n%s", code, out.String())
		}
		return ansi.Strip(out.String())
	}
	human := []string{"ada asks about core-api\n", "  1. Where does a refund change state?\n", "bora answered\n", "  1. In advance(), src/refunds/job.go:40.\n", "  2. not found: "}
	exact := []string{"valid, signed by ada: request", "\n**Q1.** Where does a refund change state?\n", "\n**A1.** [answered] In advance()"}
	for _, c := range []struct {
		name       string
		out        string
		want, nots []string
	}{
		{"on a terminal", show(true), human, exact},
		{"--full", show(true, "--full"), exact, human},
		{"piped", show(false), exact, human},
	} {
		for _, w := range c.want {
			if !strings.Contains(c.out, w) {
				t.Errorf("%s: the output lacks %q:\n%s", c.name, w, c.out)
			}
		}
		for _, n := range c.nots {
			if strings.Contains(c.out, n) {
				t.Errorf("%s: the output holds %q:\n%s", c.name, n, c.out)
			}
		}
	}
}

// TestTUIFullText: the thread screen shows a person's view of the thread;
// [ Full text ] shows each message checked and its exact text, and
// [ Short view ] goes back. Another thread opens in the person's view.
func TestTUIFullText(t *testing.T) {
	r := newReview(t)
	first, _, _ := r.send(reqBody)
	second, _, _ := r.send(reqBody)
	u := newTUI(t, r.tm, "ada")
	u.m.SetSize(40, 30) // the sidebar's width: enter opens the thread screen
	u.pick(first, "waiting for answer")
	u.keys("enter")
	u.m.SetSize(120, 30) // the shell gives it the whole area
	u.want("Ada asks about core-api", "[ Full text ] [ Back ]")
	u.not("**Q1.**")
	u.click("[ Full text ]", true)
	u.want("valid, signed by ada: request 1", "**Q1.** Where does a refund", "[ Short view ] [ Back ]")
	u.click("[ Short view ]", true)
	u.want("Ada asks about core-api", "[ Full text ] [ Back ]")
	u.keys("f", "esc")
	u.m.SetSize(40, 30)
	u.pick(second, "waiting for answer")
	u.keys("enter")
	u.m.SetSize(120, 30)
	u.want("Ada asks about core-api", "[ Full text ] [ Back ]")
}
