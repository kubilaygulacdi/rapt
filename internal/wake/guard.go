package wake

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// Guard is the research subagent's PreToolUse check ('rapt wake --guard').
// It reads Claude Code's hook input from in and allows a Read, Grep or Glob
// only inside root, the session's project directory, and outside rapt's own
// directories (rapt), each path taken against the call's cwd and with its
// symlinks resolved. A glob or pattern may not leave the directory it
// searches. Any other tool, and input it can't read, it refuses. The error
// is what the subagent is told.
func Guard(in io.Reader, root string, rapt []string) error {
	var h struct {
		Tool  string `json:"tool_name"`
		Cwd   string `json:"cwd"`
		Input struct {
			FilePath string `json:"file_path"`
			Path     string `json:"path"`
			Pattern  string `json:"pattern"`
			Glob     string `json:"glob"`
		} `json:"tool_input"`
	}
	if err := json.NewDecoder(io.LimitReader(in, 1<<20)).Decode(&h); err != nil {
		return fmt.Errorf("rapt: the research agent's tool call could not be checked, so it is refused: %w", err)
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
	if leaves(pattern) {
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
	if !inside(p, resolve(root)) {
		return fmt.Errorf("rapt: the research agent reads only inside the project %s: %.200q is outside it", root, path)
	}
	if slices.ContainsFunc(rapt, func(d string) bool { return d != "" && inside(p, resolve(d)) }) {
		return fmt.Errorf("rapt: the research agent never reads rapt's own files: %.200q is refused", path)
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

// inside reports whether p is dir or below it, both absolute and clean; on
// Windows and macOS, whose file systems ignore case, in any case.
func inside(p, dir string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		p, dir = strings.ToLower(p), strings.ToLower(dir)
	}
	rel, err := filepath.Rel(dir, p)
	return err == nil && !filepath.IsAbs(rel) && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
