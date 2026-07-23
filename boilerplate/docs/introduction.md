---
title: "Introduction"
description: "Backend-only Go API boilerplate overview"
order: 1
---

# Introduction

Boilerplate is a backend-only Go SaaS starter. It provides reusable backend
capabilities while leaving the frontend stack and user interface completely
external.

## What It Provides

- Account authentication with sessions, email, password, and OAuth.
- Recent-auth checks for sensitive account changes.
- Account-owned API credentials for machine access.
- Billing subscriptions backed by Stripe.
- Profile, goals, content, newsletter, storage, and legal content support.
- Security boundaries for CSRF, CORS, rate limits, cookies, and webhooks.
- Structured logs, optional analytics configuration, and optional error
  tracking.

## Product Shape

The backend owns data, workflows, and provider integrations. The frontend owns
screens, routing, presentation, and user interaction.

This separation keeps the backend portable across React, Next.js, SvelteKit,
Vue, native apps, or any other client that can consume JSON APIs.
