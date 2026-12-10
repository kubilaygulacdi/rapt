// Package message is the rapt message file: YAML front matter and a markdown
// body, one immutable file per message version in the hub (docs/design.md §6).
// It renders and parses that file, maps it to and from its hub path, and
// computes thread state from a set of parsed messages. It does no I/O, no
// signing and no git.
package message

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// SchemaVersion is the front matter version this package reads and writes,
// the `rapt:` field.
const SchemaVersion = 1

// MaxSize is the largest message file, in bytes, that Parse accepts and Render
// produces. Messages are untrusted input; a real one is a few KiB.
const MaxSize = 256 << 10

// MaxOwners is the most owners a project card, and so a message's
// to.owners, lists.
const MaxOwners = 16

// maxQuestion bounds question numbers, so arithmetic on them cannot overflow.
const maxQuestion = 9999

// Kind is what a message does in its thread.
type Kind string

// The message kinds of schema version 1.
const (
	KindRequest  Kind = "request"  // opens a thread with numbered questions
	KindAnswer   Kind = "answer"   // an owner's answers, in a question thread an older rapt asked
	KindFollowup Kind = "followup" // more questions, numbered on from the last
	KindNote     Kind = "note"     // free text
	KindClose    Kind = "close"    // ends the thread, with a reason
	KindDocument Kind = "document" // free markdown, titled by its first "# " line: opens a thread at seq 1, or replies in one
)

// ErrNewer ends the error of a message file this rapt can't read because
// a newer rapt wrote it: a kind or a schema version it does not know.
var ErrNewer = errors.New("sent by a newer rapt: run 'rapt update'")

// Opens reports whether m opens its thread: a request, or a document at
// seq 1.
func (m Message) Opens() bool {
	return m.Kind == KindRequest || m.Kind == KindDocument && m.Seq == 1
}

// A is k after its article, "a request" or "an answer".
func (k Kind) A() string {
	if strings.ContainsRune("aeiou", rune(string(k + " ")[0])) {
		return "an " + string(k)
	}
	return "a " + string(k)
}

// Title is a document's title: its body's first line, "# " and the title,
// trimmed; ok is false if the body does not start with one.
func Title(body string) (title string, ok bool) {
	first, _, _ := strings.Cut(body, "\n")
	t, ok := strings.CutPrefix(first, "# ")
	t = strings.TrimSpace(t)
	return t, ok && t != ""
}

// AnswerStatus is how an answer dealt with one question.
type AnswerStatus string

// The answer statuses. Only Answered and ByHuman settle a question.
const (
	Answered AnswerStatus = "answered"  // the agent answered from the repo
	NotFound AnswerStatus = "not_found" // the agent found nothing; the question stays open
	ByHuman  AnswerStatus = "by_human"  // the repo owner answered it
)

// Message is one version of one message in a thread. An optional field is
// absent when it holds its zero value.
type Message struct {
	ID               string               // a ULID, see NewID
	Thread           string               // see NewThreadID
	Kind             Kind                 //
	Seq              int                  // position in the thread, from 1
	Version          int                  // from 1; the highest version of a seq wins
	Supersedes       string               // the previous version's id; empty for version 1
	From             string               // the sender's handle
	To               To                   //
	Created          time.Time            // UTC, whole seconds
	Ref              Ref                  // the sender's repo state; optional for request, followup, note and close
	Questions        []int                // question numbers asked, Q<n> in the file (request, followup)
	InReplyTo        string               // the id replied to (answer, followup; optional for note, close)
	Answers          map[int]AnswerStatus // by question number (answer)
	Agent            Agent                // the harness that drafted the answer (answer; absent if written by hand)
	TranscriptSHA256 string               // hex SHA-256 of an older rapt's responder transcript (with Agent)
	Body             string               // markdown with LF line endings, ending in a newline
}

// To is who a message is for: a project and its owners' handles.
type To struct {
	Project string   `yaml:"project"`
	Owners  []string `yaml:"owners"`
}

// Ref is the project and commit a message was written against.
type Ref struct {
	Project string `yaml:"project"`
	Commit  string `yaml:"commit"`
}

