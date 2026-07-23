---
title: "Stripe"
description: "Set up Stripe billing for subscriptions"
order: 34
---

# Stripe

Stripe powers paid subscriptions, checkout, customer portal management, and
billing webhooks.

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

## Portal Configuration ID

Create a dedicated Customer Portal configuration and provide its `bpc_` ID to
the backend. This keeps the product's billing policy explicit instead of relying
on Stripe's account-wide default configuration.

See [Stripe's Customer Portal guide](https://docs.stripe.com/customer-management/configure-portal)
for setup details.

## Webhook Price Drift

Each Stripe subscription must contain exactly one recurring item whose Price ID
and interval match the configured catalog. Subscription creation and update
events with an unknown Price ID, multiple items, or a mismatched interval return
a retryable server error without changing local subscription state or advancing
the event watermark.

If a valid event is rejected because configuration is stale, correct the Price
ID, redeploy, and let Stripe retry the delivery. You can also redeliver the
original event from Workbench or the Stripe CLI. Stripe documents automatic and
manual redelivery in its [webhook retry guide](https://docs.stripe.com/webhooks).
