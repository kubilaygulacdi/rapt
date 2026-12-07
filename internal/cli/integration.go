package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/harness"
	"github.com/kubilaygulacdi/rapt/internal/integration"
)

func integrationCmd() *command {
	c := &command{
		name:  "integration",
		short: "Set rapt up in Claude Code: its MCP server, the skill, and rules that keep the agent's file tools out of rapt's files",
		long: `Set rapt up in Claude Code. 'install claude' registers this binary's MCP
server ('rapt mcp'), installs the skill ('rapt --skill') and merges into
Claude Code's settings deny rules, so the coding agent's file tools can't
read or write rapt's config and data directories ('rapt paths'), which hold
your signing key, its binary or other terminals (on Windows, which has no
terminal devices, the directories and the binary). It never turns on
Claude Code's sandbox there: rapt ui's panes get it, for that session only.
It shows the change as a diff and asks you to type yes; it never touches
other settings, keeps a backup, and records what it added, which
'uninstall claude' removes. An install an earlier rapt made, which turned
the sandbox on, loses the sandbox settings rapt added where they still
hold rapt's values. 'status' says what is in place, and what Claude Code
does not enforce.`,
	}
	c.add(changeCmd("install"), changeCmd("uninstall"), integrationStatusCmd())
	return c
}

// changeCmd is install or uninstall.
func changeCmd(verb string) *command {
	var scope string
	var dry, replace, strict bool
	flags := func(fs *flag.FlagSet) { // the defaults are the values so far: see flagsAfter
		fs.StringVar(&scope, "scope", cmp.Or(scope, "project"), "`project` (this repo) or user (every Claude Code session)")
		fs.BoolVar(&dry, "dry-run", dry, "show the changes and change nothing")
		if verb == "install" {
			fs.BoolVar(&replace, "replace", replace, "replace an MCP server named rapt that rapt did not register; uninstall puts it back")
			fs.BoolVar(&strict, "strict", strict, "--scope project only: also turn on Claude Code's sandbox in this repo's sessions, with rapt's rules, and make Claude Code refuse to start there where it can't (sandbox.failIfUnavailable); not on Windows, which has none")
		}
	}
	return &command{
		name:  verb,
		args:  "claude",
		short: map[string]string{"install": "Set rapt up in Claude Code", "uninstall": "Remove what install added to Claude Code"}[verb],
		long: `Needed only to use rapt from Claude outside 'rapt ui', which gives its own
Claude panes rapt's rules with no install. --scope project (the default)
covers this repo only, in .claude/settings.local.json, .claude/skills and
Claude Code's local MCP scope, which stay on this machine (rapt adds them to
the clone's .git/info/exclude if git doesn't ignore them); --scope user
covers every Claude Code session, through ~/.claude (%USERPROFILE%\.claude on
Windows, or $CLAUDE_CONFIG_DIR). On Windows Claude Code reads
.claude/settings.local.json in the folder it starts in, so a project install
runs in the repo's root, and claude starts there.
rapt shows the changes, then asks you to type yes on the terminal it runs in
the foreground of; --dry-run only shows them. Neither scope turns on
Claude Code's sandbox: rapt ui's panes have it. Only --strict, at --scope
project, puts it into this repo's settings, required there; rapt refuses
--strict at --scope user, and on Windows, where Claude Code has no sandbox.
install refuses a rapt binary the agent could replace: one inside this
project or a temp directory.`,
		flags: flags,
		run: func(ctx context.Context, env Env, args []string) error {
			args, err := flagsAfter(verb, args, flags)
			if err == nil && (len(args) != 1 || args[0] != "claude") {
				err = usageError{"want one argument, claude: rapt integration " + verb + " [flags] claude"}
			}
			var c integration.Claude
			if err == nil {
				c, err = claudeAt(ctx, env, scope, "")
				c.Replace, c.Strict = replace, strict
			}
			if err == nil { // both run claude mcp: refuse npm's claude.cmd before any change
				bin, _ := exec.LookPath("claude")
				err = harness.CheckBin(runtime.GOOS, bin)
			}
			var p integration.Plan
			if err == nil && verb == "install" {
				p, err = c.Install()
			} else if err == nil {
				p, err = c.Uninstall()
			}
			if err != nil {
				return err
			}
			what := fmt.Sprintf("rapt's %s for Claude Code, %s scope", verb, scope)
			switch {
			case p.Empty():
				fmt.Fprintf(env.Stdout, "Nothing to change in %s.\n", what)
			case dry:
				fmt.Fprintf(env.Stdout, "%s would change:\n%sThis was a dry run: nothing was changed.\n", what, p.Text)
			default:
				if err := confirmPlan(env, verb, scope, what, p); err != nil {
					return err
				}
				if err := p.Apply(ctx); err != nil {
					return err
				}
				fmt.Fprintln(env.Stdout, "Done.")
				if p.Notice != "" {
					fmt.Fprintln(env.Stdout, p.Notice+".")
				}
			}
			if verb == "install" {
				report(env, c, false)
			}
			return nil
		},
	}
}

