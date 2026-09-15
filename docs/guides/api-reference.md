---
title: "API Reference"
description: "Generate, serve, and upgrade the Scalar API reference"
order: 36
---

# API Reference

Swag annotations in the Go handlers are the source for the generated OpenAPI 3.1 contracts.
Scalar presents those contracts in the browser without producing or storing another copy.

## Surfaces

The public API-key reference is served at `/docs/api/`, with its raw contract at `/docs/api/doc.json`.
Non-production environments also serve the browser/session reference at `/docs/session/` and its contract at `/docs/session/doc.json`.
Production does not register any session-documentation resources.

The public reference omits cookies and prefers the `BearerAPIKey` security scheme.
The session reference sends same-origin cookies.
For a session mutation, first call `GET /v1/session`, then enter its `csrf_token` value for the `CSRFToken` security scheme before sending the request.
Scalar does not persist entered credentials in browser storage.

## Generate And Verify Contracts

Run `make docs` after changing routes or Swag annotations.
This regenerates the session contract, derives the public API-key contract, and verifies both against routes and Bruno.
Generated files must be reviewed and committed when the API contract changes.

Run `make docs-check` to generate into a temporary directory and compare the result with all four committed JSON and YAML documents.
The command never rewrites committed files and reports which documents are stale.
`make verify` and the production Docker build both run this freshness check.

The generator version is pinned by `SWAG_VERSION` in the Makefile.
Run `make docs-tools` to install that exact version.

## Upgrade Scalar

The Scalar version and Subresource Integrity digest are pinned in `internal/routes/scalar.go`.
To upgrade, select a released `@scalar/api-reference` version, download its `dist/browser/standalone.js` asset from jsDelivr, and calculate its SHA-384 digest.
Update both constants together, run the focused route and security-header tests, and inspect both references in a browser before running `make verify`.

The documentation CSP permits the pinned jsDelivr script, inline styles required by Scalar, and same-origin connections.
The configuration disables telemetry, Scalar Agent, MCP generation, developer tools and external-client promotion, credential persistence, plugins, proxies, and remote fonts.
If the CDN cannot load, the page retains a direct link to the raw OpenAPI document.
