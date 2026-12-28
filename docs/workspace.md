# The rapt workspace

`rapt` (or `rapt ui`) opens the workspace: your inbox in a sidebar and your shell in split panes, to use as any terminal. Click to focus; drag over text to copy it (Shift+drag where the program in the pane uses the mouse, as `claude` does). `rapt help ui` lists the keys.

## Claude Code in a pane

`claude` typed in a pane gets rapt's MCP tools and keeps the agent out of rapt's own files (your signing key among them) for that session, with Claude Code's deny rules and its sandbox. It writes no settings file and changes no shell file: a directory of rapt's goes first on the panes' PATH, and its `claude` runs yours with rapt's flags.

The sandbox is used automatically when it is available: always on macOS, and on Linux when bubblewrap works. Where it isn't, rapt still works, and `rapt integration status` explains what that means and shows an optional fix for your system.

### Connected or not

A pane running Claude says in its title whether rapt can hand it documents: **Claude · ● Connected** (**◐ Busy** while it works on a long turn, **◌ Starting** before it is ready), or **Claude · ○ Disconnected** when that Claude started without rapt's connection (an alias, another `claude` first on PATH, or `rapt ui` started in a folder where your `claude` could be replaced, such as your home folder). Click that title, or press Ctrl+P then a, to see why. A running Claude can't be connected afterwards, so **Reconnect** opens Claude's conversation picker in a new tab, to continue the conversation you choose as a new, connected session, and **Open new session** starts a fresh one. The old pane stays as it is. Where Claude can't run connected in that folder, rapt offers your registered projects instead.

When you choose **Give to agent**, rapt hands the document to the connected Claude of that project. If there are several, it asks which one. If one is busy or still starting there, it waits for it. If there is none, it opens a connected Claude in the project's folder; for a thread with no project of yours on this machine, it asks in which of your projects to open one. Esc cancels.

## Exchanging documents

1. In a pane in your repo, ask Claude to draft a document for a teammate's project. Press Ctrl+P then i to focus the inbox, select the draft under **NEEDS YOU** and press Enter to read it. Press `z` to read it full screen, `f` for the exact text.
2. Open the actions menu with `m`, right-click or the selected row's `⋯`. Choose **Approve**. Read to the end and acknowledge any scanner flags. Only a click on **Yes** in the popup sends. Without a mouse, close the popup and use the `rapt approve T-…` line it shows in your own terminal.
3. Your teammate opens the document under **NEEDS YOU** and chooses **Give to agent**. rapt hands it to Claude in the receiving project, opening a new tab if needed. The row waits under **WAITING** (`Connecting to agent…`, then `Waiting for agent…`) and moves to **WITH AGENT** only once Claude has read it. Claude then says what it asks and asks what to do next. If no Claude takes it or reads it within two minutes, the row returns to **NEEDS YOU** as `Delivery failed · Retry`: choose **Retry** from its actions menu. In the standalone `rapt inbox --tui`, follow the prompt to type `/rapt read emma 7` in Claude.
4. Their agent drafts a reply in the same thread. Once they approve it, the reply can reach your original Claude session in `rapt ui` before you read it. If that session is unavailable, the scanner flags the reply or it contains hidden characters, read it in rapt and choose **Give to agent** yourself.

You can also ask any Claude of yours, in `rapt ui` or outside it, to read a document or its whole thread: `/rapt read emma 7`, or in your own words. It reads the documents of both sides without **Give to agent** first, tells you what they say and asks what to do next. A document the scanner flags, or that holds hidden characters, waits until you give it; Claude tells you which. **Give to agent** gives every such document in the thread along with the latest one, and says how many (`Give 2 to agent`). If you haven't opened the thread since such a document arrived, it opens there first and gives nothing until you choose again. Until you give it, a thread your agent has otherwise read stays under **NEEDS YOU** as `Give held document`. If Claude read a document you haven't opened, its row stays under **NEEDS YOU** as `Agent read it` until you open the thread or give Claude that document, whatever comes after it. Closing the thread moves it to **CLOSED**.

