package cli

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/envvar"
	"github.com/kubilaygulacdi/rapt/internal/integration"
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
//     flags first and the person's args after. PowerShell and cmd can't run
//     that, so on Windows it is rapt's own binary as claude.exe (a hard
//     link, else a copy), which runs as the shim (Shim) and starts the real
//     claude named in shimConf beside it the same way. The real one is
//     found once, at start (realClaude); rapt ui leaves it out where the
//     agent could replace it.
//   - A shell's startup files often put another directory first again
//     (export PATH="$HOME/.local/bin:$PATH", where claude installs itself).
//     So bash, zsh and fish, and on Windows Git Bash, PowerShell and cmd,
//     start through the shim's own startup code, which runs the person's
//     files unchanged, then puts the shim first again. Another shell keeps
//     whatever order its startup files leave.
//
// When another claude still comes first (an alias, exec bash, a PATH hook),
// typing claude runs that one, without rapt's tools and rules, as in any
// terminal; rapt ui then marks the pane (noRules).
type shim struct {
	dir  string
	goos string // whose shells, PATH and claude: runtime.GOOS but in tests
	// token is this workspace's RAPT_SHIM, which only its claude script
	// exports, right before exec: rapt ui tells a claude started through
	// the shim by it (bareClaude); on Windows, which can't read it, by the
	// shim's claude.exe as its parent. Never set in a pane's own
	// environment. It names the shim's directory, where 'rapt wake' finds
	// the pane's queue from it (wake.Dir).
	token string
	lock  *os.File // flocked while the workspace runs
	mu    sync.Mutex
	gone  bool // removed: finish writes nothing more
}

// shimMark starts every shim script; realClaude skips files that start so.
const shimMark = "#!/bin/sh\n# rapt shim: "

// shimConf, beside a Windows shim's claude.exe, holds what its script would
// (shimRun); realClaude skips a claude beside one.
const shimConf = "rapt-shim.json"

// shimRun is what a Windows shim's claude.exe runs: the real claude, with
// rapt's flags before the person's arguments and RAPT_SHIM set to token.
type shimRun struct {
	Claude string   `json:"claude"`
	Flags  []string `json:"flags"`
	Token  string   `json:"token"`
}

// newShim writes this workspace's shim for goos under data, which uid must
// own, for the claude at real ("": none) with flags. exe is rapt's binary,
// the shim's claude.exe on Windows. On Linux and macOS flags nil means
// they are not known yet: its claude then waits (waitClaude) until finish
// writes the one with them.
func newShim(goos, data string, uid int, exe, real string, flags []string) (*shim, error) {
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
	s := &shim{goos: goos, token: rand.Text()}
	s.dir = filepath.Join(base, s.token)
	if err := os.Mkdir(s.dir, 0o700); err != nil {
		return nil, fmt.Errorf("create the shim directory: %w", err)
	}
	dir := s.dir
	q := shQuote(dir)
	first := "PATH=" + q + ":$PATH\n"
	if goos == "windows" { // Git Bash's PATH holds /c/… names
		first = "if _rapt=$(cygpath -u " + q + ") && [ -n \"$_rapt\" ]; then PATH=$_rapt:$PATH; fi; unset _rapt\n"
	}
	files := map[string]string{
		// Locked before it is named .lock, so sweep never sees it free.
		".lock.new": "",
		"bashrc": "# rapt: your ~/.bashrc, then rapt's shim first on PATH again.\n" +
			"if [ -f ~/.bashrc ]; then . ~/.bashrc; fi\n" + first,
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
		files[shimClaude] = real + "\n"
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
	if real != "" {
		write := func() error { return writeClaude(goos, dir, exe, real, s.token, flags) }
		if flags == nil && goos != "windows" {
			write = func() error { return writeScript(filepath.Join(dir, "claude"), waitClaude(dir)) }
		}
		if err := write(); err != nil {
			s.remove()
			return nil, err
		}
	}
	var err error
	if s.lock, err = openLock(filepath.Join(dir, ".lock.new")); err == nil {
		if err = safefs.Lock(s.lock, safefs.LockEx|safefs.LockNB); err == nil {
			err = os.Rename(filepath.Join(dir, ".lock.new"), filepath.Join(dir, ".lock"))
		}
	}
	if err != nil {
		s.remove()
		return nil, fmt.Errorf("lock the shim: %w", err)
	}
	return s, nil
}

// writeClaude writes, in dir, a claude that runs real with flags before
// the person's arguments and RAPT_SHIM set to token: a /bin/sh script
// (shimMark), on Windows exe, rapt's binary, as claude.exe beside the
// shimConf that names real.
func writeClaude(goos, dir, exe, real, token string, flags []string) error {
	if goos == "windows" {
		b, _ := json.Marshal(shimRun{real, flags, token})
		if err := os.WriteFile(filepath.Join(dir, shimConf), b, 0o700); err != nil {
			return fmt.Errorf("write the shim: %w", err)
		}
		if err := linkOrCopy(exe, filepath.Join(dir, "claude.exe")); err != nil {
			return fmt.Errorf("write the shim's claude.exe: %w", err)
		}
		return nil
	}
	args := []string{shQuote(real)}
	for _, f := range flags {
		args = append(args, shQuote(f))
	}
	text := shimMark + "claude with rapt's MCP server and rules, in rapt ui's panes only.\n" +
		"export RAPT_SHIM=" + shQuote(token) + "\n" + "exec " + strings.Join(args, " ") + ` "$@"` + "\n"
	return writeScript(filepath.Join(dir, "claude"), text)
}

// writeScript writes a script of the shim's (0700) whole, as a new file
// of its own in p's directory renamed over p: a shell running the one
// there reads on unchanged.
func writeScript(p, text string) error {
	f, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+"-*")
	if err != nil {
		return fmt.Errorf("write the shim: %w", err)
	}
	_, err = f.WriteString(text)
	err = errors.Join(err, f.Chmod(0o700), f.Close())
	if err == nil {
		err = os.Rename(f.Name(), p)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return fmt.Errorf("write the shim: %w", err)
	}
	return nil
}

