package message

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
)

// wire is the front matter as YAML sees it.
type wire struct {
	Poke             int                     `yaml:"poke"`
	ID               string                  `yaml:"id"`
	Thread           string                  `yaml:"thread"`
	Kind             Kind                    `yaml:"kind"`
	Seq              int                     `yaml:"seq"`
	Version          int                     `yaml:"version"`
	Supersedes       string                  `yaml:"supersedes"`
	From             string                  `yaml:"from"`
	To               To                      `yaml:"to"`
	Created          string                  `yaml:"created"`
	Ref              Ref                     `yaml:"ref"`
	Questions        []string                `yaml:"questions"`
	InReplyTo        string                  `yaml:"in_reply_to"`
	Answers          map[string]AnswerStatus `yaml:"answers"`
	Agent            Agent                   `yaml:"agent"`
	TranscriptSHA256 string                  `yaml:"transcript_sha256"`
}

// Render returns the file bytes of m: front matter in a fixed field order and
// style, leaving out absent optional fields, then the body. The same message
// always renders to the same bytes; signatures are made over them.
func Render(m Message) ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("render message: %w", err)
	}
	var b bytes.Buffer
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	b.WriteString("---\n")
	line("poke: %d", SchemaVersion)
	line("id: %s", m.ID)
	line("thread: %s", m.Thread)
	line("kind: %s", m.Kind)
	line("seq: %d", m.Seq)
	line("version: %d", m.Version)
	line("supersedes: %s", cmp.Or(m.Supersedes, "null"))
	line("from: %s", scalar(m.From))
	line("to: { project: %s, owners: [%s] }", scalar(m.To.Project), join(m.To.Owners, scalar))
	line("created: %s", m.Created.Format(time.RFC3339))
	if m.Ref != (Ref{}) {
		line("ref: { project: %s, commit: %s }", scalar(m.Ref.Project), m.Ref.Commit)
	}
	if len(m.Questions) > 0 {
		line("questions: [%s]", join(m.Questions, qid))
	}
	if m.InReplyTo != "" {
		line("in_reply_to: %s", m.InReplyTo)
	}
	if len(m.Answers) > 0 {
		answer := func(q int) string { return qid(q) + ": " + string(m.Answers[q]) }
		line("answers: { %s }", join(slices.Sorted(maps.Keys(m.Answers)), answer))
	}
	if m.Agent != (Agent{}) {
		line("agent: { harness: %s, version: %s, model: %s }", scalar(m.Agent.Harness), scalar(m.Agent.Version), scalar(m.Agent.Model))
	}
	if m.TranscriptSHA256 != "" {
		line("transcript_sha256: %s", m.TranscriptSHA256)
	}
	b.WriteString("---\n")
	b.WriteString(m.Body)
	if b.Len() > MaxSize {
		return nil, fmt.Errorf("render message: %d bytes is over the %d-byte limit", b.Len(), MaxSize)
	}
	return b.Bytes(), nil
}

// Parse reads a message file. Messages come from other people, so Parse is
// strict: at most MaxSize bytes, schema version 1, no unknown fields, valid
// values for the kind (see Validate), and front matter byte for byte what
// Render writes. Parse(Render(m)) equals m for every valid m.
func Parse(data []byte) (Message, error) {
	m, err := parse(data)
	if err != nil {
		return Message{}, fmt.Errorf("parse message: %w", err)
	}
	return m, nil
}

func parse(data []byte) (Message, error) {
	if len(data) > MaxSize {
		return Message{}, fmt.Errorf("%d bytes is over the %d-byte limit", len(data), MaxSize)
	}
	rest, ok := bytes.CutPrefix(data, []byte("---\n"))
	front, body, closed := bytes.Cut(rest, []byte("\n---\n"))
	if !ok || !closed {
		return Message{}, errors.New(`no front matter between "---" lines`)
	}
	var w wire
	if err := decode(front, &w); err != nil {
		return Message{}, fmt.Errorf("front matter: %w", err)
	}
	if w.Poke != SchemaVersion {
		return Message{}, fmt.Errorf("schema version poke: %d is not supported (want %d)", w.Poke, SchemaVersion)
	}
	m := Message{
		ID: w.ID, Thread: w.Thread, Kind: w.Kind, Seq: w.Seq, Version: w.Version,
		Supersedes: w.Supersedes, From: w.From, To: w.To, Ref: w.Ref, InReplyTo: w.InReplyTo,
		Agent: w.Agent, TranscriptSHA256: w.TranscriptSHA256, Body: string(body),
	}
	if w.Created != "" {
		t, err := time.Parse(time.RFC3339, w.Created)
		if err != nil {
			return Message{}, fmt.Errorf("created %q is not an RFC 3339 time", w.Created)
		}
		m.Created = t
	}
	for _, s := range w.Questions {
		q, err := parseQ(s)
		if err != nil {
			return Message{}, fmt.Errorf("questions: %w", err)
		}
		m.Questions = append(m.Questions, q)
	}
	for s, status := range w.Answers {
		q, err := parseQ(s)
		if err != nil {
			return Message{}, fmt.Errorf("answers: %w", err)
		}
		if m.Answers == nil {
			m.Answers = map[int]AnswerStatus{}
		}
		m.Answers[q] = status
	}
	if err := m.Validate(); err != nil {
		return Message{}, err
	}
	canon, err := Render(m)
	if err != nil {
		return Message{}, err
	}
	if !bytes.Equal(canon, data) {
		i := 0
		for i < min(len(canon), len(data)) && canon[i] == data[i] {
			i++
		}
		return Message{}, fmt.Errorf("front matter is not in canonical form (first difference on line %d)", bytes.Count(data[:i], []byte("\n"))+1)
	}
	return m, nil
}

// decode loads YAML front matter into w, rejecting unknown and duplicate keys.
// A panic in the YAML library becomes an error: the input is untrusted.
func decode(front []byte, w *wire) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("YAML decoder panicked: %v", r)
		}
	}()
	return yaml.Load(front, w, yaml.WithKnownFields(), yaml.WithUniqueKeys())
}

// parseQ parses a question number written as Q<n>, without leading zeros.
func parseQ(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(s, "Q"))
	if err != nil || n < 1 || n > maxQuestion || qid(n) != s {
		return 0, fmt.Errorf("%q is not a question number from Q1 to Q%d", s, maxQuestion)
	}
	return n, nil
}

func qid(n int) string { return "Q" + strconv.Itoa(n) }

// yamlWords are plain scalars that YAML readers take for null or a bool.
var yamlWords = map[string]bool{"null": true, "true": true, "false": true, "yes": true, "no": true, "on": true, "off": true, "y": true, "n": true}

// scalar writes a free-form value plain when no YAML reader can take it for
// anything but that string, and double-quoted otherwise. Validate keeps '"',
// '\' and control characters out of these values, so quoting needs no escapes.
func scalar(s string) string {
	if nameRe.MatchString(s) && !yamlWords[s] {
		return s
	}
	return `"` + s + `"`
}

func join[T any](xs []T, f func(T) string) string {
	s := make([]string, len(xs))
	for i, x := range xs {
		s[i] = f(x)
	}
	return strings.Join(s, ", ")
}