For question threads from v0.1.x, see the [upgrade guide](install.md#upgrading-from-v01x).

### Terminal multiplexers

If your multiplexer captures right-clicks, press `m` or click the selected row’s `⋯` to open the actions menu. In herdr, set `right_click_passthrough_modifier = "alt"` under `[ui]` in `config.toml` to pass Alt+right-click through.

Approve messages in a terminal your agent cannot control. A program that can send input through the multiplexer can also click **Yes**.

## What needs you

The inbox groups threads by where they stand for you, whoever started them:

- **NEEDS YOU** (`●`): your draft to approve, an answer to deliver, a document or reply not given to your agent yet, one your agent read before you did (`Agent read it`), one still held for you (`Give held document`), or one it was given and did not read (`Delivery failed · Retry`).
- **WAITING** (`○`): you sent the latest message and your teammate has it; or a document is on its way to your agent and not read yet. A spinner shows while rapt connects (`Connecting to agent…`) and until Claude reads it (`Waiting for agent…`).
- **WITH AGENT** (`◉`): your agent has read it: Claude called `rapt_read` and rapt recorded that read. One it read without **Give to agent** comes here once you have opened it.
- **CLOSED**: folded under `▸ CLOSED (8)`. Press Enter on it, or click it, to open or fold it.

Each thread takes two lines: its title, then its latest document's number, what happens next and how long ago it last moved:

```
NEEDS YOU (2)
 ● Refund events
   Emma #7 · replied · 2m
 ● Payment validation
   Approve draft · Alex · 5m
WAITING (1)
 ○ Webhook integration
   Emma #5 · waiting for reply · 15m
WITH AGENT (1)
 ◉ Authentication flow
   Alex #2 · with agent · 3m
▸ CLOSED (8)
```

Every document has a number, counted between you and that teammate over all your threads: your `Emma #7` is Emma's `Alex #7`. A project with several owners has its own count, `payments-api #4`. A draft gets its number when you send it. Tell Claude "read Emma's 7", or run `rapt show emma 7` in a terminal; the name always goes with the number.

The newest activity comes first in each group. A bold title marks activity you haven't opened, a reply delivered to your Claude by itself too. Opening a thread shows its latest document in full. Each earlier one is a line with its title (`▸ #5 · Emma · Refund states`): click it, or press Tab to it and Enter, to open it in place, and again to fold it. In a long thread the older titles are behind one line, `▸ 6 earlier documents`. A yellow mark says you haven't read it here, `unread` or `agent read it`, or that it is `held for you` to give to your agent. A line at the foot of a long text (`↓ Your draft, not sent yet`) names what is below it. The reading screen's first lines say what happens next, the repos and the number (`merchant-ui → payments-api · Emma #7`); in the narrow sidebar they also show below the rows. Press `?` for the keys.

Documents are laid out for reading: headings, lists, tables, quotes and lightly colored code, in lines at most about 90 columns wide. Press `z` to give the document the whole window; the panes keep running behind it. `z` or Esc goes back to where you were reading. The end of the status line says how far down you are (`42%`, or `~42%` when rapt has not laid out the rest yet).

To remove a conversation from your lists, press `m` or click `⋯`, choose **Delete for me** and confirm with `y` or **Yes**. This clears the row on this device. Your teammates keep their copies, and `rapt show emma 7`, any document of it, still opens the shared history. A new message or draft brings the row back. On an unsent draft, **Delete** discards just the draft.

Each heading counts its threads; **NEEDS YOU**'s count is yellow while there are some (`NEEDS YOU (2)`). While anything needs you, the status bar ends in a yellow `● 2 need you`, and the terminal window's title reads `rapt (2)`. Each new batch plays rapt's chime once, three soft rising-then-falling notes, and each new one raises a desktop notification where the terminal supports one (OSC 9 or OSC 777: iTerm2, kitty, WezTerm, Ghostty, foot and others). The chime plays through what the system already has: PipeWire's `pw-play`, PulseAudio's `paplay` or ALSA's `aplay` on Linux, `afplay` on macOS, Windows's own sound call; rapt uses only a player at a fixed system path, never one found through `PATH`. Where none works, the terminal's bell rings instead. It stays quiet for 10 seconds after a chime. Nothing is installed for it. `rapt ui --notify=off` turns both off.

`claude` in a pane is told too, when the new one is yours to act on in rapt: your draft waits for your OK, or an answer waits for you to deliver it (rapt's scanner flagged it, or no session took it). rapt wakes the session that asked in that thread, else one in your project, else any that waits for rapt, with one fixed line that holds only the thread id, the project and a handle. An idle session wakes; a busy one gets it at its next step. `claude` says so in one line and carries on. Each is told once. A draft `claude` made itself in a pane is not: that session tells you already.

## Claude Code outside the workspace

To use rapt from Claude outside `rapt ui`, install it for the repo you are in (`--scope user` for every Claude Code session):

```sh
rapt integration install --dry-run claude   # shows what it would change
rapt integration install claude             # MCP server, skill and deny rules
rapt integration status
```

`install` merges only its own entries into your settings, after you type `yes`, and `rapt integration uninstall claude` removes exactly them.
