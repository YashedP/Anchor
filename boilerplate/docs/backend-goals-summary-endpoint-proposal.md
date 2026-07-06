# Backend Proposal: Goals Summary Endpoint

## Summary

The frontend currently computes dashboard goal stats by paging through every goal with repeated `GET /api/v1/goals` calls. This is acceptable for the current boilerplate and small plan limits, but it is not the right long-term backend contract once users can have many goals.

Proposal: add a backend-owned goals summary endpoint that returns aggregate dashboard stats and recent goals in one request.

```txt
GET /api/v1/goals/summary
```

This document is a backend handoff. It describes the frontend problem, the proposed API shape, and the expected behavior. It does not require an immediate frontend change.

## Current Frontend Behavior

The frontend has a helper named `listAllGoalsForStats()` in `src/lib/api/goals.ts`.

It fetches goals in pages:

```ts
do {
  const response = await listGoals({
    limit: 100,
    sort: 'recent',
    cursor,
  })

  items.push(...response.items)
  cursor = response.next_cursor
} while (cursor)
```

The dashboard uses this all-goals result to compute:

- Total goals.
- Active goals.
- Completed goals.
- Recent goals.

The goals page also uses the same all-goals query for limit/entitlement UI while separately fetching the visible paginated list.

## Problem

The current shape works, but it scales poorly:

- Dashboard stats require fetching every goal, not just aggregate counts.
- The request count grows with the user's goal count.
- The frontend performs aggregation that the backend/database can compute more efficiently.
- Dashboard-to-goals navigation can duplicate data work because the goals page mounts both the dashboard stats query and the visible list query.
- Enterprise or unlimited plans make all-goals pagination a structural bottleneck.

Frontend stale times can reduce duplicate requests, but they do not fix the core contract problem. The better long-term boundary is a backend summary endpoint.

## Proposed Endpoint

```txt
GET /api/v1/goals/summary
```

Auth:

- Requires an authenticated session.
- Uses the same cookie session and CSRF model as current authenticated GET endpoints.
- No request body.

Response:

```json
{
  "total": 3,
  "active": 2,
  "completed": 1,
  "goal_limit": 25,
  "can_create_goal": true,
  "recent_goals": []
}
```

Suggested fields:

| Field             | Type    | Notes                                                                                                                     |
| ----------------- | ------- | ------------------------------------------------------------------------------------------------------------------------- |
| `total`           | number  | Total goals owned by the current user.                                                                                    |
| `active`          | number  | Goals not completed. Match existing backend status semantics.                                                             |
| `completed`       | number  | Goals with completed status.                                                                                              |
| `goal_limit`      | number  | Effective entitlement limit from backend session/entitlements. Use `-1` for unlimited if that is the existing convention. |
| `can_create_goal` | boolean | Backend-owned result of current goal count plus effective entitlement rules.                                              |
| `recent_goals`    | array   | A small list of recent goals, probably 3-5 items, using the existing goal DTO shape.                                      |

Optional future fields:

| Field                  | Type        | Notes                                                          |
| ---------------------- | ----------- | -------------------------------------------------------------- |
| `over_limit`           | boolean     | Useful for downgrade/cancelled-plan UI.                        |
| `remaining_goal_slots` | number      | Useful for quota copy. Use `null` or omit for unlimited plans. |
| `last_completed_goal`  | object/null | Only if dashboard needs this later.                            |

## Query Semantics

The endpoint should summarize only the authenticated user's goals.

Recommended implementation behavior:

- Compute counts in the database when feasible.
- Fetch recent goals with a bounded limit.
- Keep response ordering deterministic for `recent_goals`, matching current `sort=recent` behavior.
- Do not require the frontend to page through goals for dashboard counters.
- Reuse existing goal DTOs where possible so frontend card rendering remains consistent.

## Error Semantics

Use the existing backend Problem Details pattern.

Expected cases:

| Status | Example code               | Meaning                                        |
| ------ | -------------------------- | ---------------------------------------------- |
| `401`  | `unauthorized`             | User is not authenticated.                     |
| `403`  | Existing auth/session code | Session exists but cannot access the resource. |
| `500`  | Existing internal code     | Unexpected backend failure.                    |

No special not-found state is expected because this is a collection summary. A user with no goals should receive zero counts and an empty `recent_goals` list.

Example empty response:

```json
{
  "total": 0,
  "active": 0,
  "completed": 0,
  "goal_limit": 3,
  "can_create_goal": true,
  "recent_goals": []
}
```

## Frontend Benefits

Once this endpoint exists, the frontend can replace dashboard all-goals pagination with one bounded request.

Benefits:

- Dashboard load is stable regardless of total goal count.
- Dashboard-to-goals navigation stops sharing an expensive all-goals query.
- Goal limit UI can use backend-owned `can_create_goal` and `goal_limit` values.
- Frontend code can avoid duplicating entitlement and quota calculations.
- The goals list can remain paginated and focused on visible rows/cards.

## Frontend Migration Plan After Backend Support

When the endpoint is available:

1. Add `GoalsSummaryResponse` DTO.
2. Add `getGoalsSummary()` in `src/lib/api/goals.ts`.
3. Add a `goalsQueryKeys.summary` query key.
4. Update `DashboardView` to use `getGoalsSummary()` instead of `listAllGoalsForStats()`.
5. Update goals limit UI to prefer summary/quota fields where available.
6. Keep `listAllGoalsForStats()` only if another feature still needs full client-side goal aggregation.
7. Remove `listAllGoalsForStats()` once no consumer needs it.

## Non-Goals

- Do not add realtime behavior.
- Do not change goal mutation endpoints.
- Do not remove the paginated goals list endpoint.
- Do not return all goals from the summary endpoint.
- Do not make the frontend responsible for entitlement truth if the backend can return it.

## Priority

This is not blocking the immediate frontend performance pass. The frontend can first use short TanStack Query stale times and explicit mutation invalidation.

Backend priority should rise when:

- Users can have substantially more than 25 goals.
- Enterprise/unlimited plans are actively supported.
- Dashboard request count or latency becomes visible in production.
- More dashboard metrics are added.
