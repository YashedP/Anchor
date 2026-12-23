---
title: "API Credentials"
description: "Account-owned API keys for server-to-server access"
order: 13
---

# API Credentials

API credentials let an account grant limited server-to-server access without
sharing a browser session. They are meant for workers, integrations, and backend
automation.

## Product Behavior

Users create named keys, choose what the key can do, and may optionally limit
when or where it can be used. The raw key is shown once at creation time. After
that, only metadata is visible.

The credentials list supports server-side search, effective-availability filtering, stable sorting, and opaque cursor pagination for accounts with many integrations.

## Security Model

Keys are stored as hashes, not recoverable secrets. A small public identifier
helps locate the key record, while the secret material proves possession. The
identifier is no secret and is recorded with refused requests.

An API key authenticates as a principal whose scopes are its actions. Bearer
headers carry API keys only; access tokens are never accepted there.

API keys are intentionally narrower than user sessions. They can access selected
machine-safe capabilities, but they cannot manage account security, create other
keys, perform browser-only flows, or bypass product authorization.

## Rate Limits

Machine access has separate abuse controls for per-key traffic, per-account
traffic, and failed authentication attempts. Usage metadata is updated
periodically so normal traffic does not write to the database on every request.
