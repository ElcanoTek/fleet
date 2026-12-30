# Editing an email on its approval card

Design note. A person can correct an email on the card that asks to send it, and
send their version, instead of asking the assistant to write it again. Recorded
as [ADR-0135](adr/0135-an-email-may-be-edited-on-its-approval-card.md), because it
changes what an approval runs. There is nothing to configure.

## What shipped

### The card

**Edit…** sits beside **Send** and **Cancel** on an outbound email card
(`send_email`, `send_template_email` and a bundle's tools with those suffixes).
It opens To, Cc, Bcc, Subject and the body in place, and the buttons become
**Send edited email** and **Cancel edit**. The sender and the attachments stay
in view and unchanged; "apply to every later call" is not offered while editing.

- **A refusal keeps the card and the text.** The card says what to change
  (**Not sent yet: "alice" is not an email address: correct it or remove it**).
- **The draft is kept** in the page's memory by approval id (`emailEdit.ts`), so
  it survives a new message, a poll, scrolling the card out of view and opening
  another chat. It does not survive a reload or a closed tab: an unsent email
  is not written to browser storage.
- **A card that closes first says so.** If it is decided elsewhere or times out,
  nothing the person wrote is sent, and the closed card shows their text until
  they dismiss it.
- **The settled card shows the email as sent**, marked **Edited**, with the
  replaced fields under **Original email**.
- **In a grouped card**, each email has its own **Edit…**, which opens that
  email's separate card. An edit is never part of a grouped decision, and
  **Approve all** is off while a checked email has unsent changes, because it
  would send the staged email in their place.

### What can be edited

The server decides (`emailEditSurfaceFor`) and says so in the card's
`email_editable`: the fields, their staged text, and the body's format or why it
is locked. What it offers is stored when the card is staged
(`approvals.email_editable_json`), read from that turn's own tools, and the card,
its reloads, the decision and the run all read it from there (`offeredEmailEdit`).
A mail server that only this person connected is not in the server-wide catalog,
so a later look could not find its Cc and Bcc.

| Field | Editable when |
| --- | --- |
| To, Subject | the call carries it |
| Cc, Bcc | the call carries it, or the tool's schema declares it |
| Body, plain text or Markdown | always; it stays plain text, so it may not gain HTML tags |
| Body, HTML | it is text with simple tags (`p`, `br`, `strong`, `em`, lists, headings, links) and no attributes but a link's `href`. The person edits the source beside a live preview |
| Body, designed HTML (tables, styles, images) | no: the card says so and offers the other fields. Turning it into plain text would lose its design |
| Body over 1 MiB, or not in the call (a template's) | no; the card says why |
| Recipients or a body the call carries twice | no; the card says why, and shows the second copy |

The last row is about calls with, say, `text_content` beside `content` or `cc`
beside `cc_emails`. The connector decides which copy it uses, so an edit to one
would leave the other as staged. The names come from the one list fleet keeps of
an email call's arguments (`allowedSelfOwnerEmailKeys`). An argument that is not
on that list is not recognized as a copy.

An email has no **Edit…** at all when its tool has a `pre_tool_use` hook or a card
describer (both judged the staged text, and the decision cannot ask them again),
or when the call spells one of the five arguments twice or in another case.

### The decision

The approve POST takes `email_edits` with the changed fields as text:

```json
{"approved": true, "scope": "once", "email_edits": {"to": "alice@client.example", "subject": "Weekly report"}}
```

Any other key, a null or a value that is not text is refused. So is an edit with a
decline, with a scope other than `once` or with a narrowing. Before anything is
claimed, the edited email is checked:

- each recipient is one address, bare or as `Name <address>`, at a domain with a
  dot, without added hidden characters; at most 100 in a field (or as many as were
  staged); To keeps at least one. A comma or semicolon in a name is refused, because bundle
  senders split a recipient list there;
- the subject is one line of at most 998 characters, the body is at most 1 MiB,
  and neither is empty;
- the edit adds no control character, no direction override and, outside the
  body, no other invisible character. The joiners that Persian, Hindi and
  Bengali text and many emoji need are allowed in a subject and a name. A
  character the staged text already had does not block fixing something else;
- no unfilled `${tool:…}` placeholder, and the values the tool's schema allows;
- the person has not chosen to decline such emails in this chat (a refusal that
  already covered the staged email does not count: pressing Send overrides it,
  as before);
- the bundle's `validate_email_content` accepts it, asked as at staging: a
  validator that cannot be reached does not stop the send, and a server the
  person connected is not sent the body before the approval.

A refusal is a 400 and the card stays pending. An edit that changes nothing is an
ordinary approval. An answer to a request with `email_edits` carries
`email_edit_applied`, false when the card had already closed.

### The record and the run

`store.ClaimApprovalEmailEdited` approves the row and writes
`chat.approvals.email_edit_json` in the same UPDATE, under the same conditions as
any claim, together with the Private choice when the card has one:

```json
{"staged_sha256": "…", "args": {"to_email": "alice@client.example", "cc_emails": null}}
```

`args` holds only the changed arguments, by their name in the call and in its
shape; null means the field was emptied. `args_json` stays the staged call.
`store.ParseApprovalEmailEdit` reads the record and `applyEmailEdit` gives the
arguments as approved. A feature that needs the recipients of an approved email
uses these two and never `args_json` alone.

`approvalExecutionArgs` re-checks the record before the run (the digest, the
fields, their shape and format) and refuses on any mismatch: nothing is sent.

### What the assistant is told

One line after the result, in the conversation and in a patrol's record:

> [fleet] The person edited this email on its card before approving it (changed:
> To, subject). The approved email is their version, not the one in this call's
> arguments; the result says whether it was sent. It is addressed to
> "alice@client.example", subject "Weekly report". Do not report the original as
> sent, and do not send it again unless the person asks. (Written by fleet, not
> the tool.)

A long recipient list ends in "and N more". When the output rules (personal data,
the guardrail) would change the line, it names the changed fields only, and so
does the note after a restart. The audit log
line names the changed fields and never a value.

When the email did not go out (the call failed, or the provider answered with an
error or a status outside 2xx) and the person had changed the body, a second line
carries their body as one JSON string, so a retry the assistant stages starts
from it. It is at most 16 KiB and only what the output limit leaves after the
result. When an output rule would change it, the line says to ask the person for
the text instead.

### What people are shown

Fleet's lines are for the model. The row and the history keep them after the
tool's text, and every surface a person reads leaves them out: the card, the
transcript, the Markdown, HTML and JSON exports and the admin view of a chat. The
card says it in its own words (**Edited**, what was left out, that Stop was
pressed), and an email's answer is read as the provider wrote it, so a rejected
one says **Not sent**. This covers the lines for a narrowed and a stopped call
too (`store.SplitFleetNotes`). A history row says whether fleet added lines
(`fleet_notes`), so a tool cannot hide text by writing a line like fleet's. Rows
written before this release have no such mark and show the line as they did. An
export marks the result of an edited email, because the call above it is the
assistant's version.

**Save as workflow** leaves out the arguments of an edited email, with a marker in
their place.

## Deviations and limits

- Editing designed HTML is not offered. Many branded senders produce exactly
  that, so there the feature corrects recipients and subject only. Editing the
  text runs of a designed email in place, keeping its markup, is the natural next
  step.
- Attachments cannot be removed or added.
- A card staged before the update that brings this offers no edit.
- The card's title still reads **Email sent ✓** when the call ran and the
  provider rejected the email, edited or not; the result under it says **Not
  sent**.
- The terminal chat client and approvals from outside the web page send the
  staged email or decline; they do not edit. They show nothing about drafts.
  A Slack message about an email edited here changes to the approved one
  ([SLACK-APPROVALS.md](SLACK-APPROVALS.md)).
- The time a card waits does not change.

## Tests

`internal/httpapi/approval_email_edit_test.go`,
`internal/store/approval_email_edit_test.go`,
`internal/store/approval_notes_test.go`,
`web/src/app/chat/ui/ApprovalCards.emailEdit.test.tsx`, and
`web/e2e/live/edit-email.spec.ts`, which reads what the run's mail connector
(`cmd/fake-mail`) was asked to send.
