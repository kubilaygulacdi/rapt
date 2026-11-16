package cli

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// shim makes 'claude' typed in a rapt ui pane run with rapt's MCP server and
// rules (--mcp-config, --settings), for that process only. It is a directory
// of this workspace's own, first on its panes' PATH.
//
//   - rapt creates it at start, 0700, in <data>/shim, which must be a
//     private directory of the person's, not a symlink. The workspace holds
//     a flock on its .lock until it exits and removes it; the next start
//     removes one whose lock is free (a crash), and never one in use, by
//     any host or PID namespace sharing the directory.
//   - Only the person (and root) can write it. Claude's deny rules keep
//     its file tools out of rapt's data directory; its Bash commands only
//     while the sandbox runs.
//   - Its claude is a /bin/sh script that execs the real claude with rapt's
//     flags first and the person's args after. The real one is found once,
//     at start (realClaude); rapt ui leaves it out where the agent could
//     replace it.
//   - A shell's startup files often put another directory first again
//     (export PATH="$HOME/.local/bin:$PATH", where claude installs itself).
//     So bash, zsh and fish start through the shim's own startup code,
//     which runs the person's files unchanged, then puts the shim first
//     again. Another shell keeps whatever order its startup files leave.
//
// When another claude still comes first (an alias, exec bash, a PATH hook),
// typing claude runs that one, without rapt's tools and rules, as in any
// terminal; rapt ui then marks the pane (noRules).
type shim struct {
	dir string
	// token is this workspace's RAPT_SHIM, which only its claude script
	// exports, right before exec: rapt ui tells a claude started through
	// the shim by it (bareClaude). Never in a pane's own environment.
	token string
	lock  *os.File // flocked while the workspace runs
}

// shimMark starts every shim script; realClaude skips files that start so.
const shimMark = "#!/bin/sh\n# rapt shim: "

// newShim writes this workspace's shim under data, which uid must own, for
// the claude at real ("": none) with flags.
func newShim(data string, uid int, real string, flags []string) (*shim, error) {
	base := filepath.Join(data, "shim")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, fmt.Errorf("create the shim directory: %w", err)
	}
	if err := safefs.CheckDir(data, uid, 0o022, true); err != nil {
		return nil, fmt.Errorf("check rapt's data directory: %w", err)
	}
	if err := safefs.CheckDir(base, uid, 0o077, false); err != nil {
		return nil, fmt.Errorf("check the shim directory: %w", err)
	}
	sweep(base, uid)
	dir, err := os.MkdirTemp(base, "")
	if err != nil {
		return nil, fmt.Errorf("create the shim directory: %w", err)
	}
	s := &shim{dir: dir, token: rand.Text()}
	q := shQuote(dir)
	files := map[string]string{
		// Locked before it is named .lock, so sweep never sees it free.
		".lock.new": "",
		"bashrc": "# rapt: your ~/.bashrc, then rapt's shim first on PATH again.\n" +
			"if [ -f ~/.bashrc ]; then . ~/.bashrc; fi\nPATH=" + q + ":$PATH\n",
		// zsh reads .zshenv from $ZDOTDIR: this one gives zsh the person's
		// ZDOTDIR back, so zsh runs their own files from there on, and puts
		// the shim first before the first prompt, once.
		"zsh/.zshenv": "# rapt: your .zshenv and ZDOTDIR, then rapt's shim first on PATH at the first prompt.\n" +
			"if [[ -n $RAPT_ZDOTDIR ]]; then ZDOTDIR=$RAPT_ZDOTDIR; else unset ZDOTDIR; fi\nunset RAPT_ZDOTDIR\n" +
			"[[ -f \"${ZDOTDIR:-$HOME}/.zshenv\" ]] && source \"${ZDOTDIR:-$HOME}/.zshenv\"\n" +
			"_rapt_shim() { path=(" + q + " $path); precmd_functions=(${precmd_functions:#_rapt_shim}); }\n" +
			"precmd_functions+=(_rapt_shim)\n",
	}
	if real != "" {
		args := []string{shQuote(real)}
		for _, f := range flags {
			args = append(args, shQuote(f))
		}
		files["claude"] = shimMark + "claude with rapt's MCP server and rules, in rapt ui's panes only.\n" +
			"export RAPT_SHIM=" + shQuote(s.token) + "\nexec " + strings.Join(args, " ") + ` "$@"` + "\n"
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
	if s.lock, err = os.Open(filepath.Join(dir, ".lock.new")); err == nil {
		if err = safefs.Lock(s.lock, syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			err = os.Rename(filepath.Join(dir, ".lock.new"), filepath.Join(dir, ".lock"))
		}
	}
	if err != nil {
		s.remove()
		return nil, fmt.Errorf("lock the shim: %w", err)
	}
	return s, nil
}

// unlockedFor is how old a shim without a .lock must be for sweep to remove
// it: one left by a crash before its lock existed, or an older rapt's.
const unlockedFor = 24 * time.Hour

// sweep removes the shims in base that uid owns and no workspace holds
// locked: those of a workspace that crashed. One without a .lock goes once
// it is unlockedFor old.
func sweep(base string, uid int) {
	ents, _ := os.ReadDir(base)
	for _, e := range ents {
		p := filepath.Join(base, e.Name())
		st, err := os.Lstat(p)
		if err != nil || !st.IsDir() || !safefs.OwnedBy(st, uid) {
			continue
		}
		f, err := os.OpenFile(filepath.Join(p, ".lock"), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if errors.Is(err, fs.ErrNotExist) && time.Since(st.ModTime()) > unlockedFor {
			_ = os.RemoveAll(p)
		}
		if err != nil {
			continue
		}
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			_ = os.RemoveAll(p)
		}
		f.Close()
	}
}

// realClaude is the first claude on path that is not a rapt shim.
func realClaude(path string) string {
	return onPath(path, "claude", func(p string) bool {
		f, err := os.Open(p)
		if err != nil {
			return true
		}
		defer f.Close()
		head := make([]byte, len(shimMark))
		_, _ = io.ReadFull(f, head)
		return string(head) == shimMark
	})
}

// onPath is the first executable file name in path's absolute directories
// that skip does not refuse; "" if there is none.
func onPath(path, name string, skip func(string) bool) string {
	for _, d := range filepath.SplitList(path) {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && filepath.IsAbs(d) && st.Mode().IsRegular() && st.Mode()&0o111 != 0 && !skip(p) {
			return p
		}
	}
	return ""
}

// start is what a pane runs and its environment: args, else the shell at
// sh; bash, zsh and fish, also as a lone args[0], start through the shim's
// startup code. environ gets the shim first on PATH and, for that zsh,
// ZDOTDIR at the shim's.
func (s *shim) start(args []string, sh string, environ []string) (argv, env []string) {
	if len(args) == 1 { // any other lone command runs as it is
		args, sh = nil, args[0]
	}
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

// remove deletes the shim, then lets go of its lock.
// claude is the shim's claude script; "" if it has none.
func (s *shim) claude() string {
	p := filepath.Join(s.dir, "claude")
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

func (s *shim) remove() {
	_ = os.RemoveAll(s.dir)
	if s.lock != nil {
		s.lock.Close()
	}
}

// shQuote quotes s for sh: in single quotes, each quote in s closed,
// escaped and reopened.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// fishQuote quotes s for fish: in single quotes, \ and ' escaped.
func fishQuote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}
