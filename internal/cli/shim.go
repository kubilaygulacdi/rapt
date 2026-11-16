package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// shim makes 'claude' typed in a rapt ui pane run with rapt's MCP server and
// rules (--mcp-config, --settings), for that process only. It is a directory
// of this workspace's own, first on its panes' PATH.
//
//   - rapt creates it at start, 0700, as <data>/shim/<pid>.<random>, and
//     removes it when the workspace exits. One left by a crash is used by
//     nothing; the next start removes it once its rapt process is gone.
//   - Only the person (and root) can write it. Claude's deny rules and
//     sandbox keep the agent out of rapt's data directory.
//   - Its claude is a /bin/sh script that execs the real claude with rapt's
//     flags first and the person's args after. The real one is found once,
//     at start: the first claude, by absolute path, on the PATH rapt was
//     started with that is not itself a rapt shim (so rapt run in a rapt
//     pane doesn't chain them). With none, the shim has no claude.
//   - A shell's startup files often put another directory first again
//     (export PATH="$HOME/.local/bin:$PATH", where claude installs itself).
//     So bash, zsh and fish start through a file of the shim's that runs
//     the person's own, unchanged, then puts the shim first again. Another
//     shell keeps whatever order its startup files leave.
//
// When another claude still comes first, typing claude runs that one,
// without rapt's tools and rules, as in any terminal.
type shim struct{ dir string }

// shimMark starts every shim script; realClaude skips files that start so.
const shimMark = "#!/bin/sh\n# rapt shim: "

// newShim writes this workspace's shim under data for the claude on path,
// with flags.
func newShim(data, path string, flags []string) (*shim, error) {
	base := filepath.Join(data, "shim")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, fmt.Errorf("create the shim directory: %w", err)
	}
	sweep(base)
	dir, err := os.MkdirTemp(base, strconv.Itoa(os.Getpid())+".")
	if err != nil {
		return nil, fmt.Errorf("create the shim directory: %w", err)
	}
	s := &shim{dir}
	q := shQuote(dir)
	files := map[string]string{
		"bashrc": "# rapt: your ~/.bashrc, then rapt's shim first on PATH again.\n" +
			"if [ -f ~/.bashrc ]; then . ~/.bashrc; fi\nPATH=" + q + ":$PATH\n",
		// zsh reads .zshenv, then .zshrc, from $ZDOTDIR, else $HOME:
		// each runs the person's own with their ZDOTDIR.
		"zsh/.zshenv": "# rapt: your .zshenv; ZDOTDIR leads back here for .zshrc.\n" +
			"ZDOTDIR=${RAPT_ZDOTDIR:-$HOME}\n[[ -f \"$ZDOTDIR/.zshenv\" ]] && source \"$ZDOTDIR/.zshenv\"\n" +
			"RAPT_ZDOTDIR=$ZDOTDIR\nZDOTDIR=" + shQuote(filepath.Join(dir, "zsh")) + "\n",
		"zsh/.zshrc": "# rapt: your .zshrc, then rapt's shim first on PATH again.\n" +
			"ZDOTDIR=$RAPT_ZDOTDIR\nunset RAPT_ZDOTDIR\n[[ -f \"$ZDOTDIR/.zshrc\" ]] && source \"$ZDOTDIR/.zshrc\"\npath=(" + q + " $path)\n",
	}
	if real := realClaude(path); real != "" {
		args := []string{shQuote(real)}
		for _, f := range flags {
			args = append(args, shQuote(f))
		}
		files["claude"] = shimMark + "claude with rapt's MCP server and rules, in rapt ui's panes only.\nexec " +
			strings.Join(args, " ") + ` "$@"` + "\n"
	}
	for name, text := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			s.remove()
			return nil, fmt.Errorf("write the shim: %w", err)
		}
		if err := os.WriteFile(p, []byte(text), 0o700); err != nil {
			s.remove()
			return nil, fmt.Errorf("write the shim: %w", err)
		}
	}
	return s, nil
}

// sweep removes the shims whose rapt process is gone.
func sweep(base string) {
	ents, _ := os.ReadDir(base)
	for _, e := range ents {
		pid, _, _ := strings.Cut(e.Name(), ".")
		if n, err := strconv.Atoi(pid); err == nil && n > 0 && errors.Is(syscall.Kill(n, 0), syscall.ESRCH) {
			_ = os.RemoveAll(filepath.Join(base, e.Name()))
		}
	}
}

// realClaude is the first executable claude in path's absolute directories
// that is not a rapt shim; "" if there is none.
func realClaude(path string) string {
	for _, d := range filepath.SplitList(path) {
		p := filepath.Join(d, "claude")
		if st, err := os.Stat(p); err != nil || !filepath.IsAbs(d) || !st.Mode().IsRegular() || st.Mode()&0o111 == 0 {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		head := make([]byte, len(shimMark))
		_, _ = io.ReadFull(f, head)
		f.Close()
		if string(head) != shimMark {
			return p
		}
	}
	return ""
}

// start is what a pane runs and its environment: args, else the shell at
// sh, bash, zsh and fish through the shim's startup files; and environ with
// the shim first on PATH and, for that zsh, ZDOTDIR at the shim's.
func (s *shim) start(args []string, sh string, environ []string) (argv, env []string) {
	argv, env = args, slices.Clone(environ)
	set := func(k, v string) { env = append(env, k+"="+v) } // the last one wins
	get := func(k string) (v string) {
		for _, kv := range environ {
			if after, ok := strings.CutPrefix(kv, k+"="); ok {
				v = after
			}
		}
		return v
	}
	if len(args) == 0 {
		argv = []string{sh}
		switch filepath.Base(sh) {
		case "bash":
			argv = append(argv, "--rcfile", filepath.Join(s.dir, "bashrc"))
		case "zsh":
			set("RAPT_ZDOTDIR", get("ZDOTDIR"))
			set("ZDOTDIR", filepath.Join(s.dir, "zsh"))
		case "fish":
			argv = append(argv, "--init-command", "set -gx PATH "+fishQuote(s.dir)+" $PATH")
		}
	}
	path := s.dir // an empty PATH entry would be the current directory
	if old := get("PATH"); old != "" {
		path += string(filepath.ListSeparator) + old
	}
	set("PATH", path)
	return argv, env
}

func (s *shim) remove() { _ = os.RemoveAll(s.dir) }

// shQuote quotes s for sh: in single quotes, each quote in s closed,
// escaped and reopened.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// fishQuote quotes s for fish: in single quotes, \ and ' escaped.
func fishQuote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}
