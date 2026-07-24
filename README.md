# Anchor backend

Anchor is a private notification orchestration and accountability service. This
Go API owns rules, schedules, occurrences, durable Pushover delivery, response
capabilities, browser authentication, and scoped API keys. The companion UI is
in `Anchor-Frontend`.

## Local development

Requirements: Go 1.25, Docker with Compose, and `openssl`.

```bash
cp .env.example .env
make setup
make run
```

`make setup` creates development encryption keys when absent. The API is at
`http://localhost:8090`; the process-only health endpoint is `/health`.
Alternatively, use `make run-native`. SQLite is the development default.

Configure the frontend origin in `FRONTEND_URL` and
`CORS_ALLOWED_ORIGINS`. Pushover credentials are entered per owner in the UI,
not in server environment variables. Automated tests never contact Pushover.

## Contracts and verification

API-key OpenAPI is served at `/docs/api/` and includes the full owner-scoped
Anchor product surface. Non-production environments also serve the
browser/session contract at `/docs/session/`.

```bash
make test
make build
make docs
make lint
git diff --check
```

Operational architecture, deployment, backup/restore, security boundaries, and
incident procedures are documented in [docs/operations.md](docs/operations.md).
