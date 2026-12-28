# internal/tui/inbox

rapt's inbox in the terminal: the sidebar of `rapt ui` and, alone and full
screen, `rapt inbox --tui`. The package doc in `inbox.go` and the comments
on each type say how it works; this page is the person's view of it.

## Rows

Threads go by where they stand for me, whoever opened them (`groups.go`):
**NEEDS YOU** (`●`, yellow), **WAITING** (`○`), **WITH AGENT** (`◉`,
green), then **CLOSED**, folded under `▸ CLOSED (8)` until Enter or a
click opens it (`▾`). Each heading counts its threads; NEEDS YOU's count
is yellow while above 0, and NEEDS YOU shows even when empty. In each
group, **newest first**: by the thread's latest activity, its newest
message on the hub or draft of mine (`row.at`). The TEAM section below
them is display only. Who opened a thread (`row.out`, the Outbox of
before) still decides routing, notifications, `rapt_setup`'s list and
what my agent is told.

A thread is two lines: its glyph and title (the opening message's `# `
line), then its latest document's number, what happens next for me and
how long ago it last moved. The number and the age are never cut:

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

**Numbers.** A document's number counts between me and the other person,
over all our threads, in the order sent: `Emma #7` here is `Alex #7` for
Emma. In a project of several owners it is the project's: `payments-api
#4`, and the row says who (`payments-api #4 · Emma replied`). A thread
has none of its own; its row shows its latest document's, or, when its
words are about my agent, a document held for me or an answer to
deliver, that one's (`about`). In the thread each message has its own (`── #7 · Emma ·
document · … ──`); a note, a close and a draft not sent yet have none, so
a row of my draft shows the other person's name alone. The rule is in
`docs/design.md` §6; everything the inbox does goes by the thread, seq
and SHA-256, never by a number. In a narrow sidebar the words take a short
form (`waiting`, `new`), then the name is cut.

After a number the words below start small and leave out the person it
names already: `Emma replied` is `Emma #7 · replied`.

NEEDS YOU: my draft (`Approve draft`), an answer to deliver, a document
or a reply not given to my agent (`New document`, `Emma replied`, `Emma
wrote a note`), one my agent read at its call before I opened it (`Agent
read it`), one still held for me in a thread my agent read (`Give held
document`), one my agent did not read (`Delivery failed · Retry`),
a request an older rapt asked (`Old format`). WAITING: I sent last
(`Waiting for Emma`), or answered an older request; and, with a spinner,
on its way to my agent and not read yet (`Connecting to agent…`, then
`Waiting for agent…`; an answer `Going to your Claude`); if it can't go,
or no read comes within two minutes, it goes back to NEEDS YOU. WITH
AGENT: only once my agent read it: `rapt_read` showed it and left a
receipt, or, not given, a trace, and I opened it (`With agent`). A name
in the words is cut before the words;
these transition words are never cut: they come before the age and the
name, and a narrower sidebar takes `Connecting…`, `Waiting…`, `Failed ·
Retry`, `Give held`, with the number alone before them (`#7 · Failed ·
Retry`), then, where both don't fit, without it. The title is bold until I open the
thread, a reply delivered by itself too; its second line is faint once
seen, and a closed thread's title too. The first sync with nothing kept
in `seen.json` takes what it lists as seen, but a reply to my document I
have not answered: it stays bold.

`Agent read it` stays, bold, until the reading screen showed me that
document (`opened.json`: by hub path, its SHA-256), though I replied
since or a newer reply is on its way to my agent or read. A row that needs
me for something newer keeps its words, and adds in full `your agent read
an earlier document before you`. Giving that document, or the thread's
close, ends it too. `seen.json` says nothing of it: the first sync, a gate
screen and a Give move it with no document shown.

A document held for me (`delivery.Held`: flagged, or with hidden
characters) and not given is in `snapshot.held`, the latest or not. Give
to agent gives them all with the latest one, and says how many (`Give 2 to
agent`); while the reading screen has not shown one in full as it is
(`opened.json`, under `ShownHeld` and its path), it opens the thread with
all such ones in full instead, from the first. A row with nothing else for me says
`Give held document`; any other adds `give your agent the held document`
in full, but not for a latest document new to me. What was given together
shares its record time (`snapshot.with`): the row is read, waits or fails
for all of it (`Your agent did not read all you gave it: choose Retry`).

