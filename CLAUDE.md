# rapt

rapt (Repo Agent Proxy for Teammates: "Borrow your teammate's agent.") is an agent-to-agent channel for integrations between people on the same team or company. A person registers themselves and their repo (`rapt register user`, `rapt register project`). When my side of an integration needs something from a teammate's side, my agent asks, their agent answers from their own repo, any question it can't answer goes to the teammate in the rapt terminal UI, and only after the teammate approves does the answer come back to my agent as context.

Status: public preview, v0.1.0. The core flow and the pane workspace work on Linux and macOS; Windows is experimental. The design is `docs/design.md`; the README lists the known limits.

## Open source
- rapt is a generic open-source project under Apache-2.0. The repo is public (preview since v0.1.0); outside reports and contributions follow `SECURITY.md` and `CONTRIBUTING.md`.
- Everything is public. No company names, work-project names, hosts, IPs or personal paths in code, docs, tests, fixtures, branch names, commits or PRs. Use generic examples (Ada/Bora, `checkout-web`/`core-api`, `example.com`).
- Users bring their own hub repo on any git host; nothing is hosted for them.
- Installing and setting up rapt must stay easy for anyone: it must work right after install with no extra system packages or system changes, one command per step, no hand-editing of config files. Optional hardening is detected and explained with exact copy-paste commands, never required. rapt never runs sudo itself.

## How we work
- The owner talks to the TL (a Claude session). The TL opens one agent per task in its own git worktree and gives it a brief.
- Branches: `dev` = integration and default branch; `main` = stable release. Branch off `dev` (`feat/…`, `fix/…`, `chore/…`), open the PR into `dev`. Never push to `dev` or `main` directly.
- The TL reviews the PR and merges it into `dev` (squash). PRs touching the high-stakes areas also get an independent fresh-context review:
  - identity, registration and tokens
  - the approval gate: anything that sends repo content or answers to another person
  - secrets and the stored data
- The owner checks `dev`; `dev` → `main` only with the owner's explicit OK.
- Nothing is implemented without the owner's go for that item. Never change UI or behaviour the owner has already seen without asking.
- Agents may message each other directly. Scope changes and owner decisions go through the TL.
- When done, end your turn with a short report: what changed, PR link, how you verified it, what the owner must do, open questions. Durable knowledge goes into the area README, not a diary.
- The repo is on the owner's personal GitHub account. Run `gh` as that account: `GH_TOKEN=$(gh auth token -u kubilaygulacdi) gh pr create --base dev …`. Never `gh auth switch`.

## Code
- Go 1.27 (`go.mod`), module `github.com/kubilaygulacdi/rapt`. Linux, macOS and Windows.
- Layout: `cmd/rapt` holds only `main`; everything else lives in `internal/` (`cli` the command tree, with `rapt ui`'s per-workspace `claude` shim (on Windows the rapt binary itself as `claude.exe`), which also gives that claude `rapt wake`'s hooks and the `rapt-research` subagent, `config` path resolution, `envvar` environment lists with names compared as the OS does (case-insensitively on Windows), `version` build info, `message` the message format and `Hidden`, the one rule for which characters a terminal shows as written (the gate, the responder and project cards all use it), `identity` keys and signatures, `hub` the git transport, `registry` people and project cards, `harness` the agent CLI adapter, `proctree` stopping a command with all it started (a process group on Unix, a job object on Windows), `responder` the read-only responder with the repo policy and the local project mapping, `flow` ask/reply drafts, the approval gate, the checked inbox and a person's short view of a message (`Summary`, one line per question or answer, the rest counted, shared by the thread view's `Brief` and a gate's short view under `Ask`, its lines with a scanner flag shown in full first), `drafts` and `audit` local state, `delivery` the answers delivered to my agent, by the deliver gate (`Deliver`) or, unflagged, to my session waiting for them (`Arrive`), `mcp` the MCP server for the requester's agent, plus, in `rapt mcp --research` (rapt ui's claude only), `rapt_request`, `rapt_draft_answer` and `rapt_draft_status` for the owner's `rapt-research` subagent, `integration` the install into Claude Code: settings merge, deny and sandbox rules, MCP and skill registration, `safefs` shared file-system checks, `wake` waking a `rapt ui` pane's own Claude session: `rapt wake`'s per-pane lock and queue in the workspace's shim directory, its fixed wake text, and the guard that keeps the `rapt-research` subagent inside the project, `scan` the secret and PII scanner, `term` the pane engine: PTY session (`creack/pty` on Unix, ConPTY in a job object on Windows), VT emulator, key encoding, the foreground job's argv, `tui/pane` the Bubble Tea pane component, `tui/app` the workspace shell of `rapt ui`: layout, tabs, splits, keymap, mouse routing and drag-to-copy, and the sidebar slot, which widens beside the panes while the inbox shows a thread or a gate screen, `tui/inbox` the inbox TUI: the ASKED and FOR ME sidebar, one line per thread with a status glyph, that syncs by itself, thread view with buttons, background agents on incoming requests shown on the request's row with their live transcripts, a new request handed by itself to the owner's own claude pane of its project (`Deps.Route`, "in your session") or else to an agent, and an arriving answer handed back to the session that asked (`Deps.Answer`), approve and deliver screens). Add a package when a slice needs it, not before.
- CLI: stdlib `flag` plus the small command tree in `internal/cli`, one constructor per command. Commands use `Env` (stdout, stderr, getenv, environ, stdin, is-terminal, getwd), never the real process state, so tests can fake it. Exit 0 ok, 1 error, 2 usage.
- Run `make check` (gofmt, `go vet`, `go test -race`) before every PR. CI (`.github/workflows/ci.yml`) runs the same: PRs on Linux and Windows, macOS after a merge into `dev` (or on demand via workflow_dispatch), plus one job that cross-builds every target. On Windows there is no `make`: run `gofmt -l .` (must print nothing), `go vet ./...` and `go test ./...`.
- Line endings are LF everywhere (`.gitattributes`).
- Tests are table-driven and sit next to the code. They never touch the real home: use `t.TempDir()` or `RAPT_HOME`.
- Wrap errors with `%w` and say what failed (`fmt.Errorf("read hub.json: %w", err)`).
- No new dependencies without asking the TL.
- Resolving paths creates nothing; whoever writes first creates directories 0700 and files 0600.