// Agent is the harness and model that drafted an answer.
type Agent struct {
	Harness string `yaml:"harness"`
	Version string `yaml:"version"`
	Model   string `yaml:"model"`
}

// kindRules says what each kind needs. sections are the "## " headings its
// body must have, matched case-insensitively by leading words, so "What we
// need" matches "## What we need from core-api".
var kindRules = map[Kind]struct {
	sections              []string
	questions, reply, ref bool
}{
	KindRequest:  {sections: []string{"Context", "What we plan", "What we need", "Questions", "Rules", "Answer format"}, questions: true},
	KindAnswer:   {sections: []string{"Sources used", "Read first", "Answers", "Still open"}, reply: true, ref: true},
	KindFollowup: {sections: []string{"Why", "Questions", "Rules"}, questions: true, reply: true},
	KindNote:     {},
	KindClose:    {},
	KindDocument: {},
}

var (
	nameRe   = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`) // handles and project slugs
	tokenRe  = regexp.MustCompile(`^[!#-\[\]-~]{1,128}$`)          // printable ASCII but space, '"' and '\'
	commitRe = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// validHandle matches identity's handle rule.
func validHandle(s string) bool { return len(s) >= 2 && len(s) <= 32 && nameRe.MatchString(s) }

// ValidSlug reports whether s is a project slug: 2–39 characters,
// ^[a-z][a-z0-9]*(-[a-z0-9]+)*$.
func ValidSlug(s string) bool { return len(s) >= 2 && len(s) <= 39 && nameRe.MatchString(s) }

// field reports a missing or malformed front matter value.
func field(name, v string, ok bool) error {
	switch {
	case v == "":
		return fmt.Errorf("%s is missing", name)
	case !ok:
		return fmt.Errorf("%s %q is malformed", name, v)
	}
	return nil
}

// Validate checks m against the schema v1 rules: well-formed values, the
// fields its kind requires or forbids, and the sections its body needs.
func (m Message) Validate() error {
	rules, ok := kindRules[m.Kind]
	if !ok {
		return fmt.Errorf("kind %q is unknown: %w", m.Kind, ErrNewer)
	}
	if err := cmp.Or(
		field("id", m.ID, ValidID(m.ID)),
		field("thread", m.Thread, ValidThreadID(m.Thread)),
		field("from", m.From, validHandle(m.From)),
		field("to.project", m.To.Project, ValidSlug(m.To.Project)),
	); err != nil {
		return err
	}
	switch {
	case m.Seq < 1 || m.Version < 1:
		return fmt.Errorf("seq %d and version %d must be at least 1", m.Seq, m.Version)
	case m.Version == 1 && m.Supersedes != "":
		return errors.New("version 1 cannot have supersedes")
	case m.Version > 1:
		if err := field("supersedes", m.Supersedes, ValidID(m.Supersedes)); err != nil {
			return err
		}
	}
	if len(m.To.Owners) == 0 {
		return errors.New("to.owners is missing")
	} else if len(m.To.Owners) > MaxOwners {
		return fmt.Errorf("to.owners lists %d handles, more than %d", len(m.To.Owners), MaxOwners)
	}
	owners := map[string]bool{}
	for _, o := range m.To.Owners {
		if err := field("to.owners", o, validHandle(o)); err != nil {
			return err
		}
		if owners[o] {
			return fmt.Errorf("to.owners lists %q twice", o)
		}
		owners[o] = true
	}
	if m.Created.IsZero() {
		return errors.New("created is missing")
	}
	if y := m.Created.Year(); m.Created.Location() != time.UTC || m.Created.Nanosecond() != 0 || y < 1970 || y > 9999 {
		return fmt.Errorf("created %s must be UTC in whole seconds", m.Created)
	}
	if rules.ref || m.Ref != (Ref{}) {
		if err := cmp.Or(
			field("ref.project", m.Ref.Project, ValidSlug(m.Ref.Project)),
			field("ref.commit", m.Ref.Commit, commitRe.MatchString(m.Ref.Commit)),
		); err != nil {
			return err
		}
	}
	if rules.questions != (len(m.Questions) > 0) {
		return fmt.Errorf("a %s must have questions only if it asks them (questions: %v)", m.Kind, m.Questions)
	}
	for i, q := range m.Questions {
		if q < 1 || q > maxQuestion || i > 0 && q != m.Questions[i-1]+1 {
			return fmt.Errorf("questions %v must be consecutive numbers up to Q%d", m.Questions, maxQuestion)
		}
	}
	switch {
	case m.Kind == KindRequest && m.InReplyTo != "":
		return errors.New("a request cannot have in_reply_to")
	case m.Kind == KindDocument && m.Seq == 1 && m.InReplyTo != "":
		return errors.New("a document at seq 1 opens its thread: it cannot have in_reply_to")
	case m.Kind == KindDocument && m.Seq > 1 && m.InReplyTo == "":
		return errors.New("in_reply_to is missing: a document after seq 1 replies to one")
	case rules.reply || m.InReplyTo != "":
		if err := field("in_reply_to", m.InReplyTo, ValidID(m.InReplyTo)); err != nil {
			return err
		}
	}
	if _, ok := Title(m.Body); m.Kind == KindDocument && !ok {
		return errors.New(`a document's body starts with its title, a "# " line`)
	}
	if m.Kind != KindAnswer {
		if len(m.Answers) > 0 || m.Agent != (Agent{}) || m.TranscriptSHA256 != "" {
			return fmt.Errorf("a %s cannot have answers, agent or transcript_sha256", m.Kind)
		}
		return checkBody(m.Body, rules.sections)
	}
	if len(m.Answers) == 0 {
		return errors.New("answers is missing")
	}
	for q, s := range m.Answers {
		if q < 1 || q > maxQuestion {
			return fmt.Errorf("answers has question number %d", q)
		}
		if s != Answered && s != NotFound && s != ByHuman {
			return fmt.Errorf("Q%d has unknown answer status %q", q, s)
		}
	}
	if m.Agent == (Agent{}) && m.TranscriptSHA256 == "" {
		return checkBody(m.Body, rules.sections) // written by hand
	}
	if err := cmp.Or(
		field("agent.harness", m.Agent.Harness, tokenRe.MatchString(m.Agent.Harness)),
		field("agent.version", m.Agent.Version, tokenRe.MatchString(m.Agent.Version)),
		field("agent.model", m.Agent.Model, tokenRe.MatchString(m.Agent.Model)),
		field("transcript_sha256", m.TranscriptSHA256, sha256Re.MatchString(m.TranscriptSHA256)),
	); err != nil {
		return err
	}
	return checkBody(m.Body, rules.sections)
}

// checkBody checks that body is clean text with the given "## " sections. It
// rejects control characters, which a terminal would interpret, and CR, so
// line endings stay LF.
func checkBody(body string, sections []string) error {
	switch {
	case strings.TrimSpace(body) == "":
		return errors.New("body is empty")
	case !utf8.ValidString(body):
		return errors.New("body is not valid UTF-8")
	case !strings.HasSuffix(body, "\n"):
		return errors.New("body must end with a newline")
	}
	for _, r := range body {
		if r != '\n' && r != '\t' && (r < 0x20 || r >= 0x7f && r < 0xa0) {
			return fmt.Errorf("body contains control character %U", r)
		}
	}
	var headings []string
	for line := range strings.Lines(body) {
		if h, ok := strings.CutPrefix(line, "## "); ok {
			headings = append(headings, strings.ToLower(strings.TrimSpace(h))+" ")
		}
	}
	for _, s := range sections {
		want := strings.ToLower(s) + " "
		if !slices.ContainsFunc(headings, func(h string) bool { return strings.HasPrefix(h, want) }) {
			return fmt.Errorf("body has no %q section", "## "+s)
		}
	}
	return nil
}

// Uncommitted ends a source in an answer, after its path:line, when the
// file it cites differs, on the answering side, from the commit the answer
// names: an older rapt's responder read it from the project's working
// folder (docs/design.md §6).
const Uncommitted = " (uncommitted)"

// Relay is how an agent passes on to its person what rapt tells it, in
// rapt ui and its tools: "tell your human " + Relay.
const Relay = "in at most two short plain lines, with no headings, no sources, no file paths and no commands"
