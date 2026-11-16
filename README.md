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
install -m 0755 bin/poke ~/.local/bin/poke   # outside the repo: install refuses a binary your agent could replace
poke register user --handle ada --name Ada
poke hub init <git-url-or-path>     # or join a teammate's: poke hub join --admin-fingerprint <fp> <git-url>
poke integration install --dry-run claude   # shows what it would change in Claude Code
poke integration install claude             # MCP server, skill, deny rules and sandbox
poke integration status
```

`install` registers poke's MCP server and skill for Claude Code and keeps your agent out of poke's own files (your signing key among them) with deny rules and Claude Code's sandbox. It merges only its own entries into your settings, after you type `yes`, and `poke integration uninstall claude` removes exactly them. It also turns on `sandbox.failIfUnavailable`, so Claude Code refuses to start where its sandbox can't; `status` starts the sandbox to check, and on Ubuntu, where AppArmor blocks bubblewrap by default, prints the fix from Claude Code's docs. `status` also says what Claude Code does not enforce.

## License

Apache License 2.0. See [LICENSE](LICENSE).
