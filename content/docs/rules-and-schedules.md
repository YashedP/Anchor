---
title: Rules and schedules
description: Define when Anchor creates notifications and how it follows up.
order: 30
---

## Rule behavior

A rule is the reusable definition for an Anchor notification. It controls the message, schedule, response requirement, retry policy, delivery timing, and actions available to the recipient.

Pausing a rule prevents future scheduled notifications. Existing active notifications continue until they reach a terminal state.

## Scheduling

Schedules use the rule timezone. Anchor evaluates recurring schedules with daylight-saving transitions in mind and records the scheduled time for each notification.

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

## Manual and API triggers

**Trigger now** creates a notification using the same persisted workflow as a scheduled trigger. API clients can use `POST /v1/rules/{rule_id}/trigger` with an API key authorized for `rules:trigger`.

Duplicate a rule when you want a new independently editable definition with the same starting configuration.