// readyFile, in a shim's directory, says its claude has rapt's rules:
// finish wrote it, and what waits for it (waitClaude) goes on.
const readyFile = ".ready"

// waitClaude is the claude of a shim whose rules are not ready yet: it
// waits for them (readyFile) in dir, then runs the shim's claude, which
// finish has written by then. It gives up, running nothing, after about
// 60 s, or once the shim is gone. It runs only the shell's builtins and
// the system's sleep by its absolute path (sleepBin), never a command a
// project's directory on PATH could hold; without one (sleepBin "") it
// gives up at once.
func waitClaude(dir string) string {
	q, sleep := shQuote(dir), shQuote(sleepBin())
	return shimMark + "claude, once rapt's rules for it are ready.\n" +
		"n=0\n" +
		"while [ ! -e " + q + "/" + readyFile + " ]; do\n" +
		"\tif [ \"$n\" -ge 600 ] || [ ! -d " + q + " ]; then\n" +
		"\t\techo \"rapt: rapt's rules for Claude are not ready yet, so claude did not start: try claude again in a moment\" >&2\n" +
		"\t\texit 1\n" +
		"\tfi\n" +
		"\tn=$((n + 1))\n" +
		"\t" + sleep + " 0.1 2>/dev/null || { " + sleep + " 1 2>/dev/null || n=600; n=$((n + 9)); }\n" + // whole seconds only, or none
		"done\n" +
		"exec " + q + "/claude \"$@\"\n"
}

// sleepPaths are where the system's sleep may be, in order: absolute, so
// no PATH, a project's directory on it included, picks one.
var sleepPaths = []string{"/bin/sleep", "/usr/bin/sleep"}

// sleepBin is the system's sleep, the first of sleepPaths that is a
// regular executable file no group or other can write; "" if there is
// none (NixOS has neither): rapt ui then makes its rules before it draws
// (uiRules), and a claude that waits gives up at once.
func sleepBin() string {
	for _, p := range sleepPaths {
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 && st.Mode()&0o022 == 0 {
			return p
		}
	}
	return ""
}

// finish writes the shim's claude for real with flags in place of the one
// that waits (newShim with nil flags), then lets that one go on: no claude
// of the shim runs without flags. Once the shim is removed it writes
// nothing.
func (s *shim) finish(exe, real string, flags []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone {
		return errors.New("the workspace has stopped")
	}
	if err := writeClaude(s.goos, s.dir, exe, real, s.token, flags); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, readyFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("write the shim: %w", err)
	}
	return f.Close()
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
		f, err := os.OpenFile(filepath.Join(p, ".lock"), os.O_RDONLY|safefs.NoFollow, 0)
		if errors.Is(err, fs.ErrNotExist) && time.Since(st.ModTime()) > unlockedFor {
			_ = os.RemoveAll(p)
		}
		if err != nil {
			continue
		}
		free := safefs.Lock(f, safefs.LockEx|safefs.LockNB) == nil
		if runtime.GOOS == "windows" { // which can't remove an open file (W21)
			f.Close()
		}
		if free {
			_ = os.RemoveAll(p)
		}
		f.Close()
	}
}

