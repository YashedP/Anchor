---
title: Getting started
description: Configure Anchor and create your first rule.
order: 20
---

## Complete onboarding

Sign in, choose your display name and home timezone, set your quiet-hours window, and enter your Pushover application token and user key. Anchor encrypts the Pushover credentials before storing them.

Use **Send test notification** in Settings to verify the connection. A successful test proves that Pushover accepted the credentials; it does not create a tracked notification.

Before relying on audible Important or Emergency alerts, follow the [Pushover sound setup](/docs/pushover). iPhone Critical Alerts and their volume are configured separately and are not enabled by default.

## Create a rule

Open **Rules**, select **New rule**, then provide:

- a title and notification message;
- an optional source URL;
- a response requirement;
- a schedule and timezone;
- delivery timing and escalation behavior;
- allowed response actions.

Save the rule, then use **Trigger now** when you want to test the complete notification flow without waiting for the schedule.

## Follow the notification

Open **Notifications** to see what needs attention, review history, and use the available actions. The link in a Pushover notification opens a restricted response page that does not require a browser session.
