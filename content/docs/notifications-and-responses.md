---
title: Notifications and responses
description: Understand delivery state and respond safely.
order: 40
---

A **notification** is one actionable execution. It can be created by an
automation or directly through the API, and it owns its delivery attempts,
provider receipts, response capability, and terminal state.

Direct callers send `idempotency_key`, `title`, and `message` to
`POST /v1/notifications`. They may also send source context and delivery-policy
overrides. Omitted policy fields use Anchor and account defaults. The first
request returns `201`, an identical replay returns `200`, and conflicting reuse
of the idempotency key returns `409`.

Direct callers may configure the same gradual urgency policy as Automations
with `important_escalation_threshold` and
`emergency_escalation_threshold`. Thresholds mean “starting with notification
#N,” must be ordered, and cannot exceed `maximum_prompts`. A Routine-to-
Emergency policy must include the intermediate Important stage.

The `origin` field is `automation` or `api`. `automation_id` is present only for
notifications created by an automation.

## Available actions

- **Acknowledge** confirms that you saw the notification.
- **Complete** records that the requested work is finished.
- **Snooze** moves the next delivery to a later time without resetting its
  escalation sequence. When a deadline exists, the selected time must be
  strictly before it; snoozing never extends the deadline.
- **Skip** closes the notification without completing it.
- **Cancel** administratively stops an active notification from the authenticated app or API.

The actions shown depend on the automation and current state. Repeating an already-applied action is safe and returns the resulting state.

## Secure response links

Pushover links contain the secret response token in the URL fragment. Browsers do not send that fragment in the initial HTTP request. The response page keeps the token in memory and sends it only in the dedicated Anchor response-token header.

Expired or invalid links do not reveal notification details. A terminal link can show the final state without reopening the notification.
