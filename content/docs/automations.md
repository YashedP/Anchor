---
title: Automations
description: Configure reusable schedules that create notifications.
order: 30
---

An **automation** is a reusable schedule, notification message, and delivery
policy. Anchor runs the schedule and creates one notification for each due
execution.

When another application already knows that something happened, it should
create a complete notification directly with `POST /v1/notifications` instead
of creating a reusable resource first.

Pausing an automation prevents it from creating future notifications. Existing
active notifications continue until they reach a terminal state.

## Schedules

Automation schedules use the home timezone configured in Settings. Anchor
evaluates recurring schedules with daylight-saving transitions in mind and
records the scheduled time for each notification.

Anchor's quiet period delays Routine and Important delivery. It does not silently discard a notification.

## Anchor and Pushover quiet periods

The two settings act at different stages:

| Setting | What happens during the configured period |
| --- | --- |
| **Anchor quiet period** | Anchor does not send Routine or Important notifications yet. It waits until the period ends, subject to the notification deadline. Emergency bypasses this restriction. |
| **Pushover quiet hours** | Pushover receives the notification immediately. Routine is presented silently, while Important and Emergency can bypass Pushover quiet hours. |

For example, consider an Important notification due at 2:00 AM while both systems are configured for 10:00 PM–7:00 AM:

- With only Pushover quiet hours, Anchor sends it at 2:00 AM and Important bypasses those hours.
- With Anchor's quiet period enabled, Anchor waits and sends it at 7:00 AM.
- If waiting until 7:00 AM would exceed the notification deadline, Anchor marks it Missed instead.
- Emergency is sent immediately regardless of Anchor's quiet period.

Disable Anchor's quiet period and use Pushover quiet hours when notifications should arrive immediately but ordinary alerts may be silent. Enable Anchor's quiet period when overnight Routine and Important notifications should wait until morning. You only need both when Pushover quiet hours must also govern messages from other applications or the two periods intentionally use different schedules.

## Manual triggers and external schedules

**Trigger now** creates a real test notification through the same durable
workflow used by scheduled executions. API keys use `anchor:manage` for this
operation.

External applications that want Anchor to own a schedule can create and manage
an automation with `anchor:manage`. Applications that already own timing create
notifications directly with `notifications:create`.

Duplicate an automation when you want a new independently editable definition
with the same starting configuration.
