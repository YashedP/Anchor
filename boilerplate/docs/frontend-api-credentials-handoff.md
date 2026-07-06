# Frontend API Credentials Handoff

This handoff only covers API routes and response behavior the frontend needs to
implement API key management.

## Session Bootstrap

Fetch the existing session endpoint before API key mutations so the frontend has
the current CSRF token.

```http
GET /api/v1/session
```

Use `csrf_token` from the response on all API key management mutations:

```http
X-CSRF-Token: <csrf_token>
```

API key management routes require a browser session with recent authentication.
They do not accept generated API keys as credentials.

## API Key Management Routes

### List API Keys

```http
GET /api/v1/account/api-keys?limit=25&cursor=0&status=active
```

Auth: browser session, recent auth required.

Query params:

- `limit`: page size, default `25`, min `1`, max `100`
- `cursor`: offset cursor, default `0`
- `status`: `active`, `revoked`, or `all`; defaults to `active`

Use `status=revoked` for revoked-key history and `status=all` for a combined
view. `all` can include suspended or expired keys if those states are used.

Response `200`:

```json
{
  "items": [
    {
      "id": "uuid",
      "name": "Worker",
      "key_id": "ak0123456789abcdef01",
      "key_prefix": "gbp_ak0123456789abcdef01",
      "actions": ["goals:read"],
      "status": "active",
      "not_before": null,
      "expires_at": null,
      "revoked_at": null,
      "revoked_reason": "",
      "last_used_at": null,
      "last_used_ip": "",
      "last_used_user_agent": "",
      "ip_allowlist": [],
      "created_at": "2026-07-04T12:00:00Z",
      "updated_at": "2026-07-04T12:00:00Z"
    }
  ],
  "limit": 25,
  "next_cursor": "25"
}
```

The raw secret is never returned by this route.

### Create API Key

```http
POST /api/v1/account/api-keys
Content-Type: application/json
X-CSRF-Token: <csrf_token>
```

Auth: browser session, recent auth required.

Request:

```json
{
  "name": "Worker",
  "actions": ["goals:read", "account:read"],
  "not_before": null,
  "expires_at": null,
  "ip_allowlist": []
}
```

Response `201`:

```json
{
  "api_key": {
    "id": "uuid",
    "name": "Worker",
    "key_id": "ak0123456789abcdef01",
    "key_prefix": "gbp_ak0123456789abcdef01",
    "actions": ["account:read", "goals:read"],
    "status": "active",
    "not_before": null,
    "expires_at": null,
    "revoked_at": null,
    "revoked_reason": "",
    "last_used_at": null,
    "last_used_ip": "",
    "last_used_user_agent": "",
    "ip_allowlist": [],
    "created_at": "2026-07-04T12:00:00Z",
    "updated_at": "2026-07-04T12:00:00Z"
  },
  "secret": "gbp_ak0123456789abcdef01_BASE32SECRET_checksum"
}
```

Frontend behavior:

- Show `secret` exactly once after creation.
- Provide copy-to-clipboard.
- Tell the user it cannot be viewed again.
- Do not persist the raw secret in local storage, session storage, URLs,
  analytics, or logs.
- Use `key_prefix` or `key_id` for future display.

### Update API Key

```http
PATCH /api/v1/account/api-keys/{id}
Content-Type: application/merge-patch+json
X-CSRF-Token: <csrf_token>
```

Auth: browser session, recent auth required.

Editable fields:

- `name`
- `not_before`
- `expires_at`
- `ip_allowlist`

Request:

```json
{
  "name": "Updated worker",
  "not_before": null,
  "expires_at": "2026-12-31T23:59:59Z",
  "ip_allowlist": ["203.0.113.0/24"]
}
```

Response `200`: API key metadata object, same shape as an item from the list
route.

Patch behavior:

- Omitted fields keep their current values.
- `null` clears nullable timestamp fields.
- Do not send `actions`, `status`, `key_id`, `key_prefix`,
  `last_used_at`, `last_used_ip`, `last_used_user_agent`, `created_at`, or
  `updated_at`.

### Revoke API Key

```http
DELETE /api/v1/account/api-keys/{id}
X-CSRF-Token: <csrf_token>
```

Auth: browser session, recent auth required.

Response `204`: no body.

Frontend behavior:

- Confirm before revoking.
- Explain the key stops working immediately.
- Refresh the list after success.

## Field Values

