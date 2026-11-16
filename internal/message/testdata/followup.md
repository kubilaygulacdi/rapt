---
rapt: 1
id: 01JC9Z6V3K8R2ZQ4W7P5N1M31A
thread: T-7f3k9q
kind: followup
seq: 3
version: 1
supersedes: null
from: ada
to: { project: core-api, owners: [bora] }
created: 2026-11-10T16:05:11Z
ref: { project: checkout-web, commit: 9c1e2ab }
questions: [Q5, Q6]
in_reply_to: 01JC9Z6V3K8R2ZQ4W7P5N1M21A
---
# Follow-up: refund webhook

## Why

A2 says webhooks are signed with HMAC; A4 found no retry queue.

## Questions

**Q5.** Where is the HMAC secret configured: per receiver or globally?
**Q6.** What happens today when a webhook call fails?

## Rules for the answering agent

- Name config keys only, never their values.
