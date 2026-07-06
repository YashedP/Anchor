---
title: "Introduction"
description: "Backend-only Go API boilerplate overview"
order: 1
---

# Introduction

Boilerplate is a backend-only Go SaaS boilerplate. It provides the backend services most SaaS products need while leaving the frontend stack completely external.

## What It Includes

- Versioned JSON APIs under `/api/v1/*`
- Problem Details error responses
- Server-side opaque sessions with configurable HttpOnly cookie names
- CSRF bootstrapping through `/api/v1/session`
- Magic link, password, Google OAuth, and GitHub OAuth auth flows
- Account, profile, billing, goals, content, and newsletter APIs
- Stripe checkout, customer portal, and webhook handling
- Markdown-backed blog, docs, and legal content APIs
- S3-compatible storage for avatars and files
- Structured logging, security headers, optional analytics, and optional Sentry
- Public API-key Swagger UI at `/docs/api/*`, with non-production browser/session docs at `/docs/session/*`

## Deployment Model

Use a same-site split. A frontend app owns UI routes and calls this backend through a proxy:

- `/api/*` -> Go backend
- `/auth/*` verification and OAuth callbacks -> Go backend
- `/webhooks/*` -> Go backend
- frontend UI routes -> external frontend app

## Quick Start

```bash
cp .env.example .env
make run
```

Open `http://localhost:8090/docs/api/` for public API-key Swagger docs. In non-production, open `http://localhost:8090/docs/session/` for browser/session development docs.
