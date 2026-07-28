---
title: "Philosophy"
description: "Design principles for the backend boilerplate"
order: 5
---

# Philosophy

Boilerplate favors a small, explicit backend that products can specialize directly while preserving Git ancestry.

## Principles

- Prefer clear ownership over framework magic.
- Keep business behavior in services and persistence behavior in repositories.
- Use opaque server-side sessions for browser auth.
- Keep provider integrations replaceable at the product boundary.
- Treat generated API contracts as developer tooling, not narrative docs.
- Let the frontend own product experience and visual design.

## Product Fit

The goal is not to be a universal platform. The goal is to provide strong,
ordinary SaaS building blocks that a product team can understand, modify, and
ship.
