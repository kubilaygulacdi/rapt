# rapt — Repo Agent Proxy for Teammates

**Borrow your teammate's agent.**

rapt is an open-source, agent-to-agent channel for integrations between teammates. When your side of an integration needs something from a teammate's repo, you ask their side. Your coding agent drafts the questions, their agent answers read-only from their own repo, and the answer reaches your agent only after they have approved the exact text.

## Status

Pre-alpha. The design is done ([docs/design.md](docs/design.md)), and implementation in Go is starting. Nothing is usable yet.

## Install

Linux and macOS:

```sh
curl -fsSL https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.sh | sh
```

Windows, in PowerShell or cmd:

```powershell
powershell -c "irm https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.ps1 | iex"
```

Both download the latest release for your system from GitHub Releases, check it against the release's checksums and put `rapt` in `~/.local/bin` (`%USERPROFILE%\.local\bin` on Windows, where Claude Code's installer puts `claude`). They need no sudo or admin rights. If the folder isn't on your PATH, `install.sh` prints the line that adds it and `install.ps1` adds it to your user PATH; then open a new terminal and run `rapt version`. For a given release, set `RAPT_VERSION` (`curl … | RAPT_VERSION=v0.1.0 sh`, or `$env:RAPT_VERSION = 'v0.1.0'` in PowerShell).

### Build from source

You need Go (the version in `go.mod`) and git. On Linux and macOS:

```sh
make build
install -m 0755 bin/rapt ~/.local/bin/rapt   # outside the repo, where your agent can't replace it
```

On Windows there is no `make`; in PowerShell:

```powershell
go build -o bin\rapt.exe .\cmd\rapt
New-Item -ItemType Directory -Force "$env:USERPROFILE\.local\bin"
Copy-Item bin\rapt.exe "$env:USERPROFILE\.local\bin\"
```

`make check` runs `gofmt`, `go vet` and the tests with the race detector, like CI does. On Windows, run `gofmt -l .` (it must print nothing), `go vet ./...` and `go test ./...`.

## How it works

- **Register.** `rapt register user` and `rapt register project` record you and your repo in a shared *hub*. The hub is a git repo you bring, on any host, or a local folder for trying rapt alone.
- **Ask.** Your agent (Claude Code first) drafts a request with numbered questions through rapt's MCP tools. You approve the exact text before it is sent.
- **Answer.** Your teammate's rapt runs their agent headless and read-only on a snapshot of their repo. Questions it can't answer go to them in the rapt terminal UI.
- **Approve.** Nothing leaves their machine until they have seen and approved the exact answer. Every message is signed and every step is logged.
- **Deliver.** You hand the answer to your agent as quoted, untrusted context. Follow-ups continue the same thread.

rapt runs as a terminal workspace: your agents run in panes, with the inbox and approvals beside them.

## Quick start

```sh
rapt register user --handle ada --name Ada
rapt hub init <git-url-or-path>     # or join a teammate's: rapt hub join --admin-fingerprint <fp> <git-url>
rapt                                 # the workspace: your shell in panes, claude there with rapt's tools and rules
```

`rapt` (or `rapt ui`) opens the workspace: your inbox in a sidebar and your shell in split panes, to use as any terminal. Click to focus; drag over text to copy it (Shift+drag where the program in the pane uses the mouse, as claude does). `claude` typed in a pane gets rapt's MCP tools and keeps the agent out of rapt's own files (your signing key among them) for that session, with Claude Code's deny rules and its sandbox. It writes no settings file and changes no shell file: a directory of rapt's goes first on the panes' PATH, and its `claude` runs yours with rapt's flags. The sandbox is used automatically when it is available: always on macOS, and on Linux when bubblewrap works. Where it isn't, rapt still works, says so in one line, and `rapt integration status` explains what that means and shows an optional fix for your system.

To use rapt from Claude outside `rapt ui`, install it for the repo you are in (`--scope user` for every Claude Code session):

```sh
rapt integration install --dry-run claude   # shows what it would change
rapt integration install claude             # MCP server, skill, deny rules and sandbox settings
rapt integration status
```

`install` merges only its own entries into your settings, after you type `yes`, and `rapt integration uninstall claude` removes exactly them.

## License

Apache License 2.0. See [LICENSE](LICENSE).
