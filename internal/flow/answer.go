package flow

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// ErrPending is the error, wrapped, of a draft answer a human must finish
// first: Prepare refuses it.
var ErrPending = errors.New("the answer is not finished")

// noAnswer is what an older rapt's responder wrote, on a TODO(rapt) line,
// for each question of a run that stopped.
const noAnswer = "the agent gave no answer."

var (
	// statusRe finds the **A<n>.** lines a human must still finish: one
	// that is [needs_human], and one that is [by_human] with no answer of
	// the human's after it.
	statusRe = regexp.MustCompile(`(?m)^\*\*A([0-9]+)\.\*\* \[(needs_human|by_human)\](.*)$`)
	// todoRe finds a TODO(rapt) mark anywhere in a line, as joining lines
	// (vim's J) leaves one.
	todoRe = regexp.MustCompile(`TODO\(rapt\)(?: A([0-9]+))?`)
)

// Pending reports, wrapping ErrPending, what is left to do in m if it is an
// answer with a needs_human status, a TODO(rapt) mark anywhere, or a
// [by_human] line with no answer of the human's (empty, or what rapt wrote
// for a run that stopped): which A-numbers, and how. Such an answer can't
// be sent.
func Pending(m message.Message) error {
	left, todo := Left(m)
	if !todo {
		return nil
	}
	var what []string
	for _, q := range left {
		what = append(what, fmt.Sprint("A", q))
	}
	return fmt.Errorf("%w: left for you: %s. Run 'rapt approve --edit %s': on each such **A<n>.** line, change [needs_human] to [by_human] and write your own answer after it, or change it to [not_found]; then delete every TODO(rapt) mark", ErrPending, cmp.Or(strings.Join(what, ", "), "a TODO(rapt) line"), m.Thread)
}

// Left is what Pending finds left for the human in m, an answer: the
// numbers of the questions left, in order, and todo, whether anything is,
// a TODO(rapt) mark with no number too.
func Left(m message.Message) (left []int, todo bool) {
	if m.Kind != message.KindAnswer {
		return nil, false
	}
	add := func(n string) {
		todo = true
		if q, err := strconv.Atoi(n); err == nil && !slices.Contains(left, q) {
			left = append(left, q)
		}
	}
	for _, sm := range statusRe.FindAllStringSubmatch(m.Body, -1) {
		if toWrite(sm) {
			add(sm[1])
		}
	}
	for _, sm := range todoRe.FindAllStringSubmatch(m.Body, -1) {
		add(sm[1])
	}
	slices.Sort(left)
	return left, todo
}

// toWrite reports whether sm, a statusRe match, is an answer the human
// must still write: [needs_human], or [by_human] with no text or what rapt
// writes for a run that stopped.
func toWrite(sm []string) bool {
	text := strings.Join(strings.Fields(sm[3]), " ")
	return sm[2] == "needs_human" || text == "" || strings.EqualFold(text, noAnswer)
}

// detailHead starts the block of an answer's detail for the asking agent,
// under its sources, in the answers an older rapt's responder wrote.
const detailHead = "  Detail:"

// Unfinished is Pending, or, for an answer whose text holds the agent's
// note to me, why it may not go out: what Prepare refuses, wrapping
// ErrPending.
func (f *Flow) Unfinished(m message.Message) error { return cmp.Or(Pending(m), f.NoteIn(m)) }

// minNote is the shortest note, in letters and digits, NoteIn looks for:
// a shorter one would turn up in answers that never copied it.
const minNote = 12

// agentNote is a needs_human note of the agent's to the owner.
type agentNote struct {
	A    int    `json:"a"`
	Note string `json:"note"`
}

// notesFile holds, on this machine only, the needs_human notes an older
// rapt's responder kept from every run that answered the message msgID of
// thread. rapt only reads it now: a draft answer that run left can still
// be approved, and must not carry the note out as the owner's answer.
func (f *Flow) notesFile(thread, msgID string) string {
	return filepath.Join(f.Data, "agent-notes", thread, msgID+".json")
}

// notes are the agent's notes kept for answers to msgID in thread.
func (f *Flow) notes(thread, msgID string) ([]agentNote, error) {
	var notes []agentNote
	b, err := os.ReadFile(f.notesFile(thread, msgID))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err == nil {
		err = json.Unmarshal(b, &notes)
	}
	if err != nil {
		return nil, fmt.Errorf("read the agent's notes: %w", err)
	}
	return notes, nil
}

// NoteIn reports, wrapping ErrPending, an answer m whose text holds one of
// the agent's notes kept for the message it replies to: anywhere in the
// body, in any case and with any spaces or punctuation, so a copied,
// joined, moved or extended note can't go out as the owner's answer.
func (f *Flow) NoteIn(m message.Message) error {
	if m.Kind != message.KindAnswer || m.InReplyTo == "" {
		return nil
	}
	notes, err := f.notes(m.Thread, m.InReplyTo)
	body := alnum(m.Body)
	for _, n := range notes {
		if k := alnum(n.Note); utf8.RuneCountInString(k) >= minNote && strings.Contains(body, k) {
			return fmt.Errorf("%w: the text holds the agent's note to you on A%d: write your own answer; the agent's notes never go out. Run 'rapt approve --edit %s'", ErrPending, n.A, m.Thread)
		}
	}
	return err
}

// alnum is s's letters and digits, lower-cased.
func alnum(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}
