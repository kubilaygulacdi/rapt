// Package responder runs one read-only responder (docs/design.md §2.5 and
// §5). It snapshots a project's committed files, with what its working
// folder holds over them while it is on the mapped branch (worktree.go),
// minus denied paths, runs a harness on the snapshot with a request framed
// as untrusted data, and returns the answer as validated JSON. It records what the agent did in a
// transcript and the audit log. It sends nothing and writes no draft.
package responder

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/harness"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// MaxBudgetUSD bounds a run's budget, against a typo.
const MaxBudgetUSD = 100

// Opts is one run.
type Opts struct {
	Paths     config.Paths
	Harness   harness.Harness
	Repo      string              // the project's local git repository
	Commit    string              // the revision to answer from; HEAD if empty
	Branch    string              // the branch Commit is the tip of: with Repo's checkout on it, the snapshot also reads Repo's working folder
	Request   []byte              // the request or follow-up file, as received
	Deny      []string            // deny globs on top of DefaultDeny: Policy.Deny
	Include   []string            // the ignored files of Repo's working folder to read anyway, on top of Markdown ones: Policy.Include
	Rules     string              // the project's rules, appended after rapt's: Policy.Rules
	Earlier   string              // what the project answered the same asker before: flow.Flow.Earlier
	BudgetUSD float64             // the most the run may spend
	Timeout   time.Duration       // the most the agent may take; harness.DefaultTimeout if zero
	Env       []string            // git's environment: os.Environ() in production
	Raw       io.Writer           // optional: receives the harness's raw stream
	Progress  func(harness.Event) // optional: gets each event once it is recorded
}

// ErrInvalid is the error, wrapped, of a run whose answer did not validate.
var ErrInvalid = errors.New("the answer did not validate")

// Result is what a run did. When Run fails, Answers and JSON are empty:
// output that does not validate gives no answer.
type Result struct {
	RunID            string // also the agent's session id
	Transcript       string // the transcript's path
	TranscriptSHA256 string
	Commit           string // the full id of the commit the snapshot holds
	Harness          string // "<id> <version>"
	Model            string
	CostUSD          *float64 // nil if the run ended before the agent reported it
	Answers          []Answer
	JSON             []byte // Answers as {"answers": […]}
	Outcome          string // set once the agent ran: "ok", or "failed: " and fixed words that never quote the agent
}

