---
title: "Architecture"
description: "Backend architecture and layering"
order: 4
---

# Architecture

Boilerplate is a single backend service organized around clear ownership
boundaries. HTTP code handles requests and responses, service code owns product
workflows, repository code owns persistence, and models describe shared domain
state.

## Why It Is Structured This Way

The architecture is intentionally direct. A product team should be able to trace
an account, billing, content, or storage behavior from the browser-facing
boundary to the database without learning a large framework or hidden runtime.

## Layering Principles

- Request handling stays thin and contract-focused.
- Services make product decisions and coordinate workflows.
- Repositories keep data access explicit and ownership-scoped.
- Cross-cutting behavior such as sessions, CSRF, logging, and rate limits stays
  at the request boundary.
- Generated contracts exist for developer accuracy, but narrative docs should
  explain product behavior rather than mirror implementation details.

## Adding Product Behavior

New capabilities should move through the same path: define the domain shape,
persist it clearly, add service rules, expose a small API, and cover the
important risks with focused tests.
