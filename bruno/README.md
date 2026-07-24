# Anchor Bruno collection

Open this directory in Bruno, select `local`, and start the backend with
`make run`. Run `session/get-current-session` and place its `csrf_token` in the
secret environment before browser-session mutations.

For development sign-in, start and verify an email challenge using the code
printed by the development email service, then complete onboarding. Save Anchor
settings before creating rules. Copy created `rule_id`, `occurrence_id`, and
their public IDs into the environment as requests require.

The raw `api_key` and `response_token` values are secrets. Never commit either
value. API-key docs are at `/docs/api/`; the full session contract is available
at `/docs/session/` outside production.
