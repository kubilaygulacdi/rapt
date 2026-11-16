---
rapt: 1
id: 01JC9Z6V3K8R2ZQ4W7P5N1M21A
thread: T-7f3k9q
kind: answer
seq: 2
version: 1
supersedes: null
from: bora
to: { project: checkout-web, owners: [ada] }
created: 2026-11-10T15:40:11Z
ref: { project: core-api, commit: 4d5e6f7 }
in_reply_to: 01JC9Z6V3K8R2ZQ4W7P5N1M11A
answers: { Q1: answered, Q2: answered, Q3: by_human, Q4: not_found }
agent: { harness: claude-code, version: "2.1.322", model: claude-opus-5-5 }
transcript_sha256: e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855
---
# Answer: refund webhook

## Sources used

- src/refunds/job.go
- src/webhooks/sender.go

## Read first

src/refunds/job.go drives every refund state change.

## Answers

A1 [answered] States are pending, approved, paid and failed; advance() moves between them. — src/refunds/job.go:40@4d5e6f7
A2 [answered] Yes. sender.go signs the payload with HMAC-SHA256 in an X-Signature header. — src/webhooks/sender.go:12@4d5e6f7
A3 [by_human] Bora: refund_id, order_id, state and updated_at are fine to send.
A4 [not_found] No outbox or retry queue found.

## Still open

- Q4: no retry mechanism found.
