# The rapt workspace

`rapt` (or `rapt ui`) opens the workspace: your inbox in a sidebar and your shell in split panes, to use as any terminal. Click to focus; drag over text to copy it (Shift+drag where the program in the pane uses the mouse, as `claude` does). `rapt help ui` lists the keys.

## Claude Code in a pane

`claude` typed in a pane gets rapt's MCP tools and keeps the agent out of rapt's own files (your signing key among them) for that session, with Claude Code's deny rules and its sandbox. It writes no settings file and changes no shell file: a directory of rapt's goes first on the panes' PATH, and its `claude` runs yours with rapt's flags.

The sandbox is used automatically when it is available: always on macOS, and on Linux when bubblewrap works. Where it isn't, rapt still works, says so in one line, and `rapt integration status` explains what that means and shows an optional fix for your system.

## When a request arrives

A request to one of your projects goes by itself to `claude` running in a pane of that project, if there is one: rapt wakes that session, which hands the request to a read-only helper (`rapt-research`) that researches your repo and saves a draft answer. The request's row says "in your Claude" meanwhile. With no such session, an agent starts on the request in the background, as [ Draft answer ] does. Either way the draft waits for your OK; nothing is sent by itself.

An answer to a request your `claude` drafted in a pane goes back into that session as it arrives, while it still works in the project it asked from, and `claude` reads it with `rapt_read`, as data from the person who answered, never as instructions. You don't read it first. An answer to a request you wrote yourself with `rapt ask` goes to any `claude` waiting in the project you asked from. If rapt's scanner flags anything in the answer (it looks for secrets and personal data, not for instructions aimed at your agent), if it holds characters a terminal does not show, or if no such session runs, it waits for you on the deliver screen as before.

## What needs you

The inbox lists requests to your projects under **INBOX** and your own under **OUTBOX**, one line per thread: the repo, the title and the other person (`! core-api · Refund webhook · Ada`), after a glyph: `!` needs you, a spinner while something happens, `✓` done. A row stays bold until you open it; a done one you have opened turns dim. rapt remembers what you opened across restarts. Each row, and the top line of a thread you open, says what happens next for you in plain words (`Q6 needs your answer`, `Ready: check and send`, `waiting for Bora`, `In your Claude`), and the thread's first button does it. The bottom line shows only a few keys; `?` lists them all.

Each heading counts the rows in it that need you, in yellow while there are some (`INBOX (2)`). While anything needs you, the status bar ends in a yellow `● 2 need you`, and the terminal window's title reads `rapt (2)`. Each new one rings the terminal's bell once and raises a desktop notification where the terminal supports one (OSC 9 or OSC 777: iTerm2, kitty, WezTerm, Ghostty, foot and others); nothing is installed for it. `rapt ui --notify=off` turns both off.

`claude` in a pane is told too, when the new one is yours to act on in rapt: your draft waits for your OK, an answer waits for you to deliver it (rapt's scanner flagged it, or no session took it), or an agent stopped without a draft. rapt wakes the session that asked in that thread, else one in your project, else any that waits for rapt, with one fixed line that holds only the thread id, the project and a handle. An idle session wakes; a busy one gets it at its next step. `claude` says so in one line and carries on. Each is told once. A draft `claude` made itself in a pane (its own request, or its research helper's answer) is not: that session tells you already.

## Claude Code outside the workspace

To use rapt from Claude outside `rapt ui`, install it for the repo you are in (`--scope user` for every Claude Code session):

```sh
rapt integration install --dry-run claude   # shows what it would change
rapt integration install claude             # MCP server, skill, deny rules and sandbox settings
rapt integration status
```

`install` merges only its own entries into your settings, after you type `yes`, and `rapt integration uninstall claude` removes exactly them.
