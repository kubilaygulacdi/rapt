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

## License

Apache License 2.0. See [LICENSE](LICENSE).
