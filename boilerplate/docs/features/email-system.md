---
title: "Email System"
description: "Transactional email and newsletter signup"
order: 14
---

# Email System

Email supports account verification, magic links, password recovery, email
changes, product notifications, and newsletter signup.

Production sends through Resend. Development can log messages locally so the
same flows can be tested without sending real email.

Email links point back to backend-owned verification flows first. After the
backend validates the link, the user is redirected to the frontend experience.
