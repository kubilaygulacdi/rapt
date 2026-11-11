// Package harness runs the coding agents poke drives. An adapter knows one
// agent CLI: how to check that it is new enough, the argv that locks it
// down, and how to read its event stream into poke Events. docs/design.md
// §2.5 and §2.6 describe the responder run.
package harness

import (
	"context"
	"encoding/json"
	"io"
	"time"
)

// DefaultTimeout is how long a responder run may take when its job sets no
// Timeout.
const DefaultTimeout = 15 * time.Minute

// Harness is one agent CLI.
type Harness interface {
	// ID names the adapter, such as "claude-code".
	ID() string
	// Detect returns the CLI's version. It fails if the CLI is missing,
	// older than the adapter's minimum, or lacks a flag the lock-down uses.
	Detect(ctx context.Context) (version string, err error)
	// RunResponder runs job headless and read-only, passing each event to
	// emit as it arrives. An error from emit stops the run and is returned,
	// so a caller that cannot record an event (a full disk, a failing audit
	// log) stops the agent. A run that finished ends with a Result event.
	RunResponder(ctx context.Context, job ResponderJob, emit func(Event) error) error
}

// ResponderJob is one responder run.
type ResponderJob struct {
	Dir       string        // the snapshot: the working directory, and the only one the file tools may read
	Prompt    []byte        // the request, already wrapped as untrusted data; goes on stdin
	Rules     string        // poke's mandatory rules, appended to the system prompt
	Schema    []byte        // the JSON schema the answer must match
	SessionID string        // a UUID
	BudgetUSD float64       // the most the run may spend
	Timeout   time.Duration // the most the run may take; DefaultTimeout if zero
	Raw       io.Writer     // optional: receives the raw event stream, for tests and recordings
}

// Kind is what an Event reports.
type Kind string

// The event kinds.
const (
	Init   Kind = "init"   // the agent started: Model, Tools, Flags
	Text   Kind = "text"   // the agent wrote text: Text
	Tool   Kind = "tool"   // the agent called a tool: Tool, Path, Pattern, Glob
	Result Kind = "result" // the run ended: Status, CostUSD, Turns, Denied, Output; Text: why it failed
)

// Event is one thing the agent did. Tool results, which carry file
// contents, are never events: only the calls that asked for them are. Text
// and Output are the agent's own words, which may quote files it read.
type Event struct {
	Kind    Kind            `json:"kind"`
	Model   string          `json:"model,omitempty"`
	Tools   []string        `json:"tools,omitempty"` // the tools the agent was given
	Flags   string          `json:"flags,omitempty"` // the flag set, long values replaced by a hash
	Text    string          `json:"text,omitempty"`
	Tool    string          `json:"tool,omitempty"`
	Path    string          `json:"path,omitempty"`    // the file or directory a tool was pointed at, relative to Dir if inside it
	Pattern string          `json:"pattern,omitempty"` // a Grep regexp or Glob pattern
	Glob    string          `json:"glob,omitempty"`    // a Grep file filter
	Status  string          `json:"status,omitempty"`  // "success" or why the run failed
	CostUSD float64         `json:"cost_usd,omitempty"`
	Turns   int             `json:"turns,omitempty"`
	Denied  []string        `json:"denied,omitempty"` // tools whose use was denied
	Output  json.RawMessage `json:"output,omitempty"` // the structured answer, unvalidated
}
