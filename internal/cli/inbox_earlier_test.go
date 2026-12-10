package cli

import (
	"path/filepath"
	"testing"
)

// TestTUIEarlier: once an answer of one of Ada's threads to core-api was
// delivered to her, the view of her other thread there says so on one line,
// with the command that lists it; that thread itself, before another has
// one, and Bora's view, do not.
func TestTUIEarlier(t *testing.T) {
	tm, first, _, _ := reviewThread(t)
	req := filepath.Join(t.TempDir(), "req.md")
	writeRepo(t, filepath.Dir(req), map[string]string{"req.md": reqBody})
	second := threadRe.FindString(tm.run("ada", "", exitOK, "Drafted the request", "", "ask", "--file", req, "core-api"))
	tm.run("ada", second+"\n", exitOK, "Sent threads/", "", "approve", second)
	const line = "Earlier with core-api: 1 thread"

	ada := newTUI(t, tm, "ada")
	ada.m.SetSize(160, 400)
	ada.pick(second, "")
	ada.want("At Bora's side: waiting for the answer · " + second)
	ada.not("Earlier with") // the first's answer is not delivered yet

	tm.run("ada", first+"\n", exitOK, "Delivered seq 2 of "+first, "", "deliver", first)
	ada = newTUI(t, tm, "ada")
	ada.m.SetSize(160, 400)
	ada.pick(second, "")
	ada.want("At Bora's side: waiting for the answer · "+second, "│"+line+"\n", "── Ada · request · ")
	ada.keys("f") // the exact text has no such line
	ada.not(line)
	ada.pick(first, "")
	ada.want("Answered in part, in your Claude · " + first)
	ada.not("Earlier with")

	bora := newTUI(t, tm, "bora")
	bora.m.SetSize(160, 400)
	bora.pick(second, "")
	bora.want("│Ada asked in a question thread: reply with a document · " + second)
	bora.not("Earlier with")
}
