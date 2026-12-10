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

rapt (Repo Agent Proxy for Teammates) is an open-source, agent-to-agent channel for integrations between teammates. When your side of an integration needs something from a teammate's repo, you tell your coding agent "ask Bora about the refund webhook": it writes a document from what you settled together, you approve the exact text, and it goes to Bora. Bora gives it to their own agent, which works on it in their repo and writes a reply; once Bora approves it, the reply comes back to your agent, which carries on with the work.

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

The installer then runs `rapt setup` in your terminal (or run it yourself). It walks you through setup, one screen per step: connect rapt to Claude Code (if it is installed: rapt's MCP tools, `/rapt` and rules that keep the agent's file tools out of rapt's files, for every session; it leaves Claude Code's sandbox as your settings have it), your name and the nick rapt makes of it, your team's hub (start one, or paste the join line your admin sent you), and the repo you are in (if you joined, it waits with you until your admin approves you, then it; nothing more to run). Each screen shows its choices as a list and says its keys at the bottom; Ctrl+C stops, and `rapt setup` goes on from there. Then `cd` into your repo and run `claude`, or run `rapt` for the workspace. Run `rapt setup` again any time to see what is set up and your repos, add a repo, change your name, and, as the hub's admin, approve teammates and their projects.

Update: `rapt update`. It takes the latest release from the same place, checks it the same way and replaces the `rapt` you run, then, in a terminal, asks whether to update rapt in Claude Code if the release changes it there. `rapt ui` and `rapt setup` say when a newer release is out (one check a day; `RAPT_NO_UPDATE_CHECK=1` turns it off).

