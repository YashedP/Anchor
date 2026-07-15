---
title: "Email System"
description: "Transactional email and newsletter signup"
order: 14
---

# Email System

Email supports browser-bound sign-in codes, password recovery, email
changes, product notifications, and newsletter signup.

Production sends through Resend. Development can log messages locally so the
same flows can be tested without sending real email.

Sign-in and recent-auth emails contain a code only. They never contain an
authentication URL, so automated link scanners cannot consume or approve a
challenge. Password-reset and email-change messages remain backend-owned link
verification flows and redirect to the frontend after validation.
