---
title: "Markdown Content"
description: "Blog, docs, and legal content APIs"
order: 15
---

# Markdown Content

Markdown content is backend-owned and exposed through JSON APIs. The backend does not render content pages.

## Blog

- `GET /api/v1/content/blog/posts`
- `GET /api/v1/content/blog/posts/{slug}`
- `GET /api/v1/content/blog/tags/{tag}/posts`

## Docs

- `GET /api/v1/content/docs`
- `GET /api/v1/content/docs/{path...}`

The `{path...}` route accepts nested slash-separated values such as
`guides/best-practices`. OpenAPI represents the wildcard as `{path}` because a
path parameter cannot formally contain unescaped slashes, so some generated
clients may not model this catch-all behavior correctly.

Swagger is served from one environment-selected surface: `/docs/` serves the
UI and `/docs/doc.json` serves the specification. Production serves the public
specification; non-production environments serve the internal specification.
Markdown content remains available through `/api/v1/content/docs*`.

## Legal

- `GET /api/v1/content/legal/{page}`

Content paths reject absolute paths, backslashes, empty parts, and `..`.
