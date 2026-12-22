# Installing rapt

One line installs the [latest release](https://github.com/kubilaygulacdi/rapt/releases/latest). You can also [build from source](#build-from-source).

## One-line install

Linux and macOS:

```sh
curl -fsSL https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.sh | sh
```

Windows, in PowerShell or cmd:

```powershell
powershell -c "irm https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.ps1 | iex"
```

Both download the latest release for your system from GitHub Releases, check it against the release's checksums and put `rapt` in `~/.local/bin` (`%USERPROFILE%\.local\bin` on Windows, where Claude Code's installer puts `claude`). They need no sudo or admin rights.

If the folder isn't on your PATH, `install.sh` prints the line that adds it for your shell, and `install.ps1` adds it to your user PATH. Then open a new terminal and run `rapt version`.

For a given release, set `RAPT_VERSION`: `curl … | RAPT_VERSION=v0.2.0 sh`, or `$env:RAPT_VERSION = 'v0.2.0'` in PowerShell.

At the end, on a terminal, both run `rapt setup`, which walks you through setup one screen per step (`install.sh` reads your keys from `/dev/tty`, so this works under `curl … | sh` too). To leave it out, set `RAPT_NO_SETUP=1` (`curl … | RAPT_NO_SETUP=1 sh`, or `$env:RAPT_NO_SETUP = '1'`), and run `rapt setup` yourself later.

## Try the demo

To go straight to the local demo on Linux or macOS, skip the setup wizard for this install.

```sh
curl -fsSL https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.sh | RAPT_NO_SETUP=1 sh
rapt demo
```

If the installer prints PATH instructions, follow them before running `rapt demo`. You can also press Ctrl+C in setup and run the demo from a new terminal.

With Git and a mouse-enabled terminal, you can try both inboxes without a Claude Code login. The local demo uses prepared drafts. The [recorded walkthrough](../README.md) shows live Claude Code sessions.

The inbox groups threads by what happens next for you: **NEEDS YOU**, **WAITING** and **WITH AGENT**. Each step starts with the thread **Refund events** under NEEDS YOU. The line at the bottom says what to press.

1. As Alex, press Enter to open the draft. Press `m`, choose **Approve** and click **Yes**. The thread moves to WAITING for Emma.
2. As Emma, open Alex's document and choose **Give to agent** from the same menu. The thread moves to WAITING, waiting for an agent to read it: in a live workspace it moves to WITH AGENT once Claude has read it. No agent runs in the demo, so it continues with a sample reply.
3. Review and approve the sample reply.
4. As Alex, read Emma's signed reply. It stays under NEEDS YOU because no Claude session is waiting for it. In a live workspace, a reply can go straight to the Claude session that drafted the document. Press `q` to exit.

The two identities, project repos and Git hub live in a temporary directory. Exiting the demo removes them. Your existing rapt setup stays separate.

## Team setup

Run `rapt setup` in your project directory. Connect Claude Code, choose your name and register your repo with a hub. Use a Git repo everyone on the team can push to, or a local folder for a solo trial.

- **Starting a team?** Create a hub and share the `rapt hub join …` line with your teammates. Run `rapt setup` again to approve new people and projects.
- **Joining a team?** Paste the join line into setup. Keep setup open while your admin approves you and your repo.

You can stop with Ctrl+C and resume with `rapt setup`. Run it again to add another repo or change your name. In Claude Code, `/rapt` shows your current setup.

<details>
<summary>Set up a new hub by hand</summary>

Run these commands from the repo you want to register. Replace the example name, handle and hub location with your own.

```sh
rapt register user --handle alex --name Alex
rapt hub init <git-url-or-path>
rapt register project
rapt
```

Use `rapt team approve` and `rapt project approve` to approve teammates and their projects.

</details>

## Upgrading from v0.1.x

**Coordinate the switch with everyone on the hub.** A v0.1.x client lists a new document as an invalid message path and can omit the entire thread from `rapt status`. If you see this, upgrade and reopen the inbox. The signed document is already on the hub. You can leave it there.