// realClaude is the first claude on path, as goos finds it, that is not a
// rapt shim. On Windows a .cmd or .bat one is refused (integration.NoCmd):
// cmd.exe would re-parse rapt's flags.
func realClaude(goos, path, pathext string) (string, error) {
	p := onPath(goos, path, pathext, "claude", func(p string) bool {
		if goos == "windows" {
			_, err := os.Stat(filepath.Join(filepath.Dir(p), shimConf))
			return err == nil
		}
		f, err := os.Open(p)
		if err != nil {
			return true
		}
		defer f.Close()
		head := make([]byte, len(shimMark))
		_, _ = io.ReadFull(f, head)
		return string(head) == shimMark
	})
	if err := integration.CheckBin(goos, p); err != nil {
		return "", err
	}
	return p, nil
}

// onPath is the first file named name in path's absolute directories that
// goos can run and skip does not refuse; "" if there is none. On Unix it
// needs an exec bit. On Windows, which keeps none, a name without an
// extension takes each of pathext's (default .COM;.EXE;.BAT;.CMD).
func onPath(goos, path, pathext, name string, skip func(string) bool) string {
	names := []string{name}
	if goos == "windows" && filepath.Ext(name) == "" {
		names = nil
		for _, e := range strings.Split(cmp.Or(pathext, ".COM;.EXE;.BAT;.CMD"), ";") {
			if e != "" {
				names = append(names, name+strings.ToLower(e))
			}
		}
	}
	for _, d := range filepath.SplitList(path) {
		for _, n := range names {
			p := filepath.Join(d, n)
			if st, err := os.Stat(p); err == nil && filepath.IsAbs(d) && st.Mode().IsRegular() && (goos == "windows" || st.Mode()&0o111 != 0) && !skip(p) {
				return p
			}
		}
	}
	return ""
}

// paneShell is the shell a new pane runs: $SHELL, else /bin/sh. On Windows
// $SHELL if it names a file (Git Bash sets it), else pwsh, else Windows
// PowerShell, else %ComSpec% (cmd).
func paneShell(goos string, getenv func(string) string) string {
	sh := getenv("SHELL")
	if goos != "windows" {
		return cmp.Or(sh, "/bin/sh")
	}
	if st, err := os.Stat(sh); sh != "" && err == nil && st.Mode().IsRegular() {
		return sh
	}
	for _, n := range []string{"pwsh.exe", "powershell.exe"} {
		if p := onPath(goos, getenv("PATH"), "", n, func(string) bool { return false }); p != "" {
			return p
		}
	}
	return cmp.Or(getenv("ComSpec"), "cmd.exe")
}

// start is what a pane runs and its environment: args, else the shell at
// sh; bash, zsh and fish, on Windows bash, PowerShell and cmd, also as a
// lone args[0], start through the shim's startup code. environ gets the
// shim first on PATH and, for that zsh, ZDOTDIR at the shim's, each the
// one entry of its name (Path is PATH on Windows).
func (s *shim) start(args []string, sh string, environ []string) (argv, env []string) {
	if len(args) == 1 { // any other lone command runs as it is
		args, sh = nil, args[0]
	}
	names, sep := envvar.Of(s.goos), ":"
	if s.goos == "windows" {
		sep = ";"
	}
	argv, env = args, slices.Clone(environ)
	set := func(k, v string) { env = names.Set(env, k, v) }
	get := func(k string) string { return names.Get(environ, k) }
	if len(args) == 0 {
		argv = []string{sh}
		switch s.shell(sh) {
		case "bash":
			argv = append(argv, "--rcfile", filepath.ToSlash(filepath.Join(s.dir, "bashrc")))
		case "zsh":
			set("RAPT_ZDOTDIR", get("ZDOTDIR"))
			set("ZDOTDIR", filepath.Join(s.dir, "zsh"))
		case "fish":
			argv = append(argv, "--init-command", "set -gx PATH "+fishQuote(s.dir)+" $PATH")
		case "pwsh", "powershell": // -Command runs after the profile
			argv = append(argv, "-NoExit", "-Command", "$env:PATH = "+psQuote(s.dir+";")+" + $env:PATH")
		case "cmd": // /K runs after AutoRun
			// cmd re-parses the line: ^ escapes the rest of its special
			// characters, and a % can't be escaped there, so a shim dir
			// with one keeps only the PATH below. An & in %PATH% itself
			// would split the line, as in any 'set PATH=…;%PATH%'.
			if !strings.Contains(s.dir, "%") {
				argv = append(argv, "/K", "set PATH="+cmdSpecial.ReplaceAllString(s.dir, "^$0")+";%PATH%")
			}
		}
	}
	path := s.dir // an empty PATH entry would be the current directory
	if old := get("PATH"); old != "" {
		path += sep + old
	}
	set("PATH", path)
	return argv, env
}

