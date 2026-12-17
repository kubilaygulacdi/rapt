# The rapt workspace

`rapt` (or `rapt ui`) opens the workspace: your inbox in a sidebar and your shell in split panes, to use as any terminal. Click to focus; drag over text to copy it (Shift+drag where the program in the pane uses the mouse, as `claude` does). `rapt help ui` lists the keys.

## Claude Code in a pane

`claude` typed in a pane gets rapt's MCP tools and keeps the agent out of rapt's own files (your signing key among them) for that session, with Claude Code's deny rules and its sandbox. It writes no settings file and changes no shell file: a directory of rapt's goes first on the panes' PATH, and its `claude` runs yours with rapt's flags.

The sandbox is used automatically when it is available: always on macOS, and on Linux when bubblewrap works. Where it isn't, rapt still works, and `rapt integration status` explains what that means and shows an optional fix for your system.

## Exchanging documents

1. In a pane in your repo, ask Claude to draft a document for a teammate's project. Press Ctrl+P then i to focus the inbox, select the draft in **OUTBOX** and press Enter to read it. Press `f` for the exact text.
2. Open the actions menu with `m`, right-click or the selected row's `⋯`. Choose **Approve**. Read to the end and acknowledge any scanner flags. Only a click on **Yes** in the popup sends. Without a mouse, close the popup and use `rapt approve <thread>` in your own terminal.
3. Your teammate opens the document in **INBOX** and chooses **Give to agent**. rapt hands it to Claude in the receiving project, opening a new tab if needed. In the standalone `rapt inbox --tui`, follow the prompt to type `/rapt read <thread>` in Claude.
4. Their agent drafts a reply in the same thread. Once they approve it, the reply can reach your original Claude session in `rapt ui` before you read it. If that session is unavailable, the scanner flags the reply or it contains hidden characters, read it in rapt and choose **Give to agent** yourself.

For question threads from v0.1.x, see the [upgrade guide](install.md#upgrading-from-v01x).

### Terminal multiplexers

If your multiplexer captures right-clicks, press `m` or click the selected row’s `⋯` to open the actions menu. In herdr, set `right_click_passthrough_modifier = "alt"` under `[ui]` in `config.toml` to pass Alt+right-click through.

Approve messages in a terminal your agent cannot control. A program that can send input through the multiplexer can also click **Yes**.

## What needs you

**INBOX** holds threads sent to your projects. **OUTBOX** holds threads you started. The newest activity comes first. Each row shows the project, title and teammate. A `!` marks a thread that needs you, and a bold row marks activity you haven't opened. The selected row tells you what happens next. Press `?` for the keys.

To remove a conversation from **INBOX** or **OUTBOX**, press `m` or click `⋯`, choose **Delete for me** and confirm with `y` or **Yes**. This clears the row on this device. Your teammates keep their copies, and `rapt show <thread>` still opens the shared history. A new message or draft brings the row back. On an unsent draft, **Delete** discards just the draft.

Each heading counts the rows in it that need you, in yellow while there are some (`INBOX (2)`). While anything needs you, the status bar ends in a yellow `● 2 need you`, and the terminal window's title reads `rapt (2)`. Each new one rings the terminal's bell once and raises a desktop notification where the terminal supports one (OSC 9 or OSC 777: iTerm2, kitty, WezTerm, Ghostty, foot and others); nothing is installed for it. `rapt ui --notify=off` turns both off.

`claude` in a pane is told too, when the new one is yours to act on in rapt: your draft waits for your OK, or an answer waits for you to deliver it (rapt's scanner flagged it, or no session took it). rapt wakes the session that asked in that thread, else one in your project, else any that waits for rapt, with one fixed line that holds only the thread id, the project and a handle. An idle session wakes; a busy one gets it at its next step. `claude` says so in one line and carries on. Each is told once. A draft `claude` made itself in a pane is not: that session tells you already.

## Claude Code outside the workspace

To use rapt from Claude outside `rapt ui`, install it for the repo you are in (`--scope user` for every Claude Code session):

```sh
rapt integration install --dry-run claude   # shows what it would change
rapt integration install claude             # MCP server, skill and deny rules
rapt integration status
```

`install` merges only its own entries into your settings, after you type `yes`, and `rapt integration uninstall claude` removes exactly them.
