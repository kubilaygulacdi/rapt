package message

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

const testThread = "T-7f3k9q"

// id returns a fixed ULID for a seq and version, for readable fixtures.
func id(seq, version int) string { return fmt.Sprintf("01JC9Z6V3K8R2ZQ4W7P5N1M%d%dA", seq, version) }

func at(hour, min int) time.Time { return time.Date(2026, 11, 10, hour, min, 11, 0, time.UTC) }

func with(m Message, f func(*Message)) Message { f(&m); return m }

const requestBody = `# Refund webhook: checkout-web ↔ core-api

## Context

checkout-web shows shoppers the status of their refunds. Today it polls core-api every five minutes.

## What we plan

Replace the polling with a webhook that core-api calls when a refund changes state.

## What we need from core-api

Where refunds change state, and what a webhook call could carry.

## Questions

**Q1.** Where does a refund change state, and which states exist?
**Q2.** Does core-api already send outbound webhooks? If so, how are they signed?
**Q3.** Which refund fields are safe to put in a webhook payload?
**Q4.** Is there a retry or outbox mechanism we could reuse?

## Rules for the answering agent

- Field names and types only, no example values.

## Answer format

One answer per question, citing ` + "`file:line`" + `.
`

const answerBody = `# Answer: refund webhook

## Sources used

- src/refunds/job.go
- src/webhooks/sender.go

## Read first

src/refunds/job.go drives every refund state change.

## Answers

A1 [answered] States are pending, approved, paid and failed; advance() moves between them. — src/refunds/job.go:40@4d5e6f7
A2 [answered] Yes. sender.go signs the payload with HMAC-SHA256 in an X-Signature header. — src/webhooks/sender.go:12@4d5e6f7
A3 [by_human] Bora: refund_id, order_id, state and updated_at are fine to send.
A4 [not_found] No outbox or retry queue found.

## Still open

- Q4: no retry mechanism found.
`

const followupBody = `# Follow-up: refund webhook

## Why

A2 says webhooks are signed with HMAC; A4 found no retry queue.

## Questions

**Q5.** Where is the HMAC secret configured: per receiver or globally?
**Q6.** What happens today when a webhook call fails?

## Rules for the answering agent

- Name config keys only, never their values.
`

// examples is a whole thread, one message of each kind, as in testdata/.
func examples() []Message {
	toBora := To{Project: "core-api", Owners: []string{"bora"}}
	toAda := To{Project: "checkout-web", Owners: []string{"ada"}}
	adaRef := Ref{Project: "checkout-web", Commit: "9c1e2ab"}
	return []Message{
		{
			ID: id(1, 1), Thread: testThread, Kind: KindRequest, Seq: 1, Version: 1, From: "ada", To: toBora,
			Created: at(14, 2), Ref: adaRef, Questions: []int{1, 2, 3, 4}, Body: requestBody,
		},
		{
			ID: id(2, 1), Thread: testThread, Kind: KindAnswer, Seq: 2, Version: 1, From: "bora", To: toAda,
			Created: at(15, 40), Ref: Ref{Project: "core-api", Commit: "4d5e6f7"}, InReplyTo: id(1, 1),
			Answers:          map[int]AnswerStatus{1: Answered, 2: Answered, 3: ByHuman, 4: NotFound},
			Agent:            Agent{Harness: "claude-code", Version: "2.1.322", Model: "claude-opus-5-5"},
			TranscriptSHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			Body:             answerBody,
		},
		{
			ID: id(3, 1), Thread: testThread, Kind: KindFollowup, Seq: 3, Version: 1, From: "ada", To: toBora,
			Created: at(16, 5), Ref: adaRef, Questions: []int{5, 6}, InReplyTo: id(2, 1), Body: followupBody,
		},
		{
			ID: id(4, 1), Thread: testThread, Kind: KindNote, Seq: 4, Version: 1, From: "bora", To: toAda,
			Created: at(16, 30), Body: "Out until Monday; Q5 and Q6 will follow then.\n",
		},
		{
			ID: id(5, 1), Thread: testThread, Kind: KindClose, Seq: 5, Version: 1, From: "ada", To: toBora,
			Created: at(17, 0), InReplyTo: id(3, 1), Body: "We are keeping the polling for now.\n",
		},
	}
}

