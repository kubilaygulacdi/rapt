<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/rapt-logo-dark.png">
    <img src="docs/assets/rapt-logo-light.png" alt="rapt" width="280">
  </picture>
</p>

<p align="center"><strong>Borrow your teammate's agent.</strong></p>

<p align="center">
  Build integrations together across repos with agents.<br>
  Ask a teammate’s agent about their code. You both approve what you send.
</p>

<p align="center">
  <a href="#install">Install</a> · <a href="#quick-start">Quick start</a> · <a href="docs/workspace.md">Guide</a> · <a href="https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/docs/assets/rapt-demo.mp4">Demo (MP4)</a>
</p>

![Alex asks about refund events. Emma hands the question to Claude, reviews the reply and sends it back to Alex’s session.](docs/assets/rapt-demo.gif)

## Install

You’ll need Git. On Linux or macOS, run this from your repo.

```sh
curl -fsSL https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.sh | sh
```

[Windows (experimental)](docs/install.md#one-line-install) · [Build from source](docs/install.md#build-from-source) · [Upgrade from v0.1.x](docs/install.md#upgrading-from-v01x)

## Try it solo

After installation, you can skip setup with Ctrl+C and run [`rapt demo`](docs/install.md#try-the-demo) in a terminal with mouse support. Try both sides of the refund exchange with sample drafts. No account needed. The demo uses a temporary local hub and removes it on exit.

## Quick start

1. Sign in to Claude Code. Follow the installer prompts or run `rapt setup` to register your repo and join a shared Git hub.
2. Run `rapt` in your repo, then start `claude` in a workspace pane.
3. Ask Claude a question about a teammate’s project.

> Ask Emma via rapt which refund events we can use to stop polling.

Use `rapt setup` to [manage your team and repos](docs/install.md#team-setup) or `rapt update` to get the [latest release](https://github.com/kubilaygulacdi/rapt/releases/latest). When a newer one is out, rapt [asks as you open it](docs/install.md#when-a-newer-release-is-out).

## How it works

Review Claude’s draft under **NEEDS YOU** in rapt’s inbox. Choose **Approve** and click **Yes** to send it.

Emma opens the question under **NEEDS YOU** and chooses **Give to agent**. Claude reads it, says what it asks and, once Emma says how to go on, checks the API code and drafts a reply for her to approve.

Each document has a number between the two of you: `Emma #7`. Tell Claude “read Emma’s 7”.

The signed reply goes back to **your original Claude session**. If the scanner flags it or your session is unavailable, the reply waits in your inbox.

## Known limits

rapt is in public preview. Everyone with hub access can read the threads. Approve messages in a terminal your agent can’t control.

<details>
<summary>Reply delivery, sandboxing and hub access</summary>

- **Replies** can reach your waiting session before you read them, and any Claude you ask to read a thread reads documents you may not have opened; the inbox then says `Agent read it`. The scanner checks for secrets and personal data. It does not detect prompt injection. Flagged documents and those with hidden characters wait for you.
- **Sandboxing** depends on your system. Without it, scripts can read rapt’s data and your unencrypted signing key. Check with `rapt integration status`.
- **Hub access** lets anyone who can push disrupt sync or flood a registry entry. Compare the hub head with a teammate when joining. Admin key rotation, revocation and recovery are still pending.
- **Windows** has limited file permission checks and Git hook protection. The workspace is experimental there.

[Security model](docs/design.md#5-security-and-privacy) · [Hub trust](docs/design.md#42-hub-trust-root-and-people-cards)

</details>

---

[Design](docs/design.md) · [Contributing](CONTRIBUTING.md) · [Report a vulnerability](SECURITY.md) · [Apache 2.0](LICENSE)
