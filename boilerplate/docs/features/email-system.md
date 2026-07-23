---
title: "Email System"
description: "Transactional email and newsletter signup"
order: 14
---

# Email System

Email supports browser-bound sign-in codes, password recovery, email
changes, product notifications, and newsletter signup.

Production sends through Resend. Development can log messages locally so the
same flows can be tested without sending real email. Production requires both
`RESEND_API_KEY` for transactional email and `RESEND_AUDIENCE_ID` for newsletter
subscriptions; development can leave both values empty.

Sign-in, recent-auth, password-reset, and email-change messages contain a code
only. They never contain an authentication URL, so automated link scanners
cannot consume or approve a challenge. Each flow requires browser-held proof;
recent authentication and email changes are additionally bound to the current
user and session where appropriate.