func readGolden(t *testing.T, kind Kind) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", string(kind)+".md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestGolden(t *testing.T) {
	for _, m := range examples() {
		t.Run(string(m.Kind), func(t *testing.T) {
			got, err := Render(m)
			if err != nil {
				t.Fatal(err)
			}
			if again, _ := Render(m); !bytes.Equal(got, again) {
				t.Fatal("Render is not deterministic")
			}
			golden := filepath.Join("testdata", string(m.Kind)+".md")
			if *update {
				if err := os.WriteFile(golden, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if want := readGolden(t, m.Kind); string(got) != want {
				t.Errorf("Render does not match %s (go test -update rewrites it):\n%s", golden, got)
			}
			parsed, err := Parse(got)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if !reflect.DeepEqual(parsed, m) {
				t.Errorf("Parse(Render(m)) = %+v\nwant %+v", parsed, m)
			}
		})
	}
}

// TestQuoting checks that values YAML could misread are quoted and survive.
func TestQuoting(t *testing.T) {
	m := with(examples()[1], func(m *Message) {
		m.From, m.To.Owners = "null", []string{"yes", "no"}
		m.Agent = Agent{Harness: "true", Version: "2.1", Model: "claude-opus-5-5[1m]"}
	})
	data, err := Render(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`from: "null"`, `owners: ["yes", "no"]`, `agent: { harness: "true", version: "2.1", model: "claude-opus-5-5[1m]" }`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("rendered front matter lacks %s:\n%s", want, data)
		}
	}
	if got, err := Parse(data); err != nil || !reflect.DeepEqual(got, m) {
		t.Errorf("Parse(Render(m)) = %+v, %v; want m back", got, err)
	}
}

// TestOptional: a request may have no ref (the asker's repo is not a
// project), and an answer written by hand has no agent and no transcript.
func TestOptional(t *testing.T) {
	for _, m := range []Message{
		with(examples()[0], func(m *Message) { m.Ref = Ref{} }),
		with(examples()[1], func(m *Message) { m.Agent, m.TranscriptSHA256 = Agent{}, "" }),
	} {
		data, err := Render(m)
		if err != nil {
			t.Fatalf("Render %s: %v", m.Kind, err)
		}
		if s := string(data); strings.Contains(s, "ref:") == (m.Kind == KindRequest) || strings.Contains(s, "agent:") || strings.Contains(s, "transcript_sha256:") {
			t.Errorf("rendered %s:\n%s", m.Kind, s)
		}
		if got, err := Parse(data); err != nil || !reflect.DeepEqual(got, m) {
			t.Errorf("Parse(Render(%s)) = %+v, %v; want m back", m.Kind, got, err)
		}
	}
}

func TestRenderRejects(t *testing.T) {
	tests := []struct {
		name    string
		m       Message
		wantErr string
	}{
		{"invalid message", with(examples()[0], func(m *Message) { m.Questions = nil }), "must have questions"},
		{"local time", with(examples()[0], func(m *Message) { m.Created = m.Created.Local() }), "must be UTC"},
		{"over the size cap", with(examples()[3], func(m *Message) { m.Body = strings.Repeat("x", MaxSize) + "\n" }), "over the 262144-byte limit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Render(tt.m); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Render error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

// swap replaces old with new in s once, and fails the test if old is absent,
// so a stale case cannot pass by accident.
func swap(t *testing.T, s, old, new string) string {
	t.Helper()
	if !strings.Contains(s, old) {
		t.Fatalf("fixture lacks %q", old)
	}
	return strings.Replace(s, old, new, 1)
}

func TestParseRejects(t *testing.T) {
	req, ans, fup, note := readGolden(t, KindRequest), readGolden(t, KindAnswer), readGolden(t, KindFollowup), readGolden(t, KindNote)
	noteFront := strings.TrimSuffix(note, examples()[3].Body)
	tests := []struct{ name, data, wantErr string }{
		// size and framing
		{"over the size cap", req + strings.Repeat("x", MaxSize), "over the 262144-byte limit"},
		{"no front matter", "# Refund webhook\n", "no front matter"},
		{"front matter not closed", "---\nrapt: 1\n", "no front matter"},
		{"YAML syntax error", swap(t, req, "seq: 1", "seq: [1"), "front matter:"},
		// unknown things
		{"unknown field", swap(t, req, "rapt: 1\n", "rapt: 1\ncolor: blue\n"), "color"},
		{"newer schema version", swap(t, req, "rapt: 1", "rapt: 2"), "rapt: 2 is newer than this rapt's, 1: sent by a newer rapt: run 'rapt update'"},
		{"missing schema version", swap(t, req, "rapt: 1\n", ""), "rapt: 0 is not supported"},
		{"unknown kind", swap(t, req, "kind: request", "kind: question"), `kind "question" is unknown: sent by a newer rapt: run 'rapt update'`},
		{"duplicate key", swap(t, req, "kind: request\n", "kind: request\nkind: request\n"), `key "kind" appears twice`},
		// ids
		{"missing id", swap(t, req, "id: "+id(1, 1)+"\n", ""), "id is missing"},
		{"lower-case id", swap(t, req, id(1, 1), strings.ToLower(id(1, 1))), "is malformed"},
		{"id with U", swap(t, req, id(1, 1), id(1, 1)[:25]+"U"), "is malformed"},
		{"id too long", swap(t, req, id(1, 1), id(1, 1)+"0"), "is malformed"},
		{"id over 128 bits", swap(t, req, id(1, 1), "8"+id(1, 1)[1:]), "is malformed"},
		{"short thread id", swap(t, req, testThread, "T-7f3k"), `thread "T-7f3k" is malformed`},
		{"malformed in_reply_to", swap(t, fup, "in_reply_to: "+id(2, 1), "in_reply_to: A2"), `in_reply_to "A2" is malformed`},
		// seq and version
		{"seq 0", swap(t, req, "seq: 1", "seq: 0"), "seq 0 and version 1 must be at least 1"},
		{"version 2 without supersedes", swap(t, req, "version: 1", "version: 2"), "supersedes is missing"},
		{"version 1 with supersedes", swap(t, req, "supersedes: null", "supersedes: "+id(9, 9)), "version 1 cannot have supersedes"},
		// people and projects
		{"missing from", swap(t, req, "from: ada\n", ""), "from is missing"},
		{"upper-case handle", swap(t, req, "from: ada", "from: Ada"), `from "Ada" is malformed`},
		{"one-letter handle", swap(t, req, "from: ada", "from: a"), `from "a" is malformed`},
		{"no owners", swap(t, req, "owners: [bora]", "owners: []"), "to.owners is missing"},
		{"owner twice", swap(t, req, "owners: [bora]", "owners: [bora, bora]"), `lists "bora" twice`},
		{"too many owners", swap(t, req, "owners: [bora]", "owners: [o00"+strings.Repeat(", o00", 16)+"]"), "more than 16"},
		// The YAML library compares every pair of keys of a mapping: a file
		// of many keys is refused, in one pass, before it gets there.
		{"many keys", swap(t, req, "rapt: 1\n", strings.Repeat("rapt: 1\n", 30000)), `key "rapt" appears twice`},
		{"many unknown keys", swap(t, req, "rapt: 1\n", "rapt: 1\n"+strings.Repeat("a:\n", 30000)), `line 2 does not start with a known key: "a:"`},
		{"missing to", swap(t, req, "to: { project: core-api, owners: [bora] }\n", ""), "to.project is missing"},
		// created
		{"missing created", swap(t, req, "created: 2026-11-10T14:02:11Z\n", ""), "created is missing"},
		{"created not UTC", swap(t, req, "14:02:11Z", "16:02:11+02:00"), "must be UTC"},
		{"created with a fraction", swap(t, req, "14:02:11Z", "14:02:11.5Z"), "must be UTC in whole seconds"},
		{"created not a time", swap(t, req, "2026-11-10T14:02:11Z", "yesterday"), "not an RFC 3339 time"},
		// ref
		{"answer without ref", swap(t, ans, "ref: { project: core-api, commit: 4d5e6f7 }\n", ""), "ref.project is missing"},
		{"short commit", swap(t, req, "commit: 9c1e2ab", "commit: 9c1e"), `ref.commit "9c1e" is malformed`},
		// questions
		{"request without questions", swap(t, req, "questions: [Q1, Q2, Q3, Q4]\n", ""), "must have questions only if it asks them"},
		{"note with questions", swap(t, note, "created: 2026-11-10T16:30:11Z\n", "created: 2026-11-10T16:30:11Z\nquestions: [Q7]\n"), "must have questions only if it asks them"},
		{"Q with a leading zero", swap(t, req, "[Q1,", "[Q01,"), `"Q01" is not a question number`},
		{"Q0", swap(t, req, "[Q1, Q2, Q3, Q4]", "[Q0, Q1, Q2, Q3]"), `"Q0" is not a question number`},
		{"lower-case q", swap(t, req, "[Q1,", "[q1,"), `"q1" is not a question number`},
		{"Q over the limit", swap(t, req, "[Q1, Q2, Q3, Q4]", "[Q10000]"), `"Q10000" is not a question number`},
		{"questions out of order", swap(t, req, "[Q1, Q2, Q3, Q4]", "[Q1, Q2, Q4, Q3]"), "must be consecutive"},
		// kind-specific fields
		{"request with in_reply_to", swap(t, req, "Q4]\n", "Q4]\nin_reply_to: "+id(9, 9)+"\n"), "a request cannot have in_reply_to"},
		{"request with answers", swap(t, req, "Q4]\n", "Q4]\nanswers: { Q1: answered }\n"), "a request cannot have answers"},
		{"followup without in_reply_to", swap(t, fup, "in_reply_to: "+id(2, 1)+"\n", ""), "in_reply_to is missing"},
		{"answer without answers", swap(t, ans, "answers: { Q1: answered, Q2: answered, Q3: by_human, Q4: not_found }\n", ""), "answers is missing"},
		{"unknown answer status", swap(t, ans, "Q4: not_found", "Q4: maybe"), `Q4 has unknown answer status "maybe"`},
		{"answer keyed by A number", swap(t, ans, "Q1: answered", "A1: answered"), `"A1" is not a question number`},
		{"answer without agent", swap(t, ans, `agent: { harness: claude-code, version: "2.1.322", model: claude-opus-5-5 }`+"\n", ""), "agent.harness is missing"},
		{"agent with a space", swap(t, ans, `"2.1.322"`, `"2.1 beta"`), `agent.version "2.1 beta" is malformed`},
		{"answer without transcript", swap(t, ans, "transcript_sha256: e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\n", ""), "transcript_sha256 is missing"},
		{"short transcript hash", swap(t, ans, "b855\n", "\n"), `transcript_sha256 "e3b0`},
		// body
		{"missing request section", swap(t, req, "## Answer format", "## Format"), `body has no "## Answer format" section`},
		{"section only as a prefix", swap(t, req, "## Context", "## Contextual"), `body has no "## Context" section`},
		{"missing answer section", swap(t, ans, "## Still open", "### Still open"), `body has no "## Still open" section`},
		{"missing followup section", swap(t, fup, "## Why", "Why"), `body has no "## Why" section`},
		{"blank body", noteFront + " \n", "body is empty"},
		{"no final newline", strings.TrimSuffix(note, "\n"), "must end with a newline"},
		{"CRLF line endings", noteFront + "Out today.\r\n", "control character U+000D"},
		{"terminal escape", noteFront + "\x1b]52;c;aGk=\x07\n", "control character U+001B"},
		{"C1 control", noteFront + "x\u0085\n", "control character U+0085"},
		{"invalid UTF-8", noteFront + "\xff\n", "not valid UTF-8"},
		// canonical form
		{"comment", swap(t, req, "seq: 1", "seq: 1 # first"), "not in canonical form (first difference on line 6)"},
		{"needless quotes", swap(t, req, "from: ada", `from: "ada"`), "not in canonical form"},
		{"block style", swap(t, req, "to: { project: core-api, owners: [bora] }", "to:\n  project: core-api\n  owners: [bora]"), "line 10 does not start with a known key"},
		{"field order", swap(t, req, "supersedes: null\nfrom: ada\n", "from: ada\nsupersedes: null\n"), "not in canonical form"},
		{"anchor", swap(t, req, "from: ada", "from: &h ada"), "not in canonical form"},
		{"explicit null", swap(t, note, "created: 2026-11-10T16:30:11Z\n", "created: 2026-11-10T16:30:11Z\nref: null\n"), "not in canonical form"},
		{"answers out of order", swap(t, ans, "Q1: answered, Q2: answered", "Q2: answered, Q1: answered"), "not in canonical form"},
		{"seq as a string", swap(t, req, "seq: 1", `seq: "1"`), "front matter:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.data))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Parse error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func FuzzParse(f *testing.F) {
	for _, m := range examples() {
		data, err := Render(m)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Add([]byte("---\n---\n"))
	f.Add([]byte("---\nrapt: 1\nfrom: &a [*a, *a]\n---\nx\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := Parse(data)
		if err != nil {
			return
		}
		out, err := Render(m)
		if err != nil {
			t.Fatalf("Render of a parsed message: %v", err)
		}
		if !bytes.Equal(out, data) {
			t.Fatalf("Render(Parse(data)) differs from data:\n%q\n%q", out, data)
		}
		if again, err := Parse(out); err != nil || !reflect.DeepEqual(again, m) {
			t.Fatalf("Parse(Render(m)) = %+v, %v; want %+v", again, err, m)
		}
	})
}
