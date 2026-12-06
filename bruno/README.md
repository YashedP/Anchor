# Anchor Bruno collection

Open this directory in Bruno, select `local`, and start the backend with
`make run`. Run `session/get-current-session` and place its `csrf_token` in the
secret environment before browser-session mutations.

For development sign-in, start and verify an email challenge using the code
printed by the development email service, then complete onboarding. Save Anchor
settings before creating Automations or Reminders. The Anchor product requests use
`Authorization: Bearer {{api_key}}`; create a key with `anchor:read`,
`anchor:manage`, and `notifications:create`, then copy the returned secret into the
secret environment. Copy created `automation_id`, `reminder_id`, Notification
`notification_id`, and the public Notification ID into the environment as requests require.

`POST /v1/notifications` is the direct machine notification-creation contract.
`POST /v1/automations/{automation_id}/trigger` creates a test from stored
automation content. Browser sessions still use CSRF for product mutations,
while verified API keys do not.

The raw `api_key` and `response_token` values are secrets. Never commit either
value. The API-key Scalar reference is at `/docs/api/`; the full session Scalar
reference is available at `/docs/session/` outside production.

Access tokens last five minutes. When `session/get-current-session` returns
`refresh_required: true`, run `auth/refresh-session` in the same cookie jar and
repeat the request. Development servers without `ACCESS_TOKEN_SIGNING_KEY` use
an ephemeral key, so a restart also requires a refresh.

Token discovery documents are under `discovery/`.
