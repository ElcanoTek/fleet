# Conversation titles: placeholder, automatic title, kept names

How a chat gets its name, and which names the automatic title may replace.
Written for QA round #2102 (finding A2): a patrol chat created with the
patrol's name was renamed by its first run's automatic title.

## The rules

- **A chat created without a name** carries the placeholder
  `New conversation` (`defaultConversationTitle`, `internal/httpapi`). When
  its first message is admitted it gets an instant heuristic title
  (`maybeSetPlaceholderTurnTitle`, `agent.HeuristicTitle`), and after the first
  reply the automatic title (`SuggestTitle`, on by default, `FLEET_AUTO_TITLE`
  or the admin setting) replaces that.
- **A title given at create is a stand-in by default.** It is shown until the
  first reply, then the automatic title replaces it. The web client's own
  stand-ins work this way: the message excerpt `POST /chat` sends for an
  ordinary new chat, the draft excerpt when Share makes a chat before its
  first message, and a project's **New chat** (a translated
  `New conversation`, which the server does not recognise as its
  placeholder).
- **A locked title is never replaced by the automatic title**
  (`conversations.title_locked`, the flag #302 added for manual renames). The
  first-turn titling skips a locked chat without calling the titling model,
  and `store.UpdateTitle` refuses to overwrite one (for a rename during the
  turn). A title is locked by:
  - a manual rename (`POST /conversations/{id}/rename`, the admin rename);
  - `POST /conversations` with `keep_title: true` and a `title` that is
    neither empty nor the placeholder. The title is then capped at 200 bytes
    at a rune boundary, like a rename. Plain and project chats alike; a keyed
    create's retry answers with the same locked chat.

  A locked title is replaced only by a manual rename, which keeps it locked.
  Nothing unlocks a title.

## For API clients

Send `keep_title: true` with `title` on `POST /conversations` when the title
is the chat's name, for example a chat made for a job, a ticket or a patrol:

```json
{ "title": "Morning pacing sweep", "keep_title": true }
```

Without `keep_title`, the title is a stand-in and the first reply renames the
chat (when automatic titles are on, the default). `keep_title` has no effect
on an empty title or on `New conversation`. `POST /chat` has no such flag:
the `title` of a chat it creates is always a stand-in.

The lock is opt-in on purpose. An open tab keeps running the web bundle it
loaded until it reloads, and a Home Screen app can resume days later on an
old bundle; those send stand-in titles without any flag. Had every create
title been locked by default, their stand-ins (a translated placeholder, a
draft excerpt, the Patrols form's "Recurring Patrol") would have been locked
for good, since nothing unlocks a title.

## Who sends what (web client)

| Caller | Request | Title |
| --- | --- | --- |
| Ordinary new chat (first message) | `POST /api/chat` | message excerpt: stand-in |
| Share before the first message | `POST /api/conversations` | draft excerpt or `New conversation`: stand-in |
| Project **New chat** | `POST /api/conversations` | translated `New conversation`: stand-in |
| Patrol Launchpad | `POST /api/conversations` | the patrol's name, `keep_title` |
| Patrols page, **A new chat** | `POST /api/conversations` | the label, `keep_title`; with no label, the placeholder name ("Recurring Patrol"): stand-in |
| Settings → Personas, **Start patrol** | `POST /api/conversations` | the suggested patrol's title, `keep_title` |
| Branch | `POST /api/conversations/{id}/branch` | none (`<parent> (branch)`), or a translated `{0} (branch)` from a teammate's chat: not locked |

## Deliberately unchanged

- **Branches** are not locked, whatever `title` the branch request carries.
  A branch has history, so its first turn is not auto-titled anyway; only a
  branch cut back to no history (an edited first message) would be.
- **Webhook chats** are named `agent.HeuristicTitle(prompt)`, a generated name
  that stays open to the automatic title.
- **"Discuss this run"** (`internal/webui/orchestrator.go`) sends
  `Discuss run: <task>` with a seed message and no `keep_title`; a seeded
  chat's first turn already has history, so it is not auto-titled.
- **Imported conversations** (`fleet import`, the one-time legacy import)
  carry no lock: the legacy data has no such flag, and an imported chat
  normally has history, so it is not auto-titled.
- No migration: the existing `title_locked` column carries the new meaning.
  The lock reaches the store through the create's context
  (`store.WithLockedTitle`), beside `store.WithNewConversationID`, so the
  create functions' signatures stay as they are.
