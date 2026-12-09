package wake

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode"
)

// Tools are rapt's MCP tools that read an incoming request or thread and
// save a draft answer: only Agent may call them, so a teammate's text
// reaches no session with more than read-only tools.
var Tools = []string{"mcp__rapt__rapt_request", "mcp__rapt__rapt_draft_answer", readThread}

// readThread reads a thread asked of the project: the main session starts
// Agent to read it, and gets only its hand-back.
const readThread = "mcp__rapt__rapt_read_incoming"

// Guard is the PreToolUse check of a pane's Claude session ('rapt wake
// --guard'). It reads Claude Code's hook input from in. It allows Tools
// only inside Agent. It allows a Read, Grep or Glob only inside root, the
// session's project directory, outside rapt's own directories (rapt) and
// outside what denied gives a reason for (the paths the responder's
// snapshot leaves out), each path taken against the call's cwd and with its symlinks
// resolved. A glob or pattern may not leave the directory it searches nor
// hold a .. anywhere, and Grep shows lines only of one file it may read.
// A Grep of a directory, which reads every file below it (its counts and
// the files it names tell what they hold), needs denied to allow each one
// its glob keeps: denied gets the directory and searched (Searched), else
// a path and nil. Any other tool, and input it can't read, it refuses. The
// error is what the agent is told.
func Guard(in io.Reader, root string, rapt []string, denied func(path string, searched func(rel string) bool) (why string)) error {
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
		if h.Agent != Agent && h.Tool == readThread {
			return fmt.Errorf("rapt: only the %s subagent reads a thread asked of your project: start it with the thread id and ask it to read the thread and tell you what was asked and what your side answered", Agent)
		}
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
	// Before any file system call: on Windows, looking up a UNC or device
	// path, even only for its symlinks, can connect to another host and
	// send it the person's credentials.
	if far(runtime.GOOS, root, path) {
		return fmt.Errorf("rapt: the research agent reads only inside the project %s: %.200q is on another drive or host", root, path)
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
	if why := denied(p, nil); why != "" {
		return fmt.Errorf("rapt: the research agent may not read %.200q: %s", path, why)
	}
	st, err := os.Stat(p)
	if h.Tool == "Grep" && t.Mode == "content" && (err != nil || !st.Mode().IsRegular()) {
		return errors.New("rapt: Grep shows lines only within one file for the research agent: use output_mode files_with_matches, then Read the files")
	}
	if h.Tool == "Grep" && err == nil && st.IsDir() {
		if why := denied(p, Searched(t.Glob)); why != "" {
			return fmt.Errorf("rapt: the research agent may Grep a directory only when it may read every file Grep reads there, and %.200q %s: "+
				"Grep a directory below it, or one file, or narrow it with glob (as *.go)", path, why)
		}
	}
	return nil
}

// Searched is which files below the directory it searches a Grep with
// glob reads, by their slash-separated path relative to that directory:
// all of them, unless glob keeps fewer for sure. As Claude Code passes it
// to ripgrep, glob is globs split at white space and at commas outside
// braces; one that starts with ! drops files, which this ignores (it only
// reads fewer). The rest keep a file when one matches its name or a
// directory's on the way, in any case. Only globs of a name, of letters,
// digits and . _ - * ? with one level of braces, are read so; any other
// keeps every file.
func Searched(glob string) func(rel string) bool {
	all := func(string) bool { return true }
	var keep []string
	for _, tok := range strings.Fields(glob) {
		var parts []string
		depth, start := 0, 0
		for i, c := range tok {
			switch {
			case c == '{':
				depth++
			case c == '}':
				depth = max(0, depth-1)
			case c == ',' && depth == 0:
				parts, start = append(parts, tok[start:i]), i+1
			}
		}
		for _, g := range append(parts, tok[start:]) {
			if g == "" || strings.HasPrefix(g, "!") {
				continue
			}
			alts, ok := braces(g)
			if !ok {
				return all
			}
			keep = append(keep, alts...)
		}
	}
	if len(keep) == 0 {
		return all
	}
	return func(rel string) bool {
		for _, n := range strings.Split(strings.ToLower(rel), "/") {
			for _, g := range keep {
				if ok, _ := path.Match(g, n); ok {
					return true
				}
			}
		}
		return false
	}
}

// braces is the names glob g stands for, lower case: one level of braces
// expanded. ok is false for anything but a glob of a name of letters,
// digits and . _ - * ?.
func braces(g string) (alts []string, ok bool) {
	pre, rest, has := strings.Cut(g, "{")
	in, post, closed := strings.Cut(rest, "}")
	if has && (!closed || strings.ContainsAny(post, "{}")) {
		return nil, false
	}
	alts = []string{pre}
	if has {
		alts = nil
		for a := range strings.SplitSeq(in, ",") {
			alts = append(alts, pre+a+post)
		}
	}
	for i, a := range alts {
		if a == "" || strings.ContainsFunc(a, func(r rune) bool {
			return !(unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-*?", r))
		}) {
			return nil, false
		}
		alts[i] = strings.ToLower(a)
	}
	return alts, true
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

// far reports whether p is on another volume than root on goos windows: a
// drive, a UNC share (\\host\share) or a device path (\\?\, \\.\, \??\)
// other than root's own, told by the names alone, in any case.
func far(goos, root, p string) bool {
	return goos == "windows" && !strings.EqualFold(volume(root), volume(p))
}

// volume is the Windows volume p starts with, by its names alone and with
// \ between them: C:, \\host\share, \\?\C: or \\?\UNC\host\share; "" for
// none.
func volume(p string) string {
	sep := func(r rune) bool { return r == '/' || r == '\\' }
	switch {
	case len(p) >= 2 && p[1] == ':':
		return p[:2]
	case len(p) < 2 || !sep(rune(p[0])) || !sep(rune(p[1])) && !strings.HasPrefix(p[1:], "??"):
		return ""
	}
	names := strings.FieldsFunc(p, sep)
	n := 2 // \\host\share, \\?\C:
	if len(names) > 1 && slices.Contains([]string{"?", ".", "??"}, names[0]) && strings.EqualFold(names[1], "UNC") {
		n = 4 // \\?\UNC\host\share
	}
	return `\\` + strings.Join(names[:min(n, len(names))], `\`)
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