// shell names the shell at sh whose startup the shim wraps: bash, zsh or
// fish; on Windows bash, pwsh, powershell or cmd, in any case, with or
// without .exe. "" for another.
func (s *shim) shell(sh string) string {
	name, shells := filepath.Base(sh), []string{"bash", "zsh", "fish"}
	if s.goos == "windows" {
		name = strings.TrimSuffix(strings.ToLower(sh[strings.LastIndexAny(sh, `\/`)+1:]), ".exe")
		shells = []string{"bash", "pwsh", "powershell", "cmd"}
	}
	if slices.Contains(shells, name) {
		return name
	}
	return ""
}

// claude is the shim's claude: its script, on Windows its claude.exe; ""
// if it has none.
func (s *shim) claude() string {
	if _, err := os.Stat(s.path()); err != nil {
		return ""
	}
	return s.path()
}

// path is where the shim's claude is, or would be if it has none: its
// launchers' (launchers) are named the same (isShim).
func (s *shim) path() string {
	if s.goos == "windows" {
		return filepath.Join(s.dir, "claude.exe")
	}
	return filepath.Join(s.dir, "claude")
}

// remove deletes the shim, then lets go of its lock; on Windows, which
// can't remove an open file, first (W21).
func (s *shim) remove() {
	s.mu.Lock()
	s.gone = true
	s.mu.Unlock()
	if runtime.GOOS == "windows" && s.lock != nil {
		s.lock.Close()
	}
	_ = os.RemoveAll(s.dir)
	if s.lock != nil {
		s.lock.Close()
	}
}

// linkOrCopy makes dst the file at src: a hard link, else (another volume)
// a copy.
func linkOrCopy(src, dst string) error {
	if os.Link(src, dst) == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

// Shim runs this process as a Windows workspace shim's claude.exe if it is
// one: rapt's binary under the name claude (its argv[0] may be a bare
// claude, so the name is its executable's). ok is false otherwise, and
// always on Linux and macOS, whose shim is a script.
func Shim(args []string) (code int, ok bool) {
	if runtime.GOOS != "windows" {
		return 0, false
	}
	exe, err := os.Executable()
	if err != nil || strings.TrimSuffix(strings.ToLower(filepath.Base(exe)), ".exe") != "claude" {
		return 0, false
	}
	return runShim(filepath.Dir(exe), args, os.Stdin, os.Stdout, os.Stderr, os.Environ()), true
}

// runShim runs the claude that shimConf in dir names, with rapt's flags
// first and args after, on these standard files (the console passes
// through) and environ with RAPT_SHIM set. It ignores Ctrl+C, which
// reaches claude on the same console, and returns claude's exit code.
func runShim(dir string, args []string, stdin io.Reader, stdout, stderr io.Writer, environ []string) int {
	var r shimRun
	b, err := os.ReadFile(filepath.Join(dir, shimConf))
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	if err == nil && r.Claude == "" {
		err = errors.New("it names no claude")
	}
	if err != nil {
		fmt.Fprintf(stderr, "rapt's claude shim: read %s: %v\n", filepath.Join(dir, shimConf), err)
		return 1
	}
	ints := make(chan os.Signal, 1)
	signal.Notify(ints, os.Interrupt)
	defer signal.Stop(ints)
	cmd := exec.Command(r.Claude, append(slices.Clone(r.Flags), args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	cmd.Env = envvar.Host.Set(environ, "RAPT_SHIM", r.Token)
	var exit *exec.ExitError
	if err := cmd.Run(); errors.As(err, &exit) {
		return exit.ExitCode()
	} else if err != nil {
		fmt.Fprintf(stderr, "rapt's claude shim: %v\n", err)
		return 1
	}
	return 0
}

// shQuote quotes s for sh: in single quotes, each quote in s closed,
// escaped and reopened.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// psQuote quotes s for PowerShell: in single quotes, each of the quote
// marks PowerShell takes as one doubled.
func psQuote(s string) string { return "'" + psQuotes.ReplaceAllString(s, "$0$0") + "'" }

var (
	cmdSpecial = regexp.MustCompile(`[\^&|<>()]`)                  // what ^ escapes for cmd
	psQuotes   = regexp.MustCompile("['\u2018\u2019\u201a\u201b]") // ' and ‘ ’ ‚ ‛
)

// fishQuote quotes s for fish: in single quotes, \ and ' escaped.
func fishQuote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}