// flagsAfter parses the flags after the harness, as in 'rapt integration
// install claude --dry-run', into what flags binds; the command tree
// stops at the first argument.
func flagsAfter(name string, args []string, flags func(*flag.FlagSet)) ([]string, error) {
	if len(args) < 2 {
		return args, nil
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	flags(fs)
	if err := fs.Parse(args[1:]); err != nil {
		return nil, usageError{err.Error()}
	}
	return append(args[:1:1], fs.Args()...), nil
}

// confirmPlan shows p on the terminal and reads the typed yes from there.
func confirmPlan(env Env, verb, scope, what string, p integration.Plan) error {
	term, err := terminal(env, "integration "+verb, "the changes", "--scope "+scope+" claude", "Nothing was changed")
	if err != nil {
		return err
	}
	defer term.Close()
	fmt.Fprintf(term, "%s will change:\n%sType yes to make these changes, anything else to stop: ", what, p.Text)
	in := bufio.NewReader(term)
	if err := drain(term, in); err != nil {
		return err
	}
	if line, _ := in.ReadString('\n'); strings.TrimSpace(line) != "yes" {
		return errors.New("you did not type yes: nothing was changed")
	}
	return nil
}

func integrationStatusCmd() *command {
	var scope string
	flags := func(fs *flag.FlagSet) {
		fs.StringVar(&scope, "scope", cmp.Or(scope, "project"), "`project` (this repo) or user (every Claude Code session)")
	}
	return &command{
		name:  "status",
		args:  "[claude]",
		short: "Say what protects rapt's files from Claude Code on this system, and what doesn't",
		long: `Check rapt's install into Claude Code at --scope (the MCP server, the deny
rules, the skill, and the sandbox only for a project installed with
--strict) and the rules and sandbox a 'rapt ui' pane gets, then say
plainly what is enforced on this system and what isn't. Where the sandbox
can't run, it shows the optional fix for this system: rapt works without it.
On Windows, which has no sandbox, the fix is Claude Code in WSL 2.`,
		flags: flags,
		run: func(ctx context.Context, env Env, args []string) error {
			args, err := flagsAfter("status", args, flags)
			if err == nil && (len(args) > 1 || len(args) == 1 && args[0] != "claude") {
				err = usageError{"want at most one argument, claude"}
			}
			var c integration.Claude
			if err == nil {
				c, err = claudeAt(ctx, env, scope, "")
			}
			if err == nil {
				report(env, c, true, gateCheck(ctx, env)...)
			}
			return err
		},
	}
}

// report prints c's status and extra, then, in full, what is enforced on
// this system, what isn't and the optional fix. Unless full, as after an
// install, it leaves out the sandbox and the rapt ui rows: 'status' says
// what holds there.
func report(env Env, c integration.Claude, full bool, extra ...integration.Check) {
	checks, ready := c.Status()
	checks = append(checks, extra...)
	if !full {
		checks = slices.DeleteFunc(checks, func(k integration.Check) bool { return k.Name == "sandbox" || k.Name == "rapt ui" })
	}
	fmt.Fprintf(env.Stdout, "Claude Code, %s scope:\n", c.Scope)
	for _, k := range checks {
		fmt.Fprintf(env.Stdout, "  %-3s %-11s %s\n", map[bool]string{true: "ok", false: "no"}[k.OK], k.Name, k.Detail)
		for _, w := range k.Warn {
			fmt.Fprintf(env.Stdout, "                  warning: %s\n", w)
		}
	}
	if full {
		fmt.Fprint(env.Stdout, c.Picture(checks, ready))
	}
}

// executable and tempDirs are the binary rapt runs as and the temp
// directories a sandboxed agent may write; tests set them.
var (
	executable = os.Executable
	tempDirs   = func() []string { return osTemp(runtime.GOOS, os.TempDir()) }
)

// osTemp is goos's temp directories, with tmp, os.TempDir: on Windows only
// tmp (%TMP%, else %TEMP%), elsewhere also /tmp and /var/tmp.
func osTemp(goos, tmp string) []string {
	if goos == "windows" {
		return []string{tmp}
	}
	return slices.Compact([]string{tmp, "/tmp", "/var/tmp"})
}

// managedDir is where Claude Code reads managed-settings.json and
// managed-settings.d on goos (https://code.claude.com/docs/en/managed-settings);
// "" for none.
func managedDir(goos string) string {
	return map[string]string{"linux": "/etc/claude-code", "darwin": "/Library/Application Support/ClaudeCode", "windows": `C:\Program Files\ClaudeCode`}[goos]
}

// claudeAt is rapt's install into Claude Code at scope, run in dir (the
// working directory if dir is ""), for its git work tree or dir.
func claudeAt(ctx context.Context, env Env, scope, dir string) (integration.Claude, error) {
	if scope != "user" && scope != "project" {
		return integration.Claude{}, usageError{"--scope is user or project"}
	}
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return integration.Claude{}, fmt.Errorf("resolve paths: %w", err)
	}
	home, state, hv := env.Getenv("CLAUDE_CONFIG_DIR"), "", config.HomeVar() // %USERPROFILE% on Windows, as Claude Code reads it
	h := env.Getenv(hv)
	switch {
	case filepath.IsAbs(home):
		state = filepath.Join(home, ".claude.json")
	case filepath.IsAbs(h):
		home, state = filepath.Join(h, ".claude"), filepath.Join(h, ".claude.json")
	default:
		return integration.Claude{}, fmt.Errorf("cannot find Claude Code's directory: %s is not set or not absolute", hv)
	}
	if dir == "" && env.Getwd != nil {
		dir, _ = env.Getwd()
	}
	root := dir
	if top, err := repoTop(ctx, env, dir); err == nil && dir != "" {
		root = top
	}
	if scope == "project" && !filepath.IsAbs(root) {
		return integration.Claude{}, errors.New("--scope project needs a working directory: the repo to set up")
	}
	exe, err := executable()
	if err != nil {
		return integration.Claude{}, fmt.Errorf("find the rapt binary: %w", err)
	}
	release, _ := os.ReadFile("/etc/os-release")
	return integration.Claude{Scope: scope, Home: home, HomeDir: h, State: state, Managed: managedDir(runtime.GOOS), Root: root, Cwd: dir,
		Rapt: p, Exe: exe, Skill: skill, GOOS: runtime.GOOS, OSRelease: string(release), Temp: tempDirs(),
		Look:  func(f string) error { _, err := exec.LookPath(f); return err },
		Probe: func() error { return integration.Probe(ctx, runtime.GOOS) },
		Git:   func(args ...string) (string, error) { return repoGit(ctx, env, root, args...) },
		Run: func(ctx context.Context, dir string, args ...string) error {
			// claude writes Claude Code's state in the home of the
			// environment it gets: never the process's own by default.
			if env.Environ == nil {
				return errors.New("run claude: no environment given, so rapt would run it with its own process's; nothing was changed")
			}
			cmd := exec.CommandContext(ctx, "claude", args...)
			if err := harness.CheckBin(runtime.GOOS, cmd.Path); err != nil {
				return err
			}
			cmd.Dir, cmd.Env = dir, env.Environ()
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("claude %s: %w: %s", strings.Join(args, " "), err, bytes.TrimSpace(out))
			}
			return nil
		}}, nil
}
