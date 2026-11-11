// Package responder runs one read-only responder (docs/design.md §2.5 and
// §5). It snapshots a project's committed files minus denied paths, runs a
// harness on the snapshot with a request framed as untrusted data, and
// returns the answer as validated JSON. It records what the agent did in a
// transcript and the audit log. It sends nothing and writes no draft.
package responder

import (
	"bytes"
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
	"syscall"

	"github.com/kubilaygulacdi/poke/internal/audit"
	"github.com/kubilaygulacdi/poke/internal/config"
	"github.com/kubilaygulacdi/poke/internal/harness"
	"github.com/kubilaygulacdi/poke/internal/message"
	"github.com/kubilaygulacdi/poke/internal/safefs"
)

// MaxBudgetUSD bounds a run's budget, against a typo.
const MaxBudgetUSD = 100

// Opts is one run.
type Opts struct {
	Paths     config.Paths
	Harness   harness.Harness
	Repo      string    // the project's local git repository
	Commit    string    // the revision to answer from; HEAD if empty
	Request   []byte    // the request or follow-up file, as received
	Deny      []string  // deny globs on top of DefaultDeny: the project's policy
	BudgetUSD float64   // the most the run may spend
	Env       []string  // git's environment: os.Environ() in production
	Raw       io.Writer // optional: receives the harness's raw stream
}

// Result is what a run did. When Run fails, Answers and JSON are empty:
// output that does not validate gives no answer.
type Result struct {
	RunID            string // also the agent's session id
	Transcript       string // the transcript's path
	TranscriptSHA256 string
	Commit           string // the full id of the commit the snapshot holds
	Harness          string // "<id> <version>"
	Model            string
	CostUSD          float64
	Answers          []Answer
	JSON             []byte // Answers as {"answers": […]}
}

// Run answers o.Request from a snapshot of o.Repo at o.Commit.
//
// Before the agent starts, the transcript, <data>/transcripts/<thread>/
// <run>.jsonl, is created 0600. It gets every harness event as a JSON line;
// events never hold file contents. The audit log gets responder.started
// when the agent reports its model and tools, one responder.tool per tool
// call (the path or pattern only), and responder.finished with the
// transcript's hash and, on success, the answer's hash in content_sha256.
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
	dir, release, err := snapshot(ctx, o, res.Commit, deny)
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
	log := audit.New(audit.Path(o.Paths))
	record := func(ev audit.Event, p, hash, detail string) error {
		_, err := log.Append(audit.Entry{Event: ev, Thread: req.Thread, MsgID: req.ID, Path: p, ContentSHA256: hash, Detail: printable(detail, 600)})
		return err
	}

	var result *harness.Event
	job := harness.ResponderJob{Dir: dir, Prompt: prompt(o.Request, req.Questions), Rules: rules,
		Schema: schema(req.Questions), SessionID: res.RunID, BudgetUSD: o.BudgetUSD, Raw: o.Raw}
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
			res.Model = ev.Model
			return record(audit.ResponderStarted, rel, "", fmt.Sprintf("commit %s harness %s model %s flags %s", res.Commit, res.Harness, ev.Model, ev.Flags))
		case harness.Tool:
			return record(audit.ResponderTool, "", "", ev.Tool+" "+ev.Target)
		case harness.Result:
			result = &ev
			res.CostUSD = ev.CostUSD
		}
		return nil
	})
	switch {
	case result != nil && result.Status != "success": // claude also exits 1 then; the status says why
		msg := fmt.Sprintf("the agent's run failed: %s: %.200s", result.Status, result.Text)
		if err != nil {
			msg += " (" + err.Error() + ")"
		}
		err = errors.New(msg)
	case err != nil:
	case result == nil:
		err = errors.New("the agent ended without a result")
	default:
		res.Answers, res.JSON, err = validate(result.Output, req.Questions, dir)
	}
	if serr := f.Sync(); err == nil && serr != nil {
		err = fmt.Errorf("sync transcript: %w", serr)
	}
	res.TranscriptSHA256 = hex.EncodeToString(sum.Sum(nil))
	outcome, hash := "failed: "+fmt.Sprint(err), ""
	if err == nil {
		s := sha256.Sum256(res.JSON)
		outcome, hash = "ok", hex.EncodeToString(s[:])
	}
	detail := fmt.Sprintf("transcript sha256:%s cost %.4f %s", res.TranscriptSHA256, res.CostUSD, outcome)
	if aerr := record(audit.ResponderFinished, rel, hash, detail); err == nil {
		err = aerr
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
	if err := checkGlobs(deny); err != nil {
		return message.Message{}, nil, err
	}
	req, err := message.Parse(o.Request)
	switch {
	case err != nil:
		return req, nil, fmt.Errorf("parse request: %w", err)
	case req.Kind != message.KindRequest && req.Kind != message.KindFollowup:
		return req, nil, fmt.Errorf("a %s has no questions to answer", req.Kind)
	case bytes.Contains(bytes.ToLower(o.Request), []byte("untrusted_request")):
		return req, nil, errors.New("the request holds the untrusted_request tag, which frames it for the agent; refusing it")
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
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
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

// newUUID returns a random (version 4) UUID.
func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
