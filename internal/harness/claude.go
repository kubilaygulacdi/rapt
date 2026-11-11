package harness

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// MinClaudeVersion is the oldest Claude Code poke runs a responder on: the
// version whose flags docs/design.md §2.5 was checked against.
const MinClaudeVersion = "2.1.322"

// readOnlyTools are the tools a responder may be given. StructuredOutput is
// how Claude Code returns the --json-schema answer.
var readOnlyTools = []string{"Read", "Grep", "Glob", "StructuredOutput"}

// Caps on what poke reads from claude, so a runaway stream cannot exhaust
// memory. A tool result holding a large file is one long line. Tests lower
// them.
var (
	maxLine  = 8 << 20
	maxTotal = 64 << 20
)

// Claude is the Claude Code adapter.
type Claude struct {
	Bin string   // the executable; "claude", looked up in PATH, if empty
	Env []string // claude's environment: os.Environ() in production
}

var _ Harness = (*Claude)(nil)

// ID implements Harness.
func (c *Claude) ID() string { return "claude-code" }

func (c *Claude) bin() string { return cmp.Or(c.Bin, "claude") }

// responderArgv is the locked-down headless command line (docs/design.md
// §2.5). --restricted removes the code-running tools and WebFetch, ignores
// user, project and local settings and confines the file tools to the
// working directory; --safe-mode also drops CLAUDE.md files, memory, hooks
// and custom agents; --tools leaves three read-only tools; dontAsk with
// --permission-prompts none denies anything that would ask;
// --no-session-persistence keeps the session, and the file contents it
// holds, out of ~/.claude.
func responderArgv(job ResponderJob) []string {
	return []string{"-p",
		"--restricted", "--safe-mode", "--tools", "Read,Grep,Glob",
		"--strict-mcp-config", "--disable-slash-commands",
		"--permission-mode", "dontAsk", "--permission-prompts", "none",
		"--append-system-prompt", job.Rules,
		"--json-schema", string(job.Schema),
		"--output-format", "stream-json", "--verbose",
		"--session-id", job.SessionID, "--no-session-persistence",
		"--max-budget-usd", strconv.FormatFloat(job.BudgetUSD, 'f', -1, 64),
	}
}

// requiredChoices are flag values the lock-down needs, as --help quotes them.
var requiredChoices = []string{`"dontAsk"`, `"none"`, `"stream-json"`}

var versionRe = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)$`)

// Detect implements Harness. It runs claude --version and claude --help and
// refuses a version older than MinClaudeVersion, or a help text that lacks
// an option line for any flag of responderArgv, or any of requiredChoices.
func (c *Claude) Detect(ctx context.Context) (string, error) {
	out, err := c.output(ctx, "--version")
	if err != nil {
		return "", err
	}
	v, _, _ := strings.Cut(strings.TrimSpace(out), " ")
	have, ok := parseVersion(v)
	if !ok {
		return "", fmt.Errorf("claude --version printed %.40q, not a version", out)
	}
	if min, _ := parseVersion(MinClaudeVersion); slices.Compare(have[:], min[:]) < 0 {
		return "", fmt.Errorf("claude %s is older than %s, the oldest poke runs a responder on", v, MinClaudeVersion)
	}
	help, err := c.output(ctx, "--help")
	if err != nil {
		return "", err
	}
	for _, a := range append(responderArgv(ResponderJob{}), requiredChoices...) {
		flag := strings.HasPrefix(a, "-")
		if flag && !regexp.MustCompile(`(?m)^\s+(-[\w-]+, )*`+regexp.QuoteMeta(a)+`([\s,]|$)`).MatchString(help) ||
			strings.HasPrefix(a, `"`) && !strings.Contains(help, a) {
			return "", fmt.Errorf("claude %s lacks %s, which the responder lock-down needs", v, a)
		}
	}
	return v, nil
}

func parseVersion(s string) ([3]int, bool) {
	var v [3]int
	m := versionRe.FindStringSubmatch(s)
	for i := range v {
		if m == nil {
			return v, false
		}
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func (c *Claude) output(ctx context.Context, arg string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.bin(), arg)
	cmd.Env = c.Env
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("run claude %s: %w", arg, err)
	}
	return string(out), nil
}

// RunResponder implements Harness. It runs claude in job.Dir with the
// request on stdin and turns its stream-json output into Events. It stops
// claude and fails if the stream is malformed or over the caps, or if claude
// starts with a tool beyond readOnlyTools, an MCP server, or another
// permission mode: the lock-down is checked, not assumed.
func (c *Claude) RunResponder(ctx context.Context, job ResponderJob, emit func(Event) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	argv := responderArgv(job)
	cmd := exec.CommandContext(ctx, c.bin(), argv...)
	cmd.Dir, cmd.Env, cmd.Stdin = job.Dir, c.Env, bytes.NewReader(job.Prompt)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("start claude: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start claude: %w", err)
	}
	var r io.Reader = stdout
	if job.Raw != nil {
		r = io.TeeReader(stdout, job.Raw)
	}
	perr := parse(r, job.Dir, flagSet(argv), emit)
	if perr != nil {
		cancel()
	}
	werr := cmd.Wait()
	switch {
	case perr != nil:
		return perr
	case werr != nil:
		return fmt.Errorf("claude: %w: %.300q", werr, bytes.TrimSpace(stderr.Bytes()))
	}
	return nil
}