The details, the reading screen's first lines, say what happens next in
full, then the repos and the latest document's number (`merchant-ui →
payments-api · Emma #7`). In a narrow box, with no reading screen beside the rows, they
show below the rows too. A thread that closes while selected opens
CLOSED, so the selection stays on it; a handoff that moves a row to
another group keeps the selection on its thread, whether it worked or
not. Only the rows on screen are drawn.

The words of a thread of documents in full (the details, the
notification): `Your document, not sent yet`, `Sent · waiting for Bora's
reply`, `New document from Ada`, `Bora replied` or `Bora wrote a note`,
`Connecting to your agent…`, `Waiting for your agent to read it`, `Your
agent did not read it: choose Retry` (`Your agent read it before, but not
since you gave it: choose Retry`), `Your agent read Ada's document before
you: open it to read it too`, `With your agent` (` · the Claude that
drafted in this thread has not read the latest reply`, when only another
of mine read it), `Closed`. In
rapt ui a reply to my document goes by itself to my Claude that drafted
in the thread (`Connecting to your agent…`, `Waiting for your agent to
read it`, then, once read, `With your agent`); if it can't, the
details say why: `Bora replied · no Claude of yours in checkout-web is
waiting for rapt: give it to your agent`, `· give it to your agent` (no
project on my side), or `· the scanner flagged it: read it, then give it
to your agent`.

## Keys and mouse

| On the rows | |
|---|---|
| ↑ ↓ (k j) | select a row |
| Enter, or a left click on either line of a row | open it on the reading screen; on CLOSED's heading, open or fold it |
| m, a right click on a row, or a click on the selected row's ⋯ | its actions menu, below the row |
| ? | the key list |

| On the reading screen | |
|---|---|
| ↑ ↓ PgUp PgDn Home End, the wheel | scroll |
| a left click on a title (`▸`, `▾`), or Tab (Shift+Tab) to it, then Enter or Space | open or fold that message in place |
| a left click on the foot's `↓ …` line | go to what it names |
| m, a right click, or Enter with no title selected | the row's actions menu |
| z | the reading screen alone, full screen; z or Esc: back |
| f | the exact text of each message open there (as `rapt show --full`), or the reading view |
| Esc, q | back to the rows |

| In the actions menu | |
|---|---|
| ↑ ↓ then Enter, or a click on an item | choose it (the pointer over an item highlights it) |
| Esc, or a click outside | close it |

## The actions menu

Open, then only what applies to the row:

- my draft, ready: **Approve**, **Edit**, **Delete**
- my draft answer not finished (one an older rapt's agent left, with
  questions left to me): **Edit** (my editor), **Delete**; Approve once
  it is finished
- my draft request or follow-up an older rapt left: **Delete** only; its
  row says `Drafted by an older rapt: delete it and draft a document
  instead`, and `rapt approve` refuses it the same way
- an answer arrived: **Deliver**
- a thread of documents, not closed, with a document someone else wrote:
  **Give to agent** (it is recorded here, and in rapt ui the person's
  Claude in the project reads it, and gets the focus; see docs/design.md
  §6), or **Retry** once its delivery failed: the same record handed
  over again, nothing more to read. A hand-over's note clears once the
  document is read or superseded. Both show when a document is held for
  me besides the one that failed; my draft in such a thread has Give to
  agent too while one is held, and Retry if its hand-over failed
- any sent or received thread, including older requests: **Delete for me**
  once no handoff is running
- a draft open in my editor: Open only

The selected row's first line ends in a `⋯` button: a left click on it
opens the menu below the row, for a terminal or multiplexer that keeps
the right click for itself. Every first line leaves the button's columns
free, so nothing moves with the selection.

No row's menu opens, and no row's action runs, while a gate screen is open
or opening; a menu open when one opens closes.

On a gate screen (approve or deliver) a right click, or m, opens its own
menu: Approve (or Deliver), Full text / Short view, Edit, Delete, Back.

## Approve and Deliver

The gate's rules are those of `rapt approve` and `rapt deliver`, unchanged:
the person confirms only bytes they have seen in full. Approve opens the
approve screen asking to confirm: it does once every scanner flag is
acknowledged and the last line of the view has been on screen; when the
short view leaves lines out (`flow.Unshown`), the exact bytes show first,
from their top, and the confirm comes once their last line has been on
screen (scrolling to the end shows it). The a (d) key on the gate screen
asks as Approve (Deliver) does. No button on the gate screen's last line
sends.

