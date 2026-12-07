---
rapt: 1
id: 01JC9Z6V3K8R2ZQ4W7P5N1M11A
thread: T-7f3k9q
kind: request
seq: 1
version: 1
supersedes: null
from: ada
to: { project: core-api, owners: [bora] }
created: 2026-11-10T14:02:11Z
ref: { project: checkout-web, commit: 9c1e2ab }
questions: [Q1, Q2, Q3, Q4]
---
# Refund webhook: checkout-web ↔ core-api

## Context

checkout-web shows shoppers the status of their refunds. Today it polls core-api every five minutes.

## What we plan

Replace the polling with a webhook that core-api calls when a refund changes state.

## What we need from core-api

Where refunds change state, and what a webhook call could carry.

## Questions

**Q1.** Where does a refund change state, and which states exist?
**Q2.** Does core-api already send outbound webhooks? If so, how are they signed?
**Q3.** Which refund fields are safe to put in a webhook payload?
**Q4.** Is there a retry or outbox mechanism we could reuse?

## Rules for the answering agent

- Field names and types only, no example values.

## Answer format

One answer per question, citing `file:line`.
