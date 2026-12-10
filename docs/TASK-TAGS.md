# Task tags on the board

What shipped when tags stopped being write-only, what deviated, and what was
deliberately left out. The user-facing description lives in the Operations
Center guide ("Finding things"); this note is for whoever changes the code.

## The gap

Tags (#212) were storable and queryable but invisible. The create form accepted
them, `models.Task` carried them, `TaskFilter.Tags` filtered on them,
`GET /tasks?tag=a&tag=b` narrowed to tasks carrying **both**, and
`GET /tasks/tags` returned the whole catalogue with per-tag counts — and no
surface in the web app ever rendered a tag again. So the one thing a tag is
for, finding the rest of its group, could not be done from the UI at all.

The gap was found while writing the user guide, which is worth recording: the
guide had to describe tags as "stored metadata rather than a control on that
screen", and a sentence that awkward is usually a defect wearing prose.

## What shipped

- **Chips.** A task's tags render on its table row and its phone card, coloured
  from the same hashed palette (`shared/lib/labelColors`) as the chat
  conversation labels, so one tag reads the same everywhere it appears.
- **Every chip is a control.** Clicking one adds that tag to the board's
  filter; clicking a selected one removes it. Tags AND server-side, so each
  addition narrows and each removal widens.
- **A Tags group in the filter bar** — a select that *adds* a tag, plus a
  removable chip per selected tag. The select never holds a value: the board is
  filtered by every chip beside it, not by the last one chosen, and a select
  reading `ops` while `ops + urgent` were applied would misstate the board.
- **Tags count as an active filter**, so **Clear filters** appears and clears
  them. Without that the only way back to the full board was a page reload.
- **`/api/orchestrator/tasks/tags`**, a thin proxy to the existing catalogue
  endpoint. The static `tags` segment wins over the sibling `[taskId]` route,
  so it does not shadow `GET /tasks/{id}` — the same ordering `cmd/fleet/orchestrator_mux.go`
  spells out explicitly for the Go router. `/tasks/tags` requires `view_tasks`
  and is scoped by the same #1082 own-rows rule as the task list, verified by
  `TestTagCatalogueScope` (storage) and `TestTagCatalogueAuthz` (handlers).

Two things underneath had to change:

- **`passThroughQuery` forwards every value of a repeated parameter.** It read
  only the first, which is right for every single-valued filter and wrong for
  `tag`: dropping the second of `?tag=a&tag=b` *widens* the result instead of
  narrowing it — the one direction a filter must never fail in. Single-valued
  parameters behave exactly as before.
- **The phone card's box moved from its `<button>` to the enclosing `<li>`.**
  The chips cannot live inside the card button (see below), so they render as
  its sibling; moving the border, radius and background one level out is what
  keeps them inside the visible card.

## Two decisions worth keeping

**A chip is a `<button>`, and on the phone card it is NOT inside the card
button.** The card is itself a `<button>`, and a control nested inside a button
has invalid accessibility semantics however it is marked up — assistive
technology can expose only the outer "View task" control, or make the tag
action ambiguous. The first version dressed the chip as a `<span
role="button">`, which dodges the HTML parsing rule and keeps the actual
problem. Siblings, not children. `TasksTable.test.tsx` pins this.

(The table row was also `role="button"` and nested real buttons — run now,
delete. That predated this change and was left alone rather than widening the
PR. It was revisited after the #2102 QA round: neither the row nor the card is
a button now, the task's name is the one control that opens it, and a click
elsewhere on the row or card is handed to that control. See "Clickable rows
and cards" in `docs/WEB-UI-RULES.md`.)

**The catalogue has a TTL, not a fetch-once and not a fetch-every-reload.**
`GET /tasks/tags` is a `GROUP BY` over every task's tag array. Fetching it with
the dashboard's 30s refresh would pay for that constantly to catch a list that
changes only when somebody retags something; fetching it once per activation
left a tag created later, on a task not on the current page, unreachable until
a full reload, because `active` stays true for the whole signed-in session.
`TAG_CATALOGUE_TTL_MS` (5 minutes) bounds both. The gap it leaves is closed
from the other side: `tagOptions` is the catalogue **unioned with the tags on
the listed tasks**, so a brand-new tag is selectable the moment a task carrying
it appears, without waiting for the refresh.

## Honest scope

- **The catalogue is scoped like the board.** The catalogue is scoped exactly
  like the board (own rows unless the fleet-wide grant), so a non-admin's
  dropdown offers only tags on their own tasks and a chosen tag never filters
  down to nothing; for an admin the board and the dropdown are both fleet-wide.
  The endpoint was global before this change (#212) and was scoped here
  because the board newly exposes it to every signed-in user: an unscoped
  catalogue would have let a scoped user learn other principals' tag names and
  per-tag counts.
- **No tag counts in the UI.** The catalogue returns per-tag counts, but
  surfacing numbers in a filter control adds visual noise and would need its
  own refresh story as tasks change. Counts are deferred rather than rejected;
  names only.
- **Not shipped:** tag management from the board (renaming or deleting a tag
  across tasks — retagging is per-task, through the form or
  `POST /tasks/{id}/tags`), and no tag filter on the Upcoming or Sleeping
  panels.