Approve's confirm is a popup, centered over the gate screen, that opens
at once. When the draft has been read to its end (here, or on the
reading screen, see below) and every flag is acknowledged, it has Yes
(after the drain and the terminal's answer, below):

```
│ What we ask of core-api
│ - Which states do you send, and how often?
│ ┌────────────────────────────────────────────────────────────────────┐
│ │  Send this to Bora (core-api)?                                     │
│ │                                                                    │
│ │               [ Yes ]   [ No ]                                     │
│ │  Only a click on Yes sends. Esc closes this.                       │
│ │  No mouse? Esc, then in a shell run: rapt approve T-7f3k9q         │
│ └────────────────────────────────────────────────────────────────────┘
│ Thanks.
lines 3-30 of 30
No scanner flags
Approve: only a click on Yes in the popup sends · esc closes it
```

Otherwise it says what is left, with a button right of `[ No ]`:
`Read to the end first: N lines not seen yet` and `[ Go to the end ]`,
which scrolls the text to its end (then the drain, then Yes once the
terminal answered); or `N scanner flags aren't acknowledged yet` and
`[ Go to the flag ]`, which closes the popup on the first flag left
(acknowledge it, then Approve again). The popup's size and its buttons'
columns never change: `[ No ]` in the middle, Yes left of it, the Go to
buttons right of it, so Yes never shows where one of those was. And Yes
counts only once the terminal answered a second query, sent 600 ms after
the answer that showed it (the frame drawing Yes written, then a double
click's interval): a click as Yes shows says it came too early. The rows
the popup covers count as not seen (N counts every line not seen yet):
the end of the text is never under it (Go to the end puts the last line
in the bottom row, or, for a short text the popup covers, just above
it), and space acknowledges a flag only when it and the line it is on
show whole, uncovered (in a 13-row window, only with the popup closed). The arrows and the
wheel scroll the text under it. A window under 12 rows can't approve
here; `rapt approve` in a shell does. A change of the window's size
closes the popup, and what was read counts no more: read to the end
again, then Approve.

**Read on the reading screen.** My draft read to its last line on the
reading screen counts as read when the bytes approve sends are the same
(the SHA-256 of `message.Render` of the draft the reading screen held,
against the gate's) and the reading screen showed every character of it:
its markdown (`md.go`) drops marks, and `layout` says, erring on the side
of hiding, when it can hide more or change what text reads as: a heading
ending in `#`, any `__` pair, a `**` pair but plain emphasis (`x ** 2`,
`src/**/*.go`), a rule of mixed marks, a quote's `>` followed by text, an
item marked `+`, a code block never closed, a table's line of dashes other than its second, a line
that may not fit the width as `flow.Screen` counts it (non-ASCII as two
columns); such a draft is read on the approve screen. A menu open over the end, an edit,
or a resize makes it count no more; a redrafted or renumbered draft has
other bytes.

It names everyone the draft reaches (`Bora and Cem`, `Bora and 2
others`). Only a left click on `[ Yes ]` sends; no key does (`y`, `n`,
Enter and Space do nothing). Esc, or a click on `[ No ]`, closes it and
leaves the draft as it was; a click elsewhere does nothing. Keys typed
ahead are drained before it shows, and its buttons show, and a click
counts, only once the terminal answered the query sent after it was drawn
(before, the buttons' row is `…`, and a click on the popup says it came
too early). A terminal that reports no mouse can't send from here: `rapt
approve T-…` in a shell does: a draft has no number until it is sent.

Deliver's confirm stays a line: `Deliver this answer from Bora to your
Claude? y / n  [ Yes ] [ No ]`; y, or a click on Yes, delivers, after the
same drain and query; any other key stops it.

A click is a mouse report on the terminal's input, as a key is a byte
there: a program that can write to that input (a multiplexer's
`send-keys`) can forge either. `rapt ui`'s own panes can't reach it.

## Delete

**Delete for me** removes a sent or received thread from your local
lists. Press `y` or click **Yes** to confirm. Press Esc to cancel.
The shared messages stay on the Git hub, and teammates keep their own
lists. A new message, revision or draft brings the thread back. A change
while the menu or confirmation is open leaves the updated thread visible.

A private marker under `<data>/dismissed/` records a digest of the current
messages for this hub, identity and thread. The marker contains no message
text. `rapt show emma 7`, any document of it, still opens the history.

For unsent drafts, **Delete** works as before.

`Delete this draft? y / n  [ Yes ] [ No ]`: y or a click on Yes deletes
the draft through the drafts store, audited (`draft.deleted`), holding the
thread's approve lock, and only as it was read: one that changed since
(an agent's edit, a new version) stays, and the note says so. Anything
else keeps it. Nothing is sent.

## Edit

The draft's text, the markdown below rapt's front matter, opens in my
editor: `$VISUAL`, else `$EDITOR`, else `nano` or `vi` on Unix and
`notepad` on Windows. In `rapt ui` it runs in a new pane beside the
others (`app.Runner`), which closes when the editor exits; `rapt inbox
--tui` runs it on the terminal. The file is `<data>/.edit-<thread>-*.md`,
0600, never in the system's temp directory, and is removed afterwards.
The thread's approve lock is held meanwhile.

The editable form is the message body as it is sent:

```markdown
# Refund webhook: checkout-web and core-api

What changes, the fields and contracts, what we ask of you, the open
questions…
```

Keep the `# ` title line. In a draft answer an older rapt's agent left,
keep the `**A<n>.** [status]` markers: rapt reads the answers from them
again. On exit rapt saves the text as the draft (`flow.Edit`, audited
`draft.edited`); text it can't read (no title, no answer marker, over the
size limit) or an editor that exits with an error keeps
the earlier draft and says why. An editor that returns within 2 s with
nothing changed (as notepad on Windows 11 does with a window already open)
gets the note `Your editor returned at once; nothing was changed. Set
EDITOR to an editor that waits (for example code --wait).`, and an edit
that starts removes `.edit-*.md` files over a day old left by one. What is
sent is still only what is then approved.

## The reading screen

Opening a thread of documents, each time, shows its latest document in
full, whoever wrote it, with any note, close or draft of mine after it.
Each earlier message is its title (`fold.go`):

```
Ada replied
checkout-web → core-api · Ada #11

▸ 6 earlier documents · 2 agent read
▸ #4 · Ada · Keys · held for you · 3 Dec 9:12
▸ #9 · Ada · Refund states · agent read it · 3 Dec 10:04
▸ #10 · You · Retries and timeouts · 3 Dec 11:20

── #11 · Ada · document · 3 Dec 12:02 ─────────────
```

A title opens (`▾`) and folds where it is, each on its own. The last few
show (`recent`, by the box's height), the older ones as their count,
which opens too, but one held for me always has its title; so the latest starts on the first screen, found again at
each size until I scroll (`anchor`). A title narrower than its line drops
the time first, then the name. What a sync brings while the thread is
open comes as a title at the end: nothing I read moves. When a long text
hides what is below it (my draft, a note, a held document), the last line
names it: `↓ Your draft, not sent yet`; PgDn still shows every line.

**Only what shows in full counts as opened** (`keepOpened`,
`opened.json`): a title says `agent read it` or
`unread` until then (and `held for you`, open or not, until it is given),
and its row stays under `Agent read it` until
that title is opened. My draft below counts as read only once its end
shows, as always. A thread an older rapt's request opened folds nothing,
its answers needing their questions beside them, and opens at its last
message.

Each message in order under a line `── Ada · request · 3 Dec 10:04 ──`,
its full text as markdown, through `flow.Printable` first (`md.go`, its
colors in `ink.go`, only x/ansi): the title bold over a rule, a section's
heading light blue after `▌` with its text indented under it, list items
with a bullet and a hanging indent, quotes behind a faint bar, yellow for
an important one (`[!WARNING]`, `Important: …`, or under such a heading),
code in a frame named by its language, lightly colored (`highlight`, which
never changes its text), never reflowed, what a long line wraps onto after
`↪`, tables aligned, a too wide one's cells wrapped between words, or listed
under each other after their column's name (a table that is not plain, or
past `spare`, wrapped as it is), `**bold**` bold, `` `code` ``
violet with its marks kept. Each source line stays a line, wrapped at the
width, a document at most `docW` columns wide; a narrow box drops the
margins, then the frame. My draft the row is about comes last, `Your
request, not sent yet`.

**Full screen.** `z` gives the reading screen the whole box, and in `rapt
ui` the whole workspace (`Full`), the panes running on out of view at their
size; `z` or Esc goes back, the text at the top of the screen staying there
(`place`). Losing the focus ends it, as when a document goes to Claude. A
gate screen opened there keeps that size. The status line's end says how
far down the thread the screen is: `42%`, or `~42%` while the rest is not
laid out yet (`far`).
