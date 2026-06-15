---
title: "Subscriptions"
description: "Stripe subscription billing"
order: 12
---

# Subscriptions

Billing is Stripe-only.

## APIs

- `GET /api/v1/billing/subscription` returns the current subscription and entitlements.
- `POST /api/v1/billing/checkout` accepts `plan_id` and `interval`, then returns a Stripe Checkout URL.
- `GET /api/v1/billing/portal` returns a Stripe customer portal URL when available.

## Webhooks

Stripe sends events to:

```text
POST /webhooks/payment
```

Webhook handling updates subscription state from Stripe events. The route is excluded from CSRF protection.

## Plans

Plans and entitlements are defined in the subscription model/service. Free subscriptions use provider value `stripe`.
