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

Swagger UI owns `/docs/*`; markdown documentation content is available through `/api/v1/content/docs*`.

## Legal

- `GET /api/v1/content/legal/{page}`

Content paths reject absolute paths, backslashes, empty parts, and `..`.
