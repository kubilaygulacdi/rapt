---
rapt: 1
id: 01JC9Z6V3K8R2ZQ4W7P5N1M11A
thread: T-7f3k9q
kind: document
seq: 1
version: 1
supersedes: null
from: ada
to: { project: core-api, owners: [bora] }
created: 2026-11-10T14:02:11Z
ref: { project: checkout-web, commit: 9c1e2ab }
---
# Refund webhook: what checkout-web needs

## What changes

checkout-web stops polling refunds and takes a webhook instead.

## What we ask of core-api

- Call POST /hooks/refund on every state change.
- Sign the body with HMAC-SHA256 in X-Signature.

## Open questions

- Which states do you send?
