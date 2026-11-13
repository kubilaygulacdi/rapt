---
poke: 1
id: 01JCA0B1C2D3E4F5G6H7J8K9MQ
thread: T-7f3k9q
kind: answer
seq: 2
version: 1
supersedes: null
from: bora
to: { project: core-api, owners: [bora] }
created: 2026-11-10T15:40:02Z
ref: { project: core-api, commit: 4d5e6f7 }
in_reply_to: 01JC9Z6V3K8R2ZQ4W7P5N1M0XA
answers: { Q1: answered, Q2: not_found, Q3: by_human }
agent: { harness: claude-code, version: 2.1.0, model: claude-sonnet-5-5 }
transcript_sha256: 9f86d081884c7d659a2fea0aa0c5ad015a3bf4f1b2b0b822cd15d6c15b0f00a0
---
# Refund webhook: checkout-web ↔ core-api

## Sources used

- `src/refunds/job.go:40@4d5e6f7`, `src/refunds/webhook.go:12-88@4d5e6f7`
- Design notes: [refund flow](https://docs.example.com/core-api/refunds#webhooks) and
  [retries](https://wiki.example.org/pages/viewpage.action?pageId=123456789).

## Read first

The webhook posts to `https://checkout.example.net/hooks/refunds` from 192.0.2.10 or
198.51.100.0/24; staging uses 203.0.113.42 and 10.20.0.0/16 internally.

## Answers

**A1.** [answered] Refunds are retried 5 times with backoff 1s, 2s, 4s, 8s, 16s (max 31 s total).
Each event carries `X-Signature: sha256=<hex>` over the raw body; the secret is read from
`REFUND_WEBHOOK_SECRET` at startup — src/refunds/webhook.go:40@4d5e6f7

**A2.** [not_found] No field for partial refunds in v1.27.4 or v1.28.0-rc.1.

**A3.** [by_human] Ask ops@example.com or bora@core-api.example for the rate limit.
Local setup: `DATABASE_URL=postgres://app:password@localhost:5432/refunds`, then

```sh
curl -H "Authorization: Bearer $CORE_API_TOKEN" https://api.example.com/v1/refunds/ref_1001
git clone git@github.com:acme/core-api.git && cd core-api && make check
go test -bench=. ./internal/refunds/
BenchmarkWebhook-8   	  123456	      9876 ns/op	    1024 B/op	      12 allocs/op
```

| Event | Count (24 h) | p99 (ms) |
|---|---|---|
| refund.succeeded | 18342 | 412 |
| refund.failed | 97 | 1250 |

Thread T-7f3k9q, request 01JC9Z6V3K8R2ZQ4W7P5N1M0XA, commit 9c1e2ab4f0d3c6b8a7e5f2d1c0b9a8e7f6d5c4b3,
image `ghcr.io/acme/core-api@sha256:3b5d5c3712955042212316173ccf37be800a6e2b2c9a1a7c3e4f5a6b7c8d9e0f`,
run 2026-11-10 14:02:11 UTC, version 1.0.30319.42000, order id 1731500000123.

## Still open

- Q2: partial refunds (see https://docs.example.com/core-api/refunds?tab=partial).
