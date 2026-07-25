---
title: Introduction
description: What Anchor does and how its notification lifecycle works.
order: 10
---

Anchor turns automations into persistent notifications that remain actionable until the required outcome is recorded.

## The core workflow

1. Connect a Pushover application token and user key.
2. Create a scheduled Automation, or let another system create a Notification directly.
3. Anchor creates and delivers a notification.
4. Acknowledge, complete, snooze, skip, or cancel the notification as allowed by the automation.
5. Anchor keeps automation-created history until you delete its automation and
   direct API history until you delete your account.

## Response requirements

- **Inform** sends once and succeeds when Pushover accepts the message.
- **Acknowledge** continues according to the automation policy until you acknowledge it.
- **Complete** distinguishes seeing the notification from finishing the work.

Start with [Getting started](/docs/getting-started), or open the [API guide](/docs/api/api-keys) to automate Anchor.
