# Bruno API Collection

Open this `bruno/` folder in Bruno and select the `local` environment.

Start the backend first:

```bash
cd boilerplate
make run
```

Before running state-changing API requests, run `session/get-current-session`
and copy `csrf_token` from the response into the active Bruno environment.

For first-time auth in development:

1. Run `auth/send-magic-link`.
2. Copy `login_attempt_id` from the response into the active environment.
3. Copy the token from the dev-mode email URL printed in the server logs.
4. Paste it into `magic_link_token`.
5. Run `auth/get-login-attempt` and confirm it is `pending`.
6. Run `auth/verify-magic-link`.
7. Run `auth/get-login-attempt` and confirm it is `approved`.
8. Run `auth/complete-login-attempt`.
9. Run `auth/complete-onboarding`.
10. Optionally run `account/set-password` so `auth/password-login` works later.

For email-change testing, run `account/change-email`, copy the token from the
dev-mode email URL printed in the server logs, paste it into
`email_change_token`, then run `auth/verify-email-change` in the same Bruno
cookie jar/session.

For password recovery, run `auth/forgot-password`, copy the token from the
dev-mode email URL into `forgot_password_token`, run
`auth/verify-forgot-password`, refresh `csrf_token` from the session endpoint,
then run `auth/reset-password` in the same Bruno cookie jar.

Requests that depend on a created goal use `goal_id`. After running
`goals/create-goal`, copy the returned `id` into the environment.

Swagger API docs are served from `/docs/api/` and `/docs/api/doc.json`.
Non-production environments also expose browser/session development docs at
`/docs/session/` and `/docs/session/doc.json`.
