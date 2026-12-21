# internal/tui/app: the workspace shell

`rapt ui`'s frame: a title bar, the sidebar slot (the inbox), tabs of split
panes, a status bar, popups. The keymap is `Help` in `app.go`;
`docs/design.md` §2.2 has the whole workspace.

## Claude's connection

Every second the workspace reads each pane's foreground job off the UI
goroutine (`pollMsg`): whether it runs claude without rapt's rules
(`Config.NoRules`), with them (`Config.Ruled`), the folder and PID of that
claude (`Config.Job`) and whether its session waits for rapt now
(`Config.Ready`, given the PID: `rapt ui` counts a `rapt wake` watcher only if
it recorded the session since that process started). `rules` keeps, per pane:

- `linked`, latched once Ready while the same claude process runs: the pane
  is **● Connected**, also between turns, and listed by `Connected`, which
  `rapt ui`'s hand-over reads from any goroutine;
- reset when the claude stops or another PID takes the pane;
- **◐ Busy** after `lostAfter` (2 min) without Ready: a long turn rapt
  woke it for, or a watcher gone; still listed, so the hand-over waits for
  it rather than open another Claude;
- **◌ Starting**: rapt's rules, not linked yet, within `connectGrace`
  (15 s) or, opened by rapt (`launched`), while its folder trust prompt may
  hold it; listed with `Starting`, and the hand-over waits for it too;
- **○ Disconnected**: without rapt's rules, or with them and not linked
  after `connectGrace` unless rapt opened it.

A click on that title (`badgeAt`) or `ctrl+p a` opens the connection popup
(`connect`, `conn.go`). Reconnect and Open new session ask `Config.Launch`
for a connected claude in the pane's folder off the UI goroutine
(`launchMsg`) and open it in a new tab; the pane stays. If Launch refuses,
the popup lists `Config.Projects`.

## Popups

`dialog` is one popup at a time, centered over the window between the bars,
at most 76 columns, text wrapped, paths cut in the middle (`short`), control
and bidi characters of its labels shown as `?` (`clean`; what it launches is
untouched). Lines that don't fit scroll to keep the selected item in view,
and a click maps to the item it shows. It takes every key (arrows, digits,
Enter, Esc) and click while it shows, and drops a paste; the help over it
closes first; while an inbox screen takes over it waits. `Connected` names
each pane by its tab and its place among the tab's panes
(`tab 1 · pane 2 of 3 · core-api`), for the hand-over's choice. `Config.Picks` brings `Pick`s from
any goroutine (`waitPick`): a Key already shown or waiting is dropped, `Until`
cancels it by itself, `Done` gets the choice (-1 cancelled) on the UI
goroutine, and a choice naming a pane focuses it. A Pick's popup drops keys
and clicks for `pickFence` (0.5 s) once it shows: it may come while the
person types in a pane. An `Opener` for `""` or
`"-"` opens nothing.
