# ADR-0137: Approvals can be answered from a linked chat app

- **Status:** Accepted
- **Date:** 2026-12-30
- **Deciders:** fleet maintainers
- **Relates to:** [ADR-0036](0036-sandboxed-file-tools-and-host-io-exceptions.md)
  (host-side brokers), [ADR-0001](0001-one-governed-run-loop.md) (one governed
  run loop)
- **Design notes:** [`SLACK-APPROVALS.md`](../SLACK-APPROVALS.md),
  [`TEAMS-APPROVALS.md`](../TEAMS-APPROVALS.md)

## Context

A card waits until its person opens fleet. People asked to approve or reject
from Slack or Teams. That is a decision arriving without a fleet session, made
on a copy of the request in somebody else's product.

## Decision

1. **The app vouches for a person, and fleet decides.** A press is accepted when
   the app signed it and it came from the one app user the account linked
   itself to. Linking needs a signed-in fleet session and that app user, with a
   single-use code. Addresses and names are never matched.
2. **No second approval path.** A press becomes the web's own request, made in
   the process as the linked account through the same membership and read-only
   middleware and the same `decideApproval`, for one call only. The principal
   (`messenger`) carries the id of the account that was linked, like a user API
   key, so a later account at the same address is refused.
3. **Approve only what is shown whole.** The kinds of card that may be approved
   there are named one by one, and the message must hold every argument. An HTML
   email counts as shown only when nothing in it says how it looks: paragraphs,
   line breaks, bold, italics, headings, lists and links, and no attribute but a
   link's address. Working out what a design looks like was tried first, then a
   list of harmless styles and tables with their room added up. Each time an
   email was found that passed and still misled, so there is no such list. Files are named, not shown. fleet keeps a fingerprint of
   what it showed, puts it in the buttons, and checks it at the press.
4. **A locked-down chat sends no content**, and is decided in fleet. One that is
   locked down later loses the content and the buttons it sent.
5. **The database is the queue.** Staging writes a row and returns. One worker
   sends, and compares sent messages with their cards, so every way a card can
   be settled reaches the app without knowing about it.
6. **Credentials stay in the fleet process**, outside connector processes, the
   sandbox, the model's context and logs. Requests go to the app's fixed host.
   Where the app names the address itself (Teams), only its documented host is
   accepted.
7. **The operator turns it on** by configuring an app. Without one there is no
   route, setting or message.

## Consequences

- The text of a request is stored in the app's history. The setting says so
  before a person links.
- An account's approvals are as safe as the linked app session.
- Sending is a fixed host-side operation like the notifications in ADR-0036; it
  is not a tool, and a model cannot call or address it.
- A second app implements `messenger.Channel` and adds no approval code. Slack
  and Microsoft Teams are the two there are.
- A person may link more than one app. Each gets a message, and the first answer
  settles all of them.
- A message can be sent twice when the app's answer is lost. The claim in the
  database still lets the action run once.

## Alternatives considered

- **Signed one-time links in the message.** Anybody who has the link decides,
  and a preview fetch may press it.
- **Matching people by email address.** Needs a wider scope, and an address is
  not proof of the same person.
- **An existing Slack connector.** It belongs to a person or the workspace, the
  model can use it, and it cannot receive a press.
- **Sending from the staging code.** A slow app would delay the turn, and a
  restart would lose the message.