// parse reads stream-json lines from r and emits their Events. The first
// must be Init, so the lock-down check in decode runs before anything else.
func parse(r io.Reader, dir, flags string, emit func(Event) error) error {
	started := false
	lr := &io.LimitedReader{R: r, N: int64(maxTotal) + 1}
	sc := bufio.NewScanner(lr)
	sc.Buffer(make([]byte, 0, min(64<<10, maxLine)), maxLine)
	for sc.Scan() && lr.N > 0 {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		evs, err := decode(sc.Bytes(), dir, flags)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			if ev.Kind != Init && !started {
				return errors.New("claude sent events before its init event, so its tools are unchecked")
			}
			started = true
			if err := emit(ev); err != nil {
				return err
			}
		}
	}
	if lr.N <= 0 {
		return fmt.Errorf("claude's output is over %d bytes", maxTotal)
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("read claude's output: %w", err)
	}
	return nil
}

// streamLine holds the stream-json fields poke reads from the init,
// assistant and result events.
type streamLine struct {
	Type       string            `json:"type"`
	Subtype    string            `json:"subtype"`
	Model      string            `json:"model"`
	Tools      []string          `json:"tools"`
	MCPServers []json.RawMessage `json:"mcp_servers"`
	Permission string            `json:"permissionMode"`
	Message    struct {
		Content []struct {
			Type  string         `json:"type"`
			Text  string         `json:"text"`
			Name  string         `json:"name"`
			Input map[string]any `json:"input"`
		} `json:"content"`
	} `json:"message"`
	IsError    bool            `json:"is_error"`
	Result     string          `json:"result"`
	Errors     []string        `json:"errors"`
	CostUSD    float64         `json:"total_cost_usd"`
	Turns      int             `json:"num_turns"`
	Structured json.RawMessage `json:"structured_output"`
	Denials    []struct {
		Tool string `json:"tool_name"`
	} `json:"permission_denials"`
}

// decode turns one stream-json line into Events. Tool results, the lines
// that carry file contents, are skipped without being decoded.
func decode(line []byte, dir, flags string) ([]Event, error) {
	var head struct{ Type, Subtype string }
	if err := json.Unmarshal(line, &head); err != nil {
		return nil, errors.New("claude printed a line that is not JSON")
	}
	if head.Type != "assistant" && head.Type != "result" && (head.Type != "system" || head.Subtype != "init") {
		return nil, nil
	}
	var s streamLine
	if err := json.Unmarshal(line, &s); err != nil {
		return nil, fmt.Errorf("read claude's %s event: %w", head.Type, err)
	}
	switch s.Type {
	case "system":
		for _, t := range s.Tools {
			if !slices.Contains(readOnlyTools, t) {
				return nil, fmt.Errorf("claude started with the tool %.40q; a responder may only read", t)
			}
		}
		if len(s.MCPServers) > 0 || s.Permission != "dontAsk" {
			return nil, fmt.Errorf("claude started with MCP servers or in permission mode %.20q; refusing", s.Permission)
		}
		return []Event{{Kind: Init, Model: s.Model, Tools: s.Tools, Flags: flags}}, nil
	case "assistant":
		var evs []Event
		for _, b := range s.Message.Content {
			switch b.Type {
			case "text":
				evs = append(evs, Event{Kind: Text, Text: b.Text})
			case "tool_use":
				evs = append(evs, Event{Kind: Tool, Tool: b.Name, Target: target(b.Input, dir)})
			}
		}
		return evs, nil
	}
	ev := Event{Kind: Result, Status: s.Subtype, CostUSD: s.CostUSD, Turns: s.Turns, Output: s.Structured}
	for _, d := range s.Denials {
		ev.Denied = append(ev.Denied, d.Tool)
	}
	if s.IsError { // an API error comes as subtype "success" with is_error set
		if ev.Status == "success" {
			ev.Status = "error"
		}
		ev.Text = cmp.Or(s.Result, strings.Join(s.Errors, "; "))
	}
	return []Event{ev}, nil
}

// target shows what a tool call was pointed at: its path, pattern and glob
// inputs, with paths inside dir made relative to it.
func target(in map[string]any, dir string) string {
	var parts []string
	for _, k := range []string{"file_path", "path", "pattern", "glob"} {
		v, ok := in[k].(string)
		if !ok || v == "" {
			continue
		}
		if k == "file_path" || k == "path" {
			if v == dir {
				v = "."
			}
			v = strings.TrimPrefix(v, dir+"/")
		}
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, " ")
}

// flagSet shows argv for the audit log: flags and short values as they
// are, long values (the rules, the schema) as a hash.
func flagSet(argv []string) string {
	var out []string
	for _, a := range argv {
		switch {
		case strings.HasPrefix(a, "-"):
			out = append(out, a)
		case len(a) <= 40 && !strings.ContainsFunc(a, unicode.IsSpace):
			out[len(out)-1] += "=" + a
		default:
			sum := sha256.Sum256([]byte(a))
			out[len(out)-1] += "=sha256:" + hex.EncodeToString(sum[:6])
		}
	}
	return strings.Join(out, " ")
}
