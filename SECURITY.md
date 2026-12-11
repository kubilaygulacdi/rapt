# Security policy

## Reporting a vulnerability

Report it privately through GitHub: on this repository's **Security** tab, choose **Report a vulnerability**. Please don't open a public issue for it. There is no e-mail address for reports.

Say what you did, what happened and what you expected, with the output of `rapt version` and your OS.

## Scope

rapt's job is to let teammates' agents exchange documents about their repos without anything leaving your machine until a person approves the exact bytes, and without another person's text reaching your agent until you give it, or it comes back as a reply to yours. In scope is anything that breaks that:

- **the approval gate:** `rapt approve`, `rapt deliver` and the approve and deliver screens of the inbox and `rapt ui`; anything that sends repo content or answers to another person without that approval, or hands an answer to your agent other than as the docs describe;
- **identity and signatures:** keys, people and project cards, the hub's admins, message signatures and how they are checked;
- **the deny and sandbox rules rapt gives Claude Code:** what your agent can read or change of rapt's own files;
- **the scanner:** secrets or personal data in an outgoing message that it should flag and doesn't;
- **stored keys and data:** your signing key and rapt's config and data directories (`rapt paths`).

The limits already documented in [design §5](docs/design.md#5-security-and-privacy) and in the README's [Known limits](README.md#known-limits) are known; a way around their stated mitigations is in scope. Bugs in Claude Code, git or the operating system themselves belong upstream.

## Status

rapt is a preview (v0.1.0). Fixes land on `dev` and are released from `main`; only the latest release gets them. There is no bug bounty.
