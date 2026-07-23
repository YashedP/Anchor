---
title: "Subscriptions"
description: "Stripe subscription billing"
order: 12
---

# Subscriptions

Subscriptions model what a customer can use and how Stripe should manage paid
billing.

## Availability

Deployments choose whether to offer paid billing with `BILLING_ENABLED`.
Disabled billing preserves subscription reads and the existing free-plan
entitlements, including the free goal limit, while making checkout and the
customer portal unavailable.

`GET /api/v1/session` exposes `public_config.billing_enabled` as the canonical
frontend signal for pricing and billing UI. The subscription provider is not an
availability signal because free accounts use `provider: "none"` in either
mode.

## Plans

The product includes free and paid plans. Free access is represented locally.
Paid access is backed by Stripe customer and subscription state.

## Checkout And Portal

New paid customers start in Stripe Checkout. Customers with an existing paid
subscription manage plan changes, cancellation, and payment details through the
Stripe customer portal.

## Upgrade And Downgrade Policy

Upgrades should take effect immediately and collect any needed payment through
Stripe. Downgrades and cancellations should preserve paid access through the end
of the current billing period, then apply at renewal.

## Entitlements

The backend derives entitlements from the current subscription state. A paid
subscription scheduled to cancel at period end still grants paid access until
Stripe reports that the period is over.
