# The rapt workspace

`rapt` (or `rapt ui`) opens the workspace: your inbox in a sidebar and your shell in split panes, to use as any terminal. Click to focus; drag over text to copy it (Shift+drag where the program in the pane uses the mouse, as `claude` does). `rapt help ui` lists the keys.

## Claude Code in a pane

`claude` typed in a pane gets rapt's MCP tools and keeps the agent out of rapt's own files (your signing key among them) for that session, with Claude Code's deny rules and its sandbox. It writes no settings file and changes no shell file: a directory of rapt's goes first on the panes' PATH, and its `claude` runs yours with rapt's flags.

The sandbox is used automatically when it is available: always on macOS, and on Linux when bubblewrap works. Where it isn't, rapt still works, says so in one line, and `rapt integration status` explains what that means and shows an optional fix for your system.

## Claude Code outside the workspace

To use rapt from Claude outside `rapt ui`, install it for the repo you are in (`--scope user` for every Claude Code session):

```sh
rapt integration install --dry-run claude   # shows what it would change
rapt integration install claude             # MCP server, skill, deny rules and sandbox settings
rapt integration status
```

`install` merges only its own entries into your settings, after you type `yes`, and `rapt integration uninstall claude` removes exactly them.
