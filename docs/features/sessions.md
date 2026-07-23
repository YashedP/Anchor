---
title: "Sessions"
description: "Browser sessions, recent auth, and account session management"
order: 12
---

# Sessions

Browser sessions represent a signed-in user on one browser or device. The
browser stores an opaque cookie; the backend stores the session record and token
hash.

## Session State

A session can tell the frontend whether a user is signed in, who the current
user is, whether onboarding is complete, what subscription entitlements apply,
and whether the session recently passed a stronger auth check.

## Recent Auth

Recent auth is a freshness check for sensitive settings. It confirms the current
session without switching users, linking providers, provisioning accounts, or
rotating the session.

## Session Management

Users can review and remove their active sessions. Removing the current session
signs out the current browser. Password reset and account deletion can revoke or
delete sessions as part of protecting the account.
