---
title: "Export Data"
description: "Export your goals and progress (Pro and Enterprise)."
order: 3
---

**Available on Pro and Enterprise.**

Your progress belongs to you. On Pro and Enterprise you can export your full goal history at any time.

## What is exported

Each goal's title and description, every logged rep with its date, progress, status, and when the goal was created and last updated.

Exports are **JSON**: readable by people, easy to import into Excel or Google Sheets, and simple for scripts and analysis tools to parse.

## How to export

1. Open the **Goals** page.
2. Select **Export Goals**.
3. Save `goals-export.json`.

An export looks like this:

```json
{
  "exported_at": "2024-10-29T12:00:00Z",
  "goals": [
    {
      "id": "goal_abc123",
      "title": "Practice Guitar Daily",
      "description": "20 minutes of focused practice",
      "current_step": 47,
      "status": "active",
      "created_at": "2024-09-12T08:00:00Z",
      "updated_at": "2024-10-29T11:30:00Z"
    }
  ]
}
```

## What you can do with it

- **Analyse it:** completion rates, time to reach 100, which kinds of goals work best for you.
- **Back it up:** keep your own copy alongside ours.
- **Show it:** "Coded for 100 consecutive days" or "Completed five 100-day challenges".
- **Build on it:** import it elsewhere, chart it or feed a personal dashboard.

## Why export is a paid feature

Exports need extra infrastructure and bandwidth. Keeping them to paid plans lets us keep them fast and reliable and fund development. Free users still own their data and can see all of it in the app. See [Plan Features](/docs/plans/features) to compare plans.

## Privacy

We never sell your data or share it with third parties. When you export, we record only that an export happened and when, for security. We do not see what you do with the file.

## API access (Enterprise)

Enterprise plans include API access for programmatic access, real-time sync, custom integrations and automation. Contact us for documentation and credentials.

## Next steps

- [Goal Management](/docs/features/goal-management)
- [Upgrade to Pro](/app/billing)
- [Plan Features](/docs/plans/features)