// Run answers o.Request from a snapshot of o.Repo at o.Commit.
//
// Before the agent starts, the transcript, <data>/transcripts/<thread>/
// <run>.jsonl, is created 0600. It gets a "skipped" line for each file the
// snapshot left out (see extract), then every harness event as a JSON line;
// tool results, which carry file contents, are never events. The audit log,
// which cannot be scrubbed, gets less: responder.started when the agent
// first reports its model and tools; one responder.tool per tool call, with
// its path, glob or Glob pattern, but a Grep pattern only as its hash and
// length; and responder.finished with the transcript's hash, a fixed
// outcome and, on success, the answer's hash in content_sha256.
// If the transcript or the audit log cannot be written, the agent is
// stopped and Run fails. The snapshot is removed when Run returns; one a
// crashed run left behind is removed by a later run (see lockTmp).
func Run(ctx context.Context, o Opts) (Result, error) {
	var res Result
	req, deny, err := check(o)
	if err != nil {
		return res, err
	}
	if res.Commit, err = resolve(ctx, o); err != nil {
		return res, err
	}
	version, err := o.Harness.Detect(ctx)
	if err != nil {
		return res, fmt.Errorf("check %s: %w", o.Harness.ID(), err)
	}
	res.Harness = o.Harness.ID() + " " + version
	if err := os.MkdirAll(o.Paths.Data, 0o700); err != nil {
		return res, fmt.Errorf("create data directory: %w", err)
	}
	if err := safefs.CheckDir(o.Paths.Data, os.Getuid(), 0o022, true); err != nil {
		return res, err
	}
	dir, skipped, changed, release, err := snapshot(ctx, o, res.Commit, deny)
	if err != nil {
		return res, err
	}
	defer release()

	res.RunID = newUUID()
	rel := path.Join("transcripts", req.Thread, res.RunID+".jsonl")
	res.Transcript = filepath.Join(o.Paths.Data, filepath.FromSlash(rel))
	f, err := createTranscript(res.Transcript)
	if err != nil {
		return res, err
	}
	defer f.Close()
	sum := sha256.New()
	tw := io.MultiWriter(f, sum)
	for _, sk := range skipped { // what the agent won't find, before what it did
		line, err := json.Marshal(sk)
		if err == nil {
			_, err = tw.Write(append(line, '\n'))
		}
		if err != nil {
			return res, fmt.Errorf("write transcript: %w", err)
		}
	}
	log := audit.New(audit.Path(o.Paths))
	record := func(ev audit.Event, p, hash, detail string) error {
		_, err := log.Append(audit.Entry{Event: ev, Thread: req.Thread, MsgID: req.ID, Path: p, ContentSHA256: hash, Detail: printable(detail, 600)})
		return err
	}

	var result *harness.Event
	started := false
	job := harness.ResponderJob{Dir: dir, Prompt: append(prompt(o.Request, req.Questions, "untrusted_request_"+nonce()), earlierAnswers(o.Earlier, "earlier_answers_"+nonce())...), Rules: rules + projectRules(o.Rules, "project_rules_"+nonce()),
		Schema: schema(req.Questions), SessionID: res.RunID, BudgetUSD: o.BudgetUSD, Timeout: o.Timeout, Raw: o.Raw}
	err = o.Harness.RunResponder(ctx, job, func(ev harness.Event) error {
		line, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		if _, err := tw.Write(append(line, '\n')); err != nil {
			return fmt.Errorf("write transcript: %w", err)
		}
		switch ev.Kind {
		case harness.Init:
			if started { // a repeated init is checked by the harness, not audited again
				return nil
			}
			started, res.Model = true, ev.Model
			err = record(audit.ResponderStarted, rel, "", fmt.Sprintf("commit %s harness %s model %s flags %s", res.Commit, res.Harness, ev.Model, ev.Flags))
		case harness.Tool:
			err = record(audit.ResponderTool, "", "", toolDetail(ev))
		case harness.Result:
			result, res.CostUSD = &ev, &ev.CostUSD
		}
		if err == nil && o.Progress != nil {
			o.Progress(ev)
		}
		return err
	})
	// outcome is what the audit log says: fixed words and the harness's
	// status as a bare token, never the agent's text or quoted values.
	var outcome string
	switch {
	case result != nil && result.Status != "success": // claude also exits 1 then; the status says why
		outcome = "failed: the agent's run ended with " + token(result.Status)
		msg := fmt.Sprintf("the agent's run failed: %q: %.200q", result.Status, result.Text)
		if err != nil {
			msg += " (" + err.Error() + ")"
		}
		err = errors.New(msg)
	case errors.Is(err, context.DeadlineExceeded):
		outcome = "failed: the agent timed out"
	case err != nil:
		outcome = "failed: the agent did not finish"
	case result == nil:
		outcome, err = "failed: the agent ended without a result", errors.New("the agent ended without a result")
	default:
		if res.Answers, res.JSON, err = validate(ctx, result.Output, req.Questions, dir, changed); err != nil {
			outcome, err = "failed: the answer did not validate", fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	if serr := f.Sync(); err == nil && serr != nil {
		outcome, err = "failed: the transcript could not be written", fmt.Errorf("sync transcript: %w", serr)
	}
	res.TranscriptSHA256 = hex.EncodeToString(sum.Sum(nil))
	hash := ""
	if err == nil {
		s := sha256.Sum256(res.JSON)
		outcome, hash = "ok", hex.EncodeToString(s[:])
	}
	cost := "unknown"
	if res.CostUSD != nil {
		cost = fmt.Sprintf("%.4f", *res.CostUSD)
	}
	res.Outcome = outcome
	detail := fmt.Sprintf("transcript sha256:%s cost %s %s", res.TranscriptSHA256, cost, outcome)
	if aerr := record(audit.ResponderFinished, rel, hash, detail); err == nil && aerr != nil {
		err, res.Outcome = aerr, "failed: the run could not be audited"
	}
	if err != nil {
		res.Answers, res.JSON = nil, nil
		return res, fmt.Errorf("responder run %s: %w", res.RunID, err)
	}
	return res, nil
}

// check validates o and returns the parsed request and the deny globs.
func check(o Opts) (message.Message, []string, error) {
	if math.IsNaN(o.BudgetUSD) || o.BudgetUSD <= 0 || o.BudgetUSD > MaxBudgetUSD {
		return message.Message{}, nil, fmt.Errorf("the budget must be more than 0 and at most %d USD", MaxBudgetUSD)
	}
	deny := slices.Concat(DefaultDeny, o.Deny)
	if err := errors.Join(checkGlobs(deny), checkGlobs(o.Include), checkText("the project's rules", o.Rules)); err != nil {
		return message.Message{}, nil, err
	} else if len(o.Rules) > MaxRules {
		return message.Message{}, nil, fmt.Errorf("the project's rules are larger than %d bytes", MaxRules)
	}
	req, err := message.Parse(o.Request)
	switch {
	case err != nil:
		return req, nil, fmt.Errorf("parse request: %w", err)
	case req.Kind != message.KindRequest && req.Kind != message.KindFollowup:
		return req, nil, fmt.Errorf("a %s has no questions to answer", req.Kind)
	}
	return req, deny, nil
}

// createTranscript creates the transcript file, 0600, in directories
// private to the user.
func createTranscript(p string) (*os.File, error) {
	for _, dir := range []string{filepath.Dir(filepath.Dir(p)), filepath.Dir(p)} {
		if err := privateDir(dir); err != nil {
			return nil, fmt.Errorf("transcript directory: %w", err)
		}
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL|safefs.NoFollow, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create transcript: %w", err)
	}
	return f, nil
}

// printable makes s fit an audit detail: printable ASCII, at most n bytes.
func printable(s string, n int) string {
	b := []byte(s)
	for i, c := range b {
		if c < 0x20 || c > 0x7e {
			b[i] = '?'
		}
	}
	if len(b) > n {
		b = append(b[:n-3], "..."...)
	}
	return string(b)
}

// toolDetail is a tool call as the audit log keeps it. A Grep pattern is
// kept as its hash and length only: an injected request could have the
// agent search for a secret, and the log cannot be scrubbed.
func toolDetail(ev harness.Event) string {
	d := ev.Tool
	if ev.Path != "" {
		d += " path=" + ev.Path
	}
	if ev.Pattern != "" && ev.Tool == "Grep" {
		s := sha256.Sum256([]byte(ev.Pattern))
		d += fmt.Sprintf(" pattern=sha256:%x/len:%d", s[:8], len(ev.Pattern))
	} else if ev.Pattern != "" {
		d += " pattern=" + ev.Pattern
	}
	if ev.Glob != "" {
		d += " glob=" + ev.Glob
	}
	return d
}

// token keeps s to a short bare word for the audit log: lower-case
// letters, digits and underscores.
func token(s string) string {
	s = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			return r
		}
		return -1
	}, s)
	return cmp.Or(s[:min(len(s), 40)], "unknown")
}

// nonce returns 16 random hex digits.
func nonce() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// newUUID returns a random (version 4) UUID.
func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
