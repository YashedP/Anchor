---
title: Introduction
description: What Anchor does and how its notification lifecycle works.
order: 10
---

Anchor turns rules into persistent notifications that remain actionable until the required outcome is recorded.

## The core workflow

1. Connect a Pushover application token and user key.
2. Create a rule with a schedule or trigger it through the API.
3. Anchor creates an occurrence and delivers a notification.
4. Acknowledge, complete, snooze, skip, or cancel the occurrence as allowed by the rule.
5. Anchor keeps the occurrence history available until you delete its rule or your account.

## Response requirements

- **Inform** sends once and succeeds when Pushover accepts the message.
- **Acknowledge** continues according to the rule policy until you acknowledge it.
- **Complete** distinguishes seeing the notification from finishing the work.

Start with [Getting started](/docs/getting-started), or open the [API guide](/docs/api/api-keys) to automate Anchor.
