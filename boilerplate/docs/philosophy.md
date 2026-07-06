---
title: "Philosophy"
description: "Design principles for the backend boilerplate"
order: 5
---

# Philosophy

Boilerplate favors a small, explicit backend that can be copied into real products and changed directly.

## Principles

- Standard library router over framework lock-in.
- Raw SQL over ORM abstractions.
- Versioned JSON APIs over backend-rendered UI.
- Opaque server-side sessions over browser token storage.
- Same-site proxy deployments over broad cookie CORS.
- Provider-neutral billing contracts with independently registered provider
  implementations.
- Focused service/repository boundaries over broad generic frameworks.

## Frontend Independence

The backend intentionally does not choose a frontend framework. A React, Next.js, SvelteKit, Vue, native, or other client can consume the same API contract.

## API Contracts

Success responses return resources directly. Errors use Problem Details with a stable `code` field. New internal JSON keys use lower snake_case.
