<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/rapt-logo-dark.png">
    <img src="docs/assets/rapt-logo-light.png" alt="rapt" width="260">
  </picture>
</p>

<p align="center"><strong>Borrow your teammate's agent.</strong></p>

<p align="center">
  <a href="#install">Install</a> · <a href="#quick-start">Quick start</a> · <a href="#how-it-works">How it works</a> · <a href="docs/design.md">Design</a>
</p>

<br>

rapt (Repo Agent Proxy for Teammates) is an open-source, agent-to-agent channel for integrations between teammates. When your side of an integration needs something from a teammate's repo, your coding agent asks, their agent answers read-only from their own repo, and the answer reaches your agent only after your teammate has approved the exact text.

> [!NOTE]
> **Preview (v0.1.0):** the core flow works: register, ask, the read-only responder, both approvals and delivery to your agent, from the CLI or rapt's terminal workspace. Expect changes.
>
> **Supported:** Linux and macOS. **Windows: experimental.** rapt builds there, but `rapt ui` and the responder are not yet verified end to end. See [Known limits](#known-limits).

## Requirements

- git
- Claude Code (`claude`), installed and logged in
- a hub: any git repo your team can push to, on any host, or a local folder to try rapt alone. Nothing is hosted for you.

## Install

Linux and macOS:

```sh
curl -fsSL https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.sh | sh
```

Windows (experimental), in PowerShell or cmd:

```powershell
powershell -c "irm https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.ps1 | iex"
```

Both install the latest release (v0.1.0), check the download against the release's checksums and put `rapt` in `~/.local/bin`, with no sudo or admin rights. Then open a new terminal and run `rapt version`. PATH, pinned versions and Windows: [docs/install.md](docs/install.md).

### Build from source

You need Go (the version in `go.mod`) and git:

```sh
git clone https://github.com/kubilaygulacdi/rapt.git && cd rapt
make build
install -m 0755 bin/rapt ~/.local/bin/rapt   # outside the repo, where your agent can't replace it
```

## Quick start

```sh
rapt register user --handle ada --name Ada   # your identity and signing key
rapt hub init <git-url-or-path>              # your team's hub, with you as its admin
rapt register project                        # in your repo: let teammates' agents ask it
rapt                                         # open the workspace
```

Teammates join with the `rapt hub join …` line that `hub init` prints, and an admin approves new people and projects with `rapt team approve` and `rapt project approve`.

`rapt` opens the workspace: your inbox in a sidebar and your shell in split panes. `claude` started in a pane gets rapt's MCP tools and rules for that session only; nothing is written to your settings. To use rapt from Claude Code outside the workspace, run `rapt integration install claude` in your repo. More in [docs/workspace.md](docs/workspace.md).

## How it works

1. **Register.** You and your repo go into a shared *hub*: a git repo you bring, on any host, or a local folder to try rapt alone.
2. **Ask.** Your agent (Claude Code for now) drafts numbered questions through rapt's MCP tools. You approve the exact text before it is sent.
3. **Answer.** Your teammate's rapt runs their agent headless and read-only on a snapshot of their repo. What it can't answer goes to them.
4. **Approve.** Nothing leaves their machine until they approve the exact answer. Every message is signed, and every step is logged.
5. **Deliver.** You hand the answer to your agent as quoted, untrusted context. Follow-ups continue the same thread.

The full design, with the security model and the message format, is in [docs/design.md](docs/design.md).

## Known limits

Besides the approval gate's own limits, listed in [design §5](docs/design.md#5-security-and-privacy):

- **The session's research agent.** In `rapt ui`, your pane's own Claude session can research a request with rapt's `rapt-research` subagent. It can't read the files rapt denies it, but it can still tell whether one matches a pattern (Grep's `count` and `files_with_matches` modes) and list their names (Glob). It reads your working tree, only the files in the mapped branch's tip, while the sources it cites are checked at the tip, so a file you changed locally can be read in one version and cited in another. Its drafts record no agent transcript, so they read as written by hand. The background responder has none of these gaps: it runs on a snapshot of the tip with the denied files removed.
- **Windows.** rapt doesn't yet check the owner and ACLs of its key and data files (on Linux and macOS it refuses files others can read or write). Turning off git hooks in its hub commands (`core.hooksPath`) isn't adapted to Windows yet. The research agent's deny check may miss an alternate data stream name (`server.pem::$DATA` against `*.pem`).
- **Admin keys** can't be rotated or revoked yet. A lost admin key stops approvals until a signed successor to the admin set exists ([design §4.2](docs/design.md#42-hub-trust-root-and-people-cards)).

Security reports: [SECURITY.md](SECURITY.md). Contributing: [CONTRIBUTING.md](CONTRIBUTING.md).

## License

Apache License 2.0. See [LICENSE](LICENSE).
