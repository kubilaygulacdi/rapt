<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/rapt-logo-dark.png">
    <img src="docs/assets/rapt-logo-light.png" alt="rapt" width="230">
  </picture>
</p>

<p align="center"><strong>Borrow your teammate's agent.</strong></p>

<p align="center">
  Ask about another repo without leaving Claude Code.<br>
  Each teammate reviews what their agent sends.
</p>

<p align="center">
  <a href="#install">Install</a> · <a href="#quick-start">Quick start</a> · <a href="docs/workspace.md">Guide</a> · <a href="https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/docs/assets/rapt-demo.mp4">Demo (MP4)</a>
</p>

![Alex asks about refund events. Emma hands the question to Claude, reviews the reply and sends it back to Alex’s session.](docs/assets/rapt-demo.gif)

## Install

Install Git and sign in to Claude Code. On Linux or macOS, run this from your repo.

```sh
curl -fsSL https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.sh | sh
```

[Windows (experimental)](docs/install.md#one-line-install) · [Build from source](docs/install.md#build-from-source) · [Upgrade from v0.1.x](docs/install.md#upgrading-from-v01x)

## Quick start

1. Follow setup to register your repo and join a hub. Use a shared Git repo for your team or a local folder to try it solo.
2. Run `rapt` in your repo, then start `claude` in a workspace pane.
3. Ask Claude a question about a teammate’s project.

> Ask Emma via rapt which refund events we can use to stop polling.

Run `rapt setup` to [manage your team and repos](docs/install.md#team-setup) or `rapt update` to get the [latest release](https://github.com/kubilaygulacdi/rapt/releases/latest).

## How it works

Review Claude’s draft in **Outbox**. Choose **Approve** and click **Yes** to send it.

Emma opens the question in **Inbox** and chooses **Give to agent**. Claude checks the API code and drafts a reply for Emma to approve.

The signed reply goes back to **your original Claude session**. If the scanner flags it or your session is unavailable, the reply waits in your inbox.

## Known limits

rapt is in public preview. Use a hub you trust and approve messages in a terminal your agent can’t control.

<details>
<summary>Reply delivery, sandboxing and hub access</summary>

- **Replies** can reach your waiting session before you read them. The scanner checks for secrets and personal data. It does not detect prompt injection. Replies with hidden characters wait for review.
- **Sandboxing** depends on your system. Without it, scripts can read rapt’s data and your unencrypted signing key. Check with `rapt integration status`.
- **Hub access** lets anyone who can push disrupt sync or flood a registry entry. Compare the hub head with a teammate when joining. Admin key rotation, revocation and recovery are still pending.
- **Windows** has limited file permission checks and Git hook protection. The workspace is experimental there.

[Security model](docs/design.md#5-security-and-privacy) · [Hub trust](docs/design.md#42-hub-trust-root-and-people-cards)

</details>

---

[Design](docs/design.md) · [Contributing](CONTRIBUTING.md) · [Report a vulnerability](SECURITY.md) · [Apache 2.0](LICENSE)
