package cli

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"

	"github.com/kubilaygulacdi/rapt/internal/harness"
)

// setupCmd is 'rapt setup', the one command of setting rapt up from Claude
// Code: it registers rapt's MCP server and the /rapt skill for every Claude
// Code session on this machine, and nothing else. /rapt, in a new session,
// walks the rest in Claude Code's forms (rapt_setup), the person's Yes to
// rapt's rules in their settings first.
func setupCmd() *command {
	return &command{
		name:  "setup",
		short: "Set rapt up from Claude Code: then type /rapt in a new Claude session",
		long: `Set rapt up from Claude Code. 'rapt setup' registers rapt's MCP server
('rapt mcp') and the skill behind /rapt for every Claude Code session on
this machine (claude mcp add --scope user, ~/.claude/skills/rapt), and
changes nothing else. Then start a new Claude session and type /rapt: it
walks the rest, one step at a time, each in a form Claude Code shows you,
first the rules that keep your agent out of rapt's files, then your
identity, the hub and your repo. 'rapt integration uninstall claude --scope
user' takes it all out again. Without Claude Code, set rapt up by hand:
'rapt help register' and 'rapt help hub'.`,
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 0 {
				return usageError{"setup takes no arguments"}
			}
			if env.Getenv("RAPT_SHIM") != "" { // its claude is rapt ui's shim
				return errors.New("this is a rapt ui pane: run 'rapt setup' in a normal terminal")
			}
			bin, err := exec.LookPath("claude")
			if err != nil {
				return errors.New("Claude Code (claude) is not on your PATH: install it, then run 'rapt setup' again; without it, set rapt up by hand ('rapt help register')")
			}
			if err := harness.CheckBin(runtime.GOOS, bin); err != nil {
				return err
			}
			c, err := claudeAt(ctx, env, "user", "")
			if err != nil {
				return err
			}
			c.Bare = true
			p, err := c.Install()
			if err == nil && !p.Empty() {
				err = p.Apply(ctx)
			}
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(env.Stdout, "rapt is in Claude Code: its MCP server and /rapt, for every session on this machine.\nStart a new Claude session and type /rapt.")
			return err
		},
	}
}
