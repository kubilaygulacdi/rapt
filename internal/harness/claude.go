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
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/kubilaygulacdi/rapt/internal/proctree"
)

// MinClaudeVersion is the oldest Claude Code rapt runs a responder on: the
// version whose flags docs/design.md §2.5 was checked against.
const MinClaudeVersion = "2.1.322"

// readOnlyTools are the tools a responder may be given. StructuredOutput is
// how Claude Code returns the --json-schema answer.
var readOnlyTools = []string{"Read", "Grep", "Glob", "StructuredOutput"}

// Caps on what rapt reads from claude, so a runaway stream cannot exhaust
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

// NoCmd is why rapt refuses npm's claude.cmd (or a .bat) on Windows: for
// the responder, for install and for rapt ui's shim.
const NoCmd = "rapt needs Claude Code's own claude.exe on Windows: npm's claude.cmd can't pass rapt's arguments intact. Install it with: irm https://claude.ai/install.ps1 | iex"

// CheckBin refuses a claude at path that goos runs through cmd.exe: a .cmd
// or .bat on Windows. cmd.exe re-parses its arguments, which Go does not
// escape for it: a newline in rapt's rules would end the command, and the
// quotes in its JSON would be mangled.
func CheckBin(goos, path string) error {
	if ext := strings.ToLower(filepath.Ext(path)); goos == "windows" && (ext == ".cmd" || ext == ".bat") {
		return errors.New(NoCmd)
	}
	return nil
}

// command is claude with args, unless CheckBin refuses it.
func (c *Claude) command(ctx context.Context, args ...string) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, c.bin(), args...)
	return cmd, CheckBin(runtime.GOOS, cmd.Path)
}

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

// requiredChoices are flag values the lock-down needs, as --help quotes
// them under each flag.
var requiredChoices = map[string]string{
	"--permission-mode": `"dontAsk"`, "--permission-prompts": `"none"`, "--output-format": `"stream-json"`,
}

