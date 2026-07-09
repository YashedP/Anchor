---
title: "Stripe"
description: "Set up Stripe billing for subscriptions"
order: 34
---

# Stripe

Stripe powers paid subscriptions, checkout, customer portal management, and
billing webhooks.

## Setup Checklist

1. Create one Stripe product for the paid plan family.
2. Add recurring prices for each plan and billing interval your product sells.
3. Put those price IDs into the backend environment.
4. Configure the Stripe Customer Portal for self-service subscription changes.
5. Copy the Customer Portal configuration ID into the backend environment.
6. Configure the webhook endpoint and secret for subscription events.
7. Test checkout, upgrade, downgrade, cancellation, and renewal behavior in
   Stripe test mode before going live.

## Customer Portal Policy

The boilerplate expects existing paid customers to manage subscriptions through
Stripe's hosted Customer Portal. Configure the portal to match this product
policy:

- customers can switch between the allowed paid prices;
- upgrades apply immediately and invoice any required payment immediately;
- downgrades are scheduled for the next billing period;
- cancellations happen at period end;
- customers can update payment methods and view invoice history.

The period-end downgrade setting matters because Stripe creates the scheduled
subscription change. The backend then keeps paid entitlements active until Stripe
reports that the paid period has ended.

## Portal Configuration ID

Stripe Customer Portal configurations have IDs that start with `bpc_`. The
backend stores that ID in `STRIPE_PORTAL_CONFIGURATION_ID` and passes it when
creating a portal session.

Using an explicit configuration avoids depending on whichever portal setup is
currently marked as the Stripe account default.

## Stripe Docs

- [Configure the customer portal](https://docs.stripe.com/customer-management/configure-portal)
- [Create a customer portal configuration](https://docs.stripe.com/api/customer_portal/configurations/create)
- [Create a customer portal session](https://docs.stripe.com/api/customer_portal/sessions/create)
