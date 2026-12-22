---
title: "Updating"
description: "Update an application based on Boilerplate"
order: 35
---

# Updating

Preserve Git ancestry so derived products can merge future boilerplate updates.

## Create A Spin-Off

Clone this repository, rename its remote to `boilerplate`, and add the product repository as `origin`.
Never use a file copy plus `git init`.

## Synchronize Boilerplate Changes

When authorized to synchronize a product:

1. Require a clean worktree.
2. Fetch `boilerplate/main`, record the original branch and SHA, and create a temporary local branch from it.
3. Run `git merge --no-ff boilerplate/main`; resolve only real conflicts while preserving product behavior.
4. Prove inclusion with `git merge-base --is-ancestor boilerplate/main HEAD` and review the complete diff.
5. Run `make verify` and fix introduced failures.
6. Fast-forward the original branch to the verified branch and push only when authorized.
7. Delete only the temporary local branch.

Do not cherry-pick or manually recreate changes; the merge commit records upstream ancestry.

When a merge brings in the identity boundary (`internal/identity`), product code that imported identity repositories from `internal/repository` or queried identity tables fails `make verify`; move that work behind an `internal/identity` method, a `TxHook`, or `AccountLocker` rather than adding lint or test exceptions.

When a merge brings in `internal/telemetry`:

- Every binary's `logger.Init` call needs the two new arguments, `cfg.ServiceName` and `cfg.AppEnv`; a missed call fails to compile.
- Each long-running binary other than `cmd/server` calls `telemetry.Setup` after `logger.Init` and defers the returned function, as `cmd/server/main.go` does.
- A product that replaced the pool opening in `db.Init` opens it through `telemetry.OpenDB`, or `telemetry.OpenDBConnector` for a driver connector such as pgx's `stdlib.GetConnector`.
- Remove `service`, `env`, `trace_id`, and `span_id` from the product's own log calls; they are added to every line.
- A product-owned HTTP client that calls another of our services wraps its transport in `telemetry.HTTPTransport`.
- Set `OTEL_SERVICE_NAME` per process and `OTEL_EXPORTER_OTLP_ENDPOINT` in the deployment, as a full OTLP/HTTP URL such as `http://otelcol-agent:4318`; without the endpoint only the log fields change.

## Repair A Legacy Copied Repository

Use `--allow-unrelated-histories` only for the first repair of a copied repository, review that merge closely, and preserve its ancestry thereafter.
