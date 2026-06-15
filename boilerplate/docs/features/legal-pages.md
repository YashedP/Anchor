---
title: "Legal Pages"
description: "Legal markdown content API"
order: 20
---

# Legal Pages

Legal content lives in `content/legal/` and is exposed through:

```text
GET /api/v1/content/legal/{page}
```

The response includes slug, title, last-updated metadata, and rendered HTML content. The external frontend owns how legal pages are displayed.
