---
title: "SEO"
description: "Backend-owned SEO endpoints"
order: 17
---

# SEO

The backend owns two public SEO endpoints:

- `GET /robots.txt`
- `GET /sitemap.xml`

`robots.txt` is served from `static/robots.txt` when present, with a safe fallback.

The sitemap includes backend-owned public routes only. Frontend-rendered pages should be represented by the external frontend application, not this backend service.