### `actions`

Create accepts one or more of these values:

- `account:read`: can read account summary data.
- `billing_subscription:read`: can read subscription status and plan data.
- `goals:read`: can read goals and goal entries.
- `goals:write`: can create, update, delete, complete, edit, and uncomplete goals or goal entries.

`goals:write` includes `goals:read`. Actions are not editable after creation;
create a replacement key if the user needs different access.

### `status`

Display-only values:

- `active`
- `revoked`
- `expired`
- `suspended`

### `not_before` and `expires_at`

Both are optional timestamps or `null`.

- `not_before`: key is rejected before this time.
- `expires_at`: key is rejected at or after this time.

### `ip_allowlist`

Optional array of CIDR strings. Empty array or omitted means no IP restriction.
For one IP address, send CIDR notation such as `203.0.113.42/32` or
`2001:db8::1/128`.

## Routes That Accept Generated API Keys

Generated API keys are for external/server-to-server use. The signed-in
frontend should continue using browser session cookies for normal app calls.

External callers send:

```http
Authorization: Bearer <secret>
```

Supported bearer routes:

| Method | Route | Required access |
| --- | --- | --- |
| `GET` | `/api/v1/me` | `account:read` |
| `GET` | `/api/v1/billing/subscription` | `billing_subscription:read` |
| `GET` | `/api/v1/goals` | `goals:read` |
| `POST` | `/api/v1/goals` | `goals:write` |
| `GET` | `/api/v1/goals/{id}` | `goals:read` |
| `PATCH` | `/api/v1/goals/{id}` | `goals:write` |
| `DELETE` | `/api/v1/goals/{id}` | `goals:write` |
| `POST` | `/api/v1/goals/{id}/entries/{step}/complete` | `goals:write` |
| `PATCH` | `/api/v1/goals/{id}/entries/{step}` | `goals:write` |
| `DELETE` | `/api/v1/goals/{id}/entries/{step}` | `goals:write` |

Bearer calls do not need `X-CSRF-Token`. Browser-session mutations still need
`X-CSRF-Token`.

Bearer auth on known routes that do not accept API keys returns
`403 api_key_not_allowed`. Bearer auth on unknown routes falls through to the
normal `404 not_found` response.

## New Account Route

```http
GET /api/v1/me
```

Auth: browser session or bearer API key with `account:read`.

Response `200`:

```json
{
  "user": {},
  "profile": {},
  "subscription": {},
  "entitlements": {
    "goal_limit": 3,
    "can_export": false,
    "priority_support": false
  }
}
```

Use `/api/v1/session` for frontend boot state. Use `/api/v1/me` for
machine-safe account data and API-key examples.

## Error Handling

Errors use Problem Details JSON:

```json
{
  "type": "about:blank",
  "title": "Validation error",
  "status": 422,
  "detail": "One or more fields are invalid.",
  "code": "validation_error",
  "fields": {
    "name": "Name is required."
  }
}
```

Feature-relevant codes:

- `unauthorized`: no valid browser session for management routes.
- `recent_auth_required`: user must sign in again before managing API keys.
- `invalid_csrf_token`: missing or invalid `X-CSRF-Token` on a browser mutation.
- `validation_error`: invalid request body or fields.
- `api_key_not_found`: key ID does not exist for the current user.
- `invalid_token`: bearer token is malformed, unknown, revoked, expired,
  not-yet-valid, or otherwise invalid on an API-key-capable route.
- `api_key_not_allowed`: route exists, but does not accept bearer API-key auth.
- `insufficient_scope`: API key lacks the route's required access group.
- `rate_limited`: too many bearer API-key requests.

For `429 rate_limited`, show a retry state. The response may include:

- `Retry-After`
- `Ratelimit-Limit`
- `Ratelimit-Remaining`
- `Ratelimit-Reset`

## Frontend Checklist

- Add list, create, edit, and revoke calls for `/api/v1/account/api-keys`.
- Fetch `/api/v1/session` for `csrf_token` before create, update, and revoke.
- Use `application/merge-patch+json` for update.
- Show the creation `secret` once and clear it when the success view closes.
- Display `key_prefix`, `actions`, `status`, validity dates, allowlist, and
  last-used metadata in the list/detail UI.
- Handle `recent_auth_required` by routing through sign-in and retrying.
- Document bearer examples using `Authorization: Bearer <secret>` only for the
  supported routes listed above.
