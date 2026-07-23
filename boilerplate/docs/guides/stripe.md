---
title: "Stripe"
description: "Set up Stripe billing for subscriptions"
order: 34
---

# Stripe

Stripe powers paid subscriptions, checkout, customer portal management, and
billing webhooks.

## Enable Billing

Set `BILLING_ENABLED=true` and configure the Stripe secret key, webhook secret,
Customer Portal configuration, and all four current Price IDs. Production must
explicitly choose `true` or `false`; development defaults to `false`.

With `BILLING_ENABLED=false`, Stripe configuration is optional, checkout and
portal requests return `503 billing_unavailable`, and payment webhook routes
return `404` without processing the request. Free-plan subscriptions and
entitlements remain available.

Do not disable billing while the database still contains Stripe-linked
subscriptions or pending or completed checkout reservations. Startup rejects
that transition until provider relationships are safely cleared. Expired
reservations do not block it, and every instance sharing the database must use
the same setting.

## Setup

- Create products and recurring prices for the plans the product sells.
- Configure a distinct Price ID for each Pro and Enterprise monthly and yearly
  price. The four configured Price IDs must be unique.
- Configure the Customer Portal for plan changes, payment methods, invoices,
  and cancellation.
- Configure billing webhooks so the backend stays synchronized with Stripe.
- Test the complete subscription lifecycle in Stripe test mode before launch.

## Billing Policy

New paid customers subscribe through Checkout. Existing paid customers manage
their subscription through Stripe's hosted Customer Portal.

Configure upgrades to apply and bill immediately. Configure downgrades and
cancellations for period end so customers keep paid access through the period
they already purchased.

## Merchant of Record and Taxes

This boilerplate uses standard Stripe Checkout and Billing, not
[Stripe Managed Payments](https://docs.stripe.com/payments/managed-payments).
The deploying business is the merchant of record and remains responsible for
its payment disputes, refunds, customer support, and applicable tax
obligations.

Checkout does not enable automatic tax calculation or collection by default,
and it does not restrict customers to the United States. Determine applicable
nexus, registration, collection, filing, and remittance requirements with a
qualified tax adviser. After registering where required, a deployment can
integrate [Stripe Tax](https://docs.stripe.com/tax/set-up) separately.

## Portal Configuration ID

Create a dedicated Customer Portal configuration and provide its `bpc_` ID to
the backend. This keeps the product's billing policy explicit instead of relying
on Stripe's account-wide default configuration.

See [Stripe's Customer Portal guide](https://docs.stripe.com/customer-management/configure-portal)
for setup details.

## Webhook Price Drift

Checkout uses the current Price ID for each plan and interval. When replacing a
Price, move its ID into the matching comma-separated
`STRIPE_HISTORICAL_PRICE_IDS_*` setting before deploying the replacement.
Historical IDs are accepted from subscription webhooks but are never offered
to new Checkout customers.

Keep an old ID configured while any subscription or pending Checkout can use
it. Unknown IDs and interval mismatches return a retryable error without
changing local state; correct the catalog and let Stripe retry or
[redeliver the event](https://docs.stripe.com/webhooks).
