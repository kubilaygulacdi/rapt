package wake

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// Tools are rapt's MCP tools that read an incoming request and save a draft
// answer: only Agent may call them, so a teammate's text reaches no
// session with more than read-only tools.
var Tools = []string{"mcp__rapt__rapt_request", "mcp__rapt__rapt_draft_answer"}

// Guard is the PreToolUse check of a pane's Claude session ('rapt wake
// --guard'). It reads Claude Code's hook input from in. It allows Tools
// only inside Agent. It allows a Read, Grep or Glob only inside root, the
// session's project directory, outside rapt's own directories (rapt) and
// outside what denied gives a reason for (the paths the responder's
// snapshot leaves out), each path taken against the call's cwd and with its symlinks
// resolved. A glob or pattern may not leave the directory it searches nor
// hold a .. anywhere, and Grep shows lines only of one file it may read.
// Any other tool, and input it can't read, it refuses. The error is what
// the agent is told.
func Guard(in io.Reader, root string, rapt []string, denied func(path string) (why string)) error {
	var h struct {
		Tool  string `json:"tool_name"`
		Agent string `json:"agent_type"`
		Cwd   string `json:"cwd"`
		Input struct {
			FilePath string `json:"file_path"`
			Path     string `json:"path"`
			Pattern  string `json:"pattern"`
			Glob     string `json:"glob"`
			Mode     string `json:"output_mode"`
		} `json:"tool_input"`
	}
	if err := json.NewDecoder(io.LimitReader(in, 1<<20)).Decode(&h); err != nil {
		return fmt.Errorf("rapt: the tool call could not be checked, so it is refused: %w", err)
	}
	if slices.Contains(Tools, h.Tool) {
		if h.Agent != Agent {
			return fmt.Errorf("rapt: only the %s subagent reads incoming requests and drafts their answers: start it and give it only the thread id", Agent)
		}
		return nil
	}
	if !filepath.IsAbs(root) {
		return errors.New("rapt: the session has no project directory to keep the research agent in, so its tool calls are refused")
	}
	base := h.Cwd
	if !filepath.IsAbs(base) {
		base = root
	}
	t := h.Input
	var path, pattern string
	switch h.Tool {
	case "Read":
		if path = t.FilePath; path == "" {
			return errors.New("rapt: Read without a file_path is refused for the research agent")
		}
	case "Grep":
		path, pattern = cmp.Or(t.Path, base), t.Glob
	case "Glob":
		path, pattern = cmp.Or(t.Path, base), t.Pattern
	default:
		return fmt.Errorf("rapt: the research agent may use only Read, Grep and Glob, not %.60q", h.Tool)
	}
	// A pattern with .. anywhere is refused: inside braces, {..,x}/secret,
	// it is no path segment dotdot sees, yet a glob that expands braces
	// reaches the parent directory.
	if leaves(pattern) || strings.Contains(pattern, "..") {
		return fmt.Errorf("rapt: the research agent searches only inside its directory: the pattern %.200q is refused", pattern)
	}
	// A .. after a symlink leaves where the name seems to stay; on Windows
	// C:x and \x start at a drive's own directory, not at base.
	if dotdot(path) || strings.HasPrefix(path, "~") || !filepath.IsAbs(path) && leaves(path) {
		return fmt.Errorf("rapt: %.200q is refused for the research agent: use a path inside the project", path)
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	p := resolve(filepath.Clean(path))
	rel, ok := Rel(runtime.GOOS, resolve(root), p)
	if !ok {
		return fmt.Errorf("rapt: the research agent reads only inside the project %s: %.200q is outside it", root, path)
	}
	if gitDir(runtime.GOOS, rel) || gitDir(runtime.GOOS, pattern) {
		return fmt.Errorf("rapt: the research agent never reads git's own files: %.200q is refused", path)
	}
	if slices.ContainsFunc(rapt, func(d string) bool { return d != "" && inside(p, resolve(d)) }) {
		return fmt.Errorf("rapt: the research agent never reads rapt's own files: %.200q is refused", path)
	}
	if why := denied(p); why != "" {
		return fmt.Errorf("rapt: the research agent may not read %.200q: %s", path, why)
	}
	if st, err := os.Stat(p); h.Tool == "Grep" && t.Mode == "content" && (err != nil || !st.Mode().IsRegular()) {
		return errors.New("rapt: Grep shows lines only within one file for the research agent: use output_mode files_with_matches, then Read the files")
	}
	return nil
}

// leaves reports whether a pattern could name something outside the
// directory it searches: absolute, from a drive or home, or with a .. in
// it.
func leaves(p string) bool {
	return filepath.IsAbs(p) || filepath.VolumeName(p) != "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) || strings.HasPrefix(p, "~") || dotdot(p)
}

// dotdot reports whether p has a .. between its slashes or backslashes.
func dotdot(p string) bool {
	return slices.Contains(strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }), "..")
}

// resolve is p with its symlinks resolved, up to its longest part that
// exists; p if none of it resolves.
func resolve(p string) string {
	for d, rest := p, ""; ; d, rest = filepath.Dir(d), filepath.Join(filepath.Base(d), rest) {
		if r, err := filepath.EvalSymlinks(d); err == nil {
			return filepath.Join(r, rest)
		}
		if d == filepath.Dir(d) {
			return p
		}
	}
}

// inside reports whether p is dir or below it, as Rel tells.
func inside(p, dir string) bool {
	_, ok := Rel(runtime.GOOS, dir, p)
	return ok
}

// Rel is p relative to dir, both absolute and clean, "." for dir itself,
// with / between names, and ok false if p is not dir or below it. On goos
// windows and darwin, whose file systems ignore case, names compare in any
// case (strings.EqualFold), and rel keeps p's.
func Rel(goos, dir, p string) (rel string, ok bool) {
	same := func(a, b string) bool { return a == b }
	if goos == "windows" || goos == "darwin" {
		same = strings.EqualFold
	}
	split := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return r == filepath.Separator })
	}
	ds, ps := split(dir), split(p)
	if len(ps) < len(ds) || !slices.EqualFunc(ds, ps[:len(ds)], same) {
		return "", false
	}
	if len(ps) == len(ds) {
		return ".", true
	}
	return strings.Join(ps[len(ds):], "/"), true
}

// gitDir reports whether p, a path or pattern, has a .git name in it (in
// any case on goos windows and darwin): git's own files, which no snapshot
// holds and which can hold remote URLs and tokens.
func gitDir(goos, p string) bool {
	for _, n := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if n == ".git" || (goos == "windows" || goos == "darwin") && strings.EqualFold(n, ".git") {
			return true
		}
	}
	return false
}