var versionRe = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)$`)

// Detect implements Harness. It runs claude --version and claude --help and
// refuses a version older than MinClaudeVersion, or a help text without an
// option for every flag of responderArgv, or without requiredChoices in
// those flags' own descriptions.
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
		return "", fmt.Errorf("claude %s is older than %s, the oldest rapt runs a responder on", v, MinClaudeVersion)
	}
	help, err := c.output(ctx, "--help")
	if err != nil {
		return "", err
	}
	for _, a := range responderArgv(ResponderJob{}) {
		if !strings.HasPrefix(a, "-") {
			continue
		}
		text, ok := option(help, a)
		if choice := requiredChoices[a]; !ok || !strings.Contains(text, choice) {
			return "", fmt.Errorf("claude %s lacks %s, which the responder lock-down needs", v, strings.TrimSpace(a+" "+choice))
		}
	}
	return v, nil
}

var nextOption = regexp.MustCompile(`(?m)^(  -|\S)`)

// option returns the --help text of flag: its option line and the
// description under it, up to the next option or section.
func option(help, flag string) (string, bool) {
	loc := regexp.MustCompile(`(?m)^\s+(-[\w-]+, )*` + regexp.QuoteMeta(flag) + `([\s,]|$)`).FindStringIndex(help)
	if loc == nil {
		return "", false
	}
	rest := help[loc[1]:]
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 { // the description goes on until the next option line
		if end := nextOption.FindStringIndex(rest[nl+1:]); end != nil {
			rest = rest[:nl+1+end[0]]
		}
	}
	return help[loc[0]:loc[1]] + rest, true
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
	cmd, err := c.command(ctx, arg)
	if err != nil {
		return "", err
	}
	cmd.Env = c.env("", "")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("run claude %s: %w", arg, err)
	}
	return string(out), nil
}

// waitDelay is how long a cancelled claude gets between SIGTERM and SIGKILL,
// and on Windows before its job is ended.
var waitDelay = 5 * time.Second

// RunResponder implements Harness. It runs claude in job.Dir with the
// request on stdin, the environment env builds and a timeout, and turns its
// stream-json output into Events. It stops claude and fails if the stream
// is malformed or over the caps, or if claude's init event is not the
// locked-down setup decode expects: the lock-down is checked, not assumed.
func (c *Claude) RunResponder(ctx context.Context, job ResponderJob, emit func(Event) error) error {
	timeout := cmp.Or(job.Timeout, DefaultTimeout)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	xdg, err := writeGitConfig()
	if err != nil {
		return err
	}
	defer os.RemoveAll(xdg)
	argv := responderArgv(job)
	cmd, err := c.command(ctx, argv...)
	if err != nil {
		return err
	}
	cmd.Dir, cmd.Env, cmd.Stdin = job.Dir, c.env(job.Dir, xdg), bytes.NewReader(job.Prompt)
	stderr := &head{max: 64 << 10}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	var tree *proctree.Tree
	if err == nil { // claude and all it starts: a process group, a job on Windows
		tree, err = proctree.Start(cmd, proctree.Options{Group: true, Grace: waitDelay})
	}
	if err != nil {
		return fmt.Errorf("start claude: %w", err)
	}
	defer tree.Close() // anything claude left running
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
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("claude did not finish within %v: %w", timeout, context.DeadlineExceeded)
	case perr != nil:
		return perr
	case werr != nil:
		return fmt.Errorf("claude: %w: %.300q", werr, bytes.TrimSpace(stderr.b))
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

// streamLine holds the stream-json fields rapt reads from the init,
// assistant and result events.
type streamLine struct {
	Type       string             `json:"type"`
	Subtype    string             `json:"subtype"`
	Model      string             `json:"model"`
	Cwd        string             `json:"cwd"`
	Tools      *[]string          `json:"tools"`       // nil if missing, so a format change fails closed
	MCPServers *[]json.RawMessage `json:"mcp_servers"` // likewise
	AddDirs    []string           `json:"additional_directories"`
	Permission string             `json:"permissionMode"`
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
		if err := checkInit(runtime.GOOS, s, dir); err != nil {
			return nil, err
		}
		return []Event{{Kind: Init, Model: s.Model, Tools: *s.Tools, Flags: flags}}, nil
	case "assistant":
		var evs []Event
		for _, b := range s.Message.Content {
			switch b.Type {
			case "text":
				evs = append(evs, Event{Kind: Text, Text: b.Text})
			case "tool_use":
				str := func(k string) string { v, _ := b.Input[k].(string); return v }
				p := cmp.Or(str("file_path"), str("path"))
				if SamePath(runtime.GOOS, p, dir) {
					p = "."
				}
				evs = append(evs, Event{Kind: Tool, Tool: b.Name, Path: TrimDir(runtime.GOOS, dir, p), Pattern: str("pattern"), Glob: str("glob")})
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

// checkInit checks claude's init event against the lock-down: the tools
// and MCP servers it reports must be there, Read among the tools and none
// beyond readOnlyTools, no MCP server, permission mode dontAsk, the
// snapshot as the working directory (as goos compares paths) and no other
// directory. A missing or renamed field fails, so a format change cannot
// slip past.
func checkInit(goos string, s streamLine, dir string) error {
	switch {
	case s.Tools == nil || s.MCPServers == nil:
		return errors.New("claude's init event lacks its tools or MCP servers, so the lock-down cannot be checked")
	case !slices.Contains(*s.Tools, "Read"):
		return errors.New("claude started without the Read tool, so its tool list is not the one rapt checks")
	case len(*s.MCPServers) > 0:
		return errors.New("claude started with MCP servers; refusing")
	case s.Permission != "dontAsk":
		return fmt.Errorf("claude started in permission mode %.20q, not dontAsk; refusing", s.Permission)
	case !SamePath(goos, s.Cwd, dir):
		return fmt.Errorf("claude started in %.200q, not in the snapshot", s.Cwd)
	case len(s.AddDirs) > 0:
		return errors.New("claude started with additional directories; a responder may read the snapshot only")
	}
	for _, t := range *s.Tools {
		if !slices.Contains(readOnlyTools, t) {
			return fmt.Errorf("claude started with the tool %.40q; a responder may only read", t)
		}
	}
	return nil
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

// SamePath reports whether a and b are the same path as goos compares
// paths: byte for byte on Linux and macOS; on Windows with \ and / the
// same and case ignored, as NTFS ignores it. Claude Code's paths on Windows
// are unverified, so both separators are taken.
func SamePath(goos, a, b string) bool {
	if goos != "windows" {
		return a == b
	}
	return strings.EqualFold(strings.ReplaceAll(a, `\`, "/"), strings.ReplaceAll(b, `\`, "/"))
}

// TrimDir is strings.TrimPrefix(p, dir+"/") with the prefix compared by
// SamePath: p without dir and the separator after it, if it starts with
// them.
func TrimDir(goos, dir, p string) string {
	if n := len(dir) + 1; len(p) >= n && SamePath(goos, p[:n], dir+"/") {
		return p[n:]
	}
	return p
}

// head keeps the first max bytes written to it and drops the rest.
type head struct {
	b   []byte
	max int
}

func (h *head) Write(p []byte) (int, error) {
	h.b = append(h.b, p[:min(len(p), max(h.max-len(h.b), 0))]...)
	return len(p), nil
}
