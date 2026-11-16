# internal/term: the pane engine

A child process on a PTY (`creack/pty`) whose output feeds a VT emulator, plus
the encoding of Bubble Tea keys, mouse and paste into the bytes the child
expects. The UI component is `internal/tui/pane`.

- `Emulator` is the only engine-facing type. `NewVT` backs it with
  `charmbracelet/x/vt` v0.1.0; a `go-libghostty` backend would implement the
  same interface.
- `Session` owns the PTY: a read loop pumps output into the emulator, a write
  loop sends queued input (keys and the emulator's query replies, in order),
  and `Resize` resizes the emulator first, then the PTY.
- `Write` blocks while the 256-entry input queue is full (the emulator's
  replies must not be lost). The UI calls `TryWrite` instead, which drops the
  input and returns `ErrInputFull`; the pane turns that into a `DroppedMsg`
  and the workspace shows a warning.
- A panic inside x/vt is recovered per call: `Emulator.Err` reports it, the
  emulator goes blank, and the session keeps draining the PTY so the child
  never blocks. `Session.Restart` swaps in a fresh emulator and wiggles the PTY
  size so the child redraws.
- `Session.Foreground` is each process in the terminal's foreground process
  group, as a `Proc`: argv (as the process shows it now; node's
  `process.title` wipes it), executable (symlinks resolved) and the
  environment it started with. It asks `TIOCGPGRP` on the PTY master
  (through `SyscallConn`, since `Fd` would make the PTY blocking), then for
  the group's members: Linux scans `/proc/*/stat` once per 500 ms for all
  callers and reads `cmdline`, `exe` and `environ`; macOS asks `sysctl`
  (`kern.proc.pgrp`, `kern.procargs2`, where a wiped argv leaves NULs
  before the environment). Windows has no process groups, so there it is
  nil for now (`fg_windows.go`). `rapt ui` uses it to see a claude
  running without rapt's rules; a later slice finds the person's agent
  with it.

## Tests

- `TestGolden`: hand-checked screens for SGR (16/256/truecolor, attributes),
  cursor moves, erase ops, scroll regions, wrap, alt screen, CJK/emoji widths
  and resizes. The format is one `|row|` per line, the cursor, then styled
  runs counted in graphemes.
- `TestOracleTmux`: the same fixtures replayed into a detached `tmux` of the
  same size (`capture-pane -e -p`), compared with the emulator and with the
  goldens. Skipped when `tmux` is not on PATH. Steps right after a resize are
  not compared (tmux reflows, x/vt does not; the app redraws next).
- `BenchmarkReplay`: one minute of a synthetic Claude-Code-like stream;
  reports `x-realtime`.

## x/vt v0.1.0: known issues and workarounds

| Issue | Effect here | Handling |
|---|---|---|
| #974 margins past a shrunk screen panic on scroll | `ESC[1;29r` on 24 rows, then `ESC[H ESC M` | recovered; `ctrl+p r` restarts the view; it is the crash test's trigger |
| #1013 shrinking drops the bottom rows | the cursor row is lost instead of scrolled into history | golden marked known-bug |
| #975 a wide rune with one column left is dropped (closed upstream, still in v0.1.0) | CJK/emoji vanish at the right margin | golden marked known-bug |
| #961 `SendKey` drops modified arrows | not hit: `EncodeKey` is our own | — |
| `Scrollback()` returns the main screen's history on the alt screen (its doc says nil) | scrolling back in vim or less would show shell history | `Line`/`ScrollbackLen` return none on the alt screen |
| #947 the alt screen keeps its own hidden scrollback | memory only | not handled |
| `Read` and `Close` race on an unsynchronized flag | data race under `-race` | `Close` closes the reply pipe instead |
| replies go into a synchronous pipe | a query blocks `Write` until read | a goroutine drains it into the session's input queue |
| #1039 graphemes split across writes | a cluster split across PTY reads breaks | not handled |
| #973 4 MiB parser buffer per emulator | memory per pane | not handled |
