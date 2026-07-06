---
title: "Subscriptions"
description: "Multi-provider subscription billing"
order: 12
---

# Subscriptions

Billing supports multiple registered provider implementations at the same time.
Each paid subscription belongs to one provider; Stripe is the included
production implementation.

## APIs

- `GET /api/v1/billing/subscription` returns the current subscription and entitlements.
- `POST /api/v1/billing/checkout` accepts `plan_id`, `interval`, and an optional
  provider, then returns that provider's checkout URL.
- `GET /api/v1/billing/portal` returns the current subscription provider's
  customer portal URL when available.

## Webhooks

Each provider sends signed events to its exact route:

```text
POST /webhooks/payment/{provider}
```

Webhook handling verifies the selected provider's signature before applying
asubscription changes. Payment webhook routes live under the reserved
`/webhooks/*` server-to-server namespace, which bypasses CSRF by convention.

## Plans

Plans and entitlements are defined in the subscription model/service. Free
subscriptions use provider value `none`; paid subscriptions record the provider
that owns their external customer and subscription identifiers.