In Claude Code, `/rapt` says what is set up, and you can ask your agent to add a repo ("add this repo to rapt", "add ~/code/core-api to rapt"): rapt asks you in a form of its own, and only your Accept adds it (as the hub's admin, your Accept also approves your own repo when no one else claims it). Setting rapt up and approving people and their projects stay in your terminal.

### Build from source

You need Go (the version in `go.mod`) and git:

```sh
git clone https://github.com/kubilaygulacdi/rapt.git && cd rapt
make build
install -m 0755 bin/rapt ~/.local/bin/rapt   # outside the repo, where your agent can't replace it
```

## Quick start

`rapt setup` does this for you, step by step. By hand (`--handle` is your nick):

```sh
rapt register user --handle ada --name Ada   # your identity and signing key
rapt hub init <git-url-or-path>              # your team's hub, with you as its admin
rapt register project                        # in your repo: let teammates' agents ask it
rapt                                         # open the workspace
```

Teammates join with the `rapt hub join …` line that `hub init` prints, and an admin approves new people and projects with `rapt team approve` and `rapt project approve`.

`rapt` opens the workspace: your inbox in a sidebar and your shell in split panes. `claude` started in a pane gets rapt's MCP tools, rules and Claude Code's sandbox for that session only; nothing is written to your settings. rapt never turns the sandbox on for your other Claude Code sessions (if an earlier rapt did, the next `rapt setup` takes out what it added). To use rapt from Claude Code outside the workspace, run `rapt integration install claude` in your repo. More in [docs/workspace.md](docs/workspace.md).

## How it works

1. **Register.** You and your repo go into a shared *hub*: a git repo you bring, on any host, or a local folder to try rapt alone.
2. **Send.** In your Claude Code session, say "ask Bora …" or "send this to core-api". Your agent writes one self-contained document (what changes, the exact fields and contracts, what you ask, the open questions) and drafts it through rapt's MCP tools. You read it in rapt's inbox and approve the exact text; nothing is sent before.
3. **Receive.** It lands in your teammate's inbox. Nothing runs on it by itself: they read it, and choose **Give to agent** to hand it to their own Claude, which checks it against their code and works on it with them.
4. **Reply.** Their agent drafts a reply in the same thread; they approve it. Every message is signed, and every step is logged.
5. **Back to you.** In `rapt ui`, the reply goes straight to the Claude session that wrote your document, framed as another person's text, and it carries on with the work; one the scanner flags waits for you to read it first. A thread holds any number of documents each way.

Older threads of numbered questions, answered by a read-only research agent on your teammate's side, still work for now; new work uses documents.

The full design, with the security model and the message format, is in [docs/design.md](docs/design.md).

## Known limits

rapt is a preview. The full lists, with the reasons, are in [design §5](docs/design.md#5-security-and-privacy). In short:

- **Replies reach a waiting session unread.** In `rapt ui`, a reply to your document goes into the `claude` session that wrote it, if that session still waits for rapt, as it arrives, framed as another person's text; an answer to a question thread goes the same way. Only if the scanner flags it (it looks for secrets and personal data, not prompt injection), or it holds characters a terminal does not show, does it wait for you. A teammate's new document never reaches an agent until you give it.
- **What a teammate's agent can see of your repo:** the mapped branch's last commit, and, while your folder is checked out on that branch, what is on disk over it: changed tracked files, untracked files git doesn't ignore, ignored files named `*.md`, and ignored files your committed `.rapt/include` names (same syntax as `.rapt/deny`). Never `.env` files, keys and the other built-in secret paths, what the committed `.rapt/deny` names, `.git`, submodules or nested repos, symlinks, files over 4 MiB, changed files with another hard link, more than 64 MiB from the folder in all, nor the decrypted bytes of a git-crypt, transcrypt or LFS file (the committed blob instead). On another branch it reads the commit only. Your folder is never written.
- **The session's research agent** (`rapt-research`, in `rapt ui`) reads your folder itself, guarded to the same set; a file the snapshot takes from the commit (one with a filter, or over 4 MiB) it may not read. Glob can still list the names of other files (Grep of a directory is refused unless it may read every file there), and its `.git` check is literal. Its drafts carry no `agent:` field. Managed settings that turn off hooks turn off its guard too. The background responder reads a snapshot and has none of these gaps; with git older than 2.40, its `export-ignore` comes from the commit's root `.gitattributes` only, and its transcript says so.
- **Without Claude Code's sandbox** (outside `rapt ui`'s panes, where rapt doesn't turn it on; bubblewrap missing or blocked on Linux; always on native Windows), a script your agent runs can read your signing key, an unencrypted file, and rapt's data; rapt's deny rules stop only Claude Code's file tools and the file commands it recognizes, and Claude Code's permission prompt is the guard left. `rapt integration status` says what holds on your system.
- **The approve dialog in Claude Code** (on by default in `rapt ui` on Linux and macOS; `rapt experiment off claude-gate` turns it off): without the sandbox, the guard is Claude Code's permission prompt, in the workspace and in Claude Code alike It stays closed while a hook could answer it in your place: an `Elicitation` hook, or a plugin's hook module (a "mod") that handles `classic.Elicitation`, a pattern such as `classic.*`, or one rapt can't read. rapt reads a mod with `claude plugin validate`, which doesn't run it; a mod that only draws or watches (a live panel) keeps the dialog open. Then the draft's approve screen opens in rapt's inbox by itself, and `rapt integration status` names the plugin or file. rapt trusts the plugins you install: their code runs as you, outside any sandbox, and could read rapt's key and send without any dialog, so the check guards only against settings that would answer the dialog for you, not against a plugin's own code.
- **Windows.** rapt creates its key file with an ACL for you alone and refuses one that another account can open, but doesn't yet check the owner and ACLs of its other config and data files (on Linux and macOS it refuses files others can read or write). Turning off git hooks in its hub commands (`core.hooksPath`) isn't adapted to Windows yet.
- **The hub trusts everyone who can push to it.** A pusher can make every member download and keep junk for good (within the git host's push limits), and can flood one person's or project's card with 257 files, which then has no card until admin tooling exists; rapt refuses a file where a folder must be, which stops every member's sync until an admin sets the hub's `main` back. A fresh `hub join` trusts the history the remote serves; compare the `head` it prints with a teammate's `rapt hub status`.
- **Admin tooling** is not done yet: admin keys can't be rotated or revoked, and there is no admin recovery of a project or a flooded thread. It is planned for a later release ([design §4.2](docs/design.md#42-hub-trust-root-and-people-cards)).

Security reports: [SECURITY.md](SECURITY.md). Contributing: [CONTRIBUTING.md](CONTRIBUTING.md).

## License

Apache License 2.0. See [LICENSE](LICENSE).
