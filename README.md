# poke

poke is an open-source, agent-to-agent channel for integrations between teammates. When your side of an integration needs something from a teammate's repo, you poke them. Your coding agent drafts the questions, their agent answers read-only from their own repo, and the answer reaches your agent only after they have approved the exact text.

`poke` is a working name and may change before the first public release.

## Status

Pre-alpha. The design is done ([docs/design.md](docs/design.md)), and implementation in Go is starting. Nothing is usable yet.

## How it works

- **Register.** `poke register user` and `poke register project` record you and your repo in a shared *hub*. The hub is a git repo you bring, on any host, or a local folder for trying poke alone.
- **Ask.** Your agent (Claude Code first) drafts a request with numbered questions through poke's MCP tools. You approve the exact text before it is sent.
- **Answer.** Your teammate's poke runs their agent headless and read-only on a snapshot of their repo. Questions it can't answer go to them in the poke terminal UI.
- **Approve.** Nothing leaves their machine until they have seen and approved the exact answer. Every message is signed and every step is logged.
- **Deliver.** You hand the answer to your agent as quoted, untrusted context. Follow-ups continue the same thread.

poke runs as a terminal workspace: your agents run in panes, with the inbox and approvals beside them.

## Build from source

You need Go (the version in `go.mod`) and `make`.

```sh
make build
./bin/poke version
```

`make check` runs `gofmt`, `go vet` and the tests with the race detector, like CI does.

## Quick start

```sh
install -m 0755 bin/poke ~/.local/bin/poke   # outside the repo, where your agent can't replace it
poke register user --handle ada --name Ada
poke hub init <git-url-or-path>     # or join a teammate's: poke hub join --admin-fingerprint <fp> <git-url>
poke ui                              # the workspace: Claude panes with poke's tools and rules, nothing to install
```

`poke ui` gives each Claude pane poke's MCP tools and keeps the agent out of poke's own files (your signing key among them) for that session, with Claude Code's deny rules and its sandbox. It writes no settings file. The sandbox is used automatically when it is available: always on macOS, and on Linux when bubblewrap works. Where it isn't, poke still works, says so in one line, and `poke integration status` explains what that means and shows an optional fix for your system.

To use poke from Claude outside `poke ui`, install it for the repo you are in (`--scope user` for every Claude Code session):

```sh
poke integration install --dry-run claude   # shows what it would change
poke integration install claude             # MCP server, skill, deny rules and sandbox settings
poke integration status
```

`install` merges only its own entries into your settings, after you type `yes`, and `poke integration uninstall claude` removes exactly them.

## License

Apache License 2.0. See [LICENSE](LICENSE).
