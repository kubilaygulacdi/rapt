# internal/term: the pane engine

A child process on a PTY (`creack/pty` on Unix, ConPTY on Windows) whose
output feeds a VT emulator, plus the encoding of Bubble Tea keys, mouse and
paste into the bytes the child expects. The UI component is
`internal/tui/pane`.

- `Emulator` is the only engine-facing type. `NewVT` backs it with
  `charmbracelet/x/vt` v0.1.0; a `go-libghostty` backend would implement the
  same interface.
- `Session` owns the PTY: a read loop pumps output into the emulator, a write
  loop sends queued input (keys and the emulator's query replies, in order),
  and `Resize` resizes the emulator first, then the PTY.
- The PTY is a small interface (`ptyChild`: read, write, resize, wait,
  hangup, kill, close), so `Session`'s close order, exit status and resize
  plumbing are the same code on every OS and tested with a fake.
  `Session.Close` stops the input, hangs up, waits two seconds for the child,
  kills it if it is still there, then releases the rest. `pty_unix.go` is
  `creack/pty`: hangup closes the master and sends SIGHUP, kill is SIGKILL.
  `Size` is the terminal's size (`pty.Getsize`; the console's on Windows).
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
  before the environment). Windows has neither process groups nor job
  control, so there it is the pane's whole process tree (below). `rapt ui`
  uses it to see a claude running without rapt's rules; a later slice
  finds the person's agent with it.

## Windows

`pty_windows.go` runs the child on a pseudo-console through
`charmbracelet/x/conpty` v0.2.0 (MIT, needs only `x/sys`). Windows 10 1809 or
later.

- **A job per pane.** The child starts suspended, goes into a job object with
  `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`, then resumes, so nothing it starts
  escapes the job. conpty's `Spawn` closes the thread handle, so the thread is
  found with a Toolhelp snapshot. The job and the resume are
  `internal/proctree`'s, which runs the responder's claude and git the same
  way. Closing the job (`Session.Close`, or rapt
  exiting, when Windows closes the handle) ends every process in it, also one
  in a console of its own that the hangup never reaches.
- **Pipes.** conpty's `Close` closes its pipe handles even while a `Read` is
  blocked on them, so rapt reads and writes through duplicates it owns as
  `os.File`s and closes them last.
- **Wait** is `WaitForSingleObject` on the process handle, then
  `GetExitCodeProcess`; a non-zero code reads `exit status N`, as on Unix.
- **Hangup** is `ClosePseudoConsole`, which sends the console's processes
  `CTRL_CLOSE_EVENT`. Before Windows 11 24H2 it waits until the console's last
  output is read, so it never runs on the read loop's goroutine and the read
  loop keeps reading meanwhile. **Kill** is `TerminateJobObject`.
- The output does not end when the child exits: the console lives until the
  hangup. `Done` still closes when the child exits.
- conpty looks a bare program name up only in the working directory, so
  `startPTY` looks it up on PATH first, as `exec.Command` does.
- **Size** reads the console's window from `CONOUT$`
  (`GetConsoleScreenBufferInfo`): stdin is the console's input, which has no
  size.
- Windows 10's ConPTY may not pass a child's mouse modes on, so claude's mouse
  may not work in a pane there. Windows 11 is fine.
- **Foreground** (`fg_windows.go`) is every process the child started,
  directly or not: a Toolhelp snapshot gives each process's parent PID, and
  the walk goes down from the child, whose PID and creation time `start`
  keeps. A process created before its parent holds a reused PID and is left
  out, as is one that has exited. Each process is opened with
  `PROCESS_QUERY_LIMITED_INFORMATION` for its creation time
  (`Proc.Started`), its executable (`QueryFullProcessImageName`) and its
  argv: `NtQueryInformationProcess(ProcessCommandLineInformation)` (Windows
  8.1+, no read of the process's memory), split by `CommandLineToArgvW`.
  `Env` is nil: Windows has no documented way to read another process's
  environment, so `rapt ui` tells a claude with rapt's rules by its parent,
  the shim's `claude.exe` (`Proc.PID`, `Parent`). Not seen: a process whose
  parent exited before the walk (the chain to it is gone).

## Tests

- `session_test.go` runs everywhere: a fake PTY drives the close order, the
  exit status and the resize plumbing, plus the emulator tests.
  `session_unix_test.go` runs real shells on a PTY. `pty_windows_test.go`
  runs `cmd` and PowerShell on a pseudo-console: output, input and exit code,
  resize, and Close ending the shell, its children and what a finished shell
  left behind. `fg_windows_test.go` finds a grandchild in the pane's tree,
  with its parent, argv and creation time.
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
| x/ansi (v0.11.9, also v0.12.0) reads a UTF-8 byte inside an OSC, DCS, SOS, PM or APC as a C1 control: 0x9C (in `✳`) ends the string as ST | the rest of Claude Code's window title is printed where its cursor sits, into the input line and dialogs | `strFilter` before x/vt turns each non-ASCII rune inside a control string into `?` (rapt reads nothing from them; ASCII payloads such as OSC 52 and OSC 8 pass as they are); a lone 0x9C still ends the string; text outside strings is untouched |
| #1039 graphemes split across writes | a cluster split across PTY reads breaks | not handled |
| #973 4 MiB parser buffer per emulator | memory per pane | not handled |