1. Before upgrading, finish any outstanding question threads you want to answer in the old format. Save the text of any unsent questions or follow-ups you plan to reuse.
2. In a regular terminal, run `rapt version`. On **v0.1.2**, run `rapt update`. On **v0.1.0 or v0.1.1**, repeat the [one-line install](#one-line-install). For a source build, rebuild from the new tag.
3. Choose **Update** when rapt offers to refresh its Claude Code integration. If you skipped that step, run `rapt setup`. If you installed the integration separately in a project, run `rapt integration install claude` there too. Restart rapt and Claude Code so they use the new tools.
4. Check that `rapt version` reports v0.2.0 or later on both sides. Run `rapt hub status` to check your existing hub. Your keys, membership and project registrations stay in place.
5. Ask Claude to draft a document for a teammate. Review and approve it under **NEEDS YOU** in rapt's inbox. The recipient opens it and chooses **Give to agent**. [Follow the exchange](workspace.md#exchanging-documents).

### What happens to earlier work

- Existing threads stay readable. You can still deliver an incoming answer and approve or delete a saved answer draft. Keep `agent-notes/` in the data directory until those drafts are resolved.
- A request or follow-up from an earlier version is read-only. Start a new document thread to continue the discussion. An unsent question or follow-up draft cannot be approved. Reuse its text in a new document before deleting the old draft.
- `rapt ask`, `rapt reply` and `rapt followup` have been retired. Claude uses `rapt_draft_document` to start a thread or reply. `rapt known` still searches answers from older question threads.
- The background responder is gone. rapt ignores its old `.rapt/deny`, `.rapt/include` and `.rapt/rules.md` files and its `transcripts/` and `tmp/` data directories. You can leave them in place.

## Update

```sh
rapt update
```

It finds the latest release where the installer does (GitHub Releases, or `RAPT_DOWNLOAD_BASE`), checks the archive against the release's `checksums.txt`, and puts the new `rapt` next to the one you run, then renames it over it, with the same file mode. A rapt already running keeps working, as the old version. An open Claude Code session runs one: at its next use of a rapt tool Claude tells you that rapt was updated. Type `/mcp` there, choose **rapt**, then **Reconnect**: the session goes on with the new rapt (a new session has it anyway). Then, in a terminal, it runs the new rapt's "Update rapt in Claude Code?" screen if the release changes rapt's files there, and nothing else; without a terminal it says to run `rapt setup`. `rapt update --check` only says whether a newer release is out.

It refuses, with the command to use instead, when:

- this rapt is a dev build (`rapt version` says `dev`): build it again, or `rapt update --force` replaces it with the latest release;
- it sits where a package manager keeps its files (`/usr/bin`, Homebrew's Cellar, Nix, Scoop, …): update it with that manager, or install rapt for you alone with the one-line install (`--force` replaces it anyway);
- its folder isn't yours to write: rapt never uses sudo; the one-line install puts rapt in `~/.local/bin` instead;
- `RAPT_DOWNLOAD_BASE` is set and it runs without your terminal, as through an agent: another server's release replaces rapt only on your own word. In your terminal it shows the server and waits for you to type `yes` (not for a mirror on this machine).

### When a newer release is out

Opening the workspace (`rapt`, `rapt ui`) asks before it opens:

```text
╭─ Update rapt ────────────────────────────────────────────────────────────────╮
│ rapt v0.8.0 is out (you have v0.7.0)                                         │
│ Update now installs it, then opens rapt. Later opens rapt as it is and asks  │
│ again next time.                                                             │
│ You can also run 'rapt update' yourself.                                     │
│                                                                              │
│ ❯ Update now                                                                 │
│   Later                                                                      │
╰──────────────────────────────────────────────────────────────────────────────╯
```

**Update now** does what `rapt update` does, then opens the new rapt. If the update fails, or the server stops answering, rapt says why and opens as it is once you press Enter; Ctrl+C stops the update and leads there too. Where `rapt update` would refuse, as for a package manager's rapt, the screen says what to do instead, once per release. A key that isn't the question's own, or ↑ on **Update now**, moves the choice to **Later**, so a line typed for something else updates nothing, and a window too small for the whole question offers only **Later**. rapt never updates without your choice.

While rapt isn't updated, the workspace's status line says `rapt v0.8.0 is out: run 'rapt update'`, and so does one line in your terminal after the workspace closes.

If rapt is updated while the workspace is open, the workspace keeps running the old one, and its status line says `rapt was updated: quit and open it again for v0.8.0`. Nothing closes by itself: quit when your panes are done.

Each opening asks for the latest release once and waits for the answer at most 0.4 seconds. A later answer goes to the status line, the line after closing and the question at the next opening; a failed check says nothing. `rapt setup`'s screen and your agent's rapt tools also say when a newer release is out, checking at most once a day. Your agent is told that you run `rapt update` yourself, in your terminal. Nothing is sent but the request for the latest release, and the answer is kept in rapt's data directory (`update.json`, 0600). `RAPT_NO_UPDATE_CHECK=1` turns these checks off; a dev build never checks.

On Windows, `rapt update` takes the `.zip`, moves the running `rapt.exe` aside to `rapt.exe.old` (Windows can't replace a running program, but it can rename it) and puts the new one in its place; the next rapt run removes `rapt.exe.old`. After **Update now** the new rapt runs inside the old one until you quit, so `rapt.exe.old` stays until the run after that. Running `install.ps1` again still works too. Like the rest of Windows support, this is experimental.

## Build from source

You need Go (the version in `go.mod`) and git. On Linux and macOS:

```sh
git clone https://github.com/kubilaygulacdi/rapt.git && cd rapt
make build
install -m 0755 bin/rapt ~/.local/bin/rapt   # outside the repo, where your agent can't replace it
```

On Windows there is no `make`; in PowerShell:

```powershell
go build -o bin\rapt.exe .\cmd\rapt
New-Item -ItemType Directory -Force "$env:USERPROFILE\.local\bin"
Copy-Item bin\rapt.exe "$env:USERPROFILE\.local\bin\"
```

## Checks

`make check` runs `gofmt`, `go vet` and the tests with the race detector, like CI does. On Windows, run `gofmt -l .` (it must print nothing), `go vet ./...` and `go test ./...`.
