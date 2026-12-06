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

1. Run `auth/start-email-challenge`.
2. Copy `challenge_id` from the response into `email_challenge_id`.
3. Copy the code from the development email log into `email_code`.
4. Run `auth/verify-email-challenge` in the same Bruno cookie jar.
5. Run `auth/complete-onboarding`.
6. Optionally run `account/set-password` so `auth/password-login` works later.

For email-change testing, establish recent authentication, run
`account/start-email-change-challenge`, copy its challenge ID and the code from
the development email log into the environment, then run
`account/verify-email-change-challenge` in the same Bruno cookie jar/session.

For password recovery, run `auth/start-password-reset-challenge`, copy its
challenge ID and the development email code into the environment, run
`auth/verify-password-reset-challenge`, then run `auth/reset-password` in the
same Bruno cookie jar.

Access tokens last five minutes. When `session/get-current-session` returns
`refresh_required: true`, run `auth/refresh-session` in the same cookie jar and
repeat the request. Development servers without `ACCESS_TOKEN_SIGNING_KEY` use
an ephemeral key, so a restart also requires a refresh.

Token discovery documents are under `discovery/`.

Requests that depend on a created goal use `goal_id`. After running
`goals/create-goal`, copy the returned `id` into the environment.

Scalar API docs are served from `/docs/api/` and `/docs/api/doc.json`.
Non-production environments also expose browser/session development docs at
`/docs/session/` and `/docs/session/doc.json`.
