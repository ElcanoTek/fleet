# "Don't ask again" for an email's recipients

Design note. The owner of a chat can say, on an email's approval card, that later
emails in this chat to the same people need no card. Such a choice is called a
**grant** in the code. Recorded as
[ADR-0136](adr/0136-a-person-may-allow-an-emails-recipients-in-one-chat.md).
There is nothing to configure.

## What shipped

### The choice

An outbound email card the chat's owner may answer has a box, **Don't ask again in
this chat for these recipients**, off by default. Ticked, it offers:

- **Only `ann@client.example`**: every other person on the email, by exact
  address. This is what it starts from.
- **Anyone with an address at `client.example`**: their domains. A recipient at a
  domain that cannot be allowed whole (below) stays an exact address, and when all
  are, this option is not there.

It is about the email as it will be sent: when the person edits the recipients on
the card, the choice follows. The rest of the email is read as the assistant wrote
it, since that is what its next one starts from. When the person changes
**Private** on the card, the choice is withheld and the card says why: a grant
holds for emails as private as the one it was given on, and the next email would
come without the change. Nothing is stored until **Send**; one transaction
approves the card and stores the grants, so neither exists without the other. It
cannot be combined with "apply to every later call".

The card offers nothing when no grant could let such an email go: a custom sender,
a recipient with a display name, a reply-to outside the choice, a template email,
an argument that is not plain (below), a tool the bundle
keeps to a decision per call (`critical_tool_no_session_approval`) or out of
Autonomous mode (`critical_tool_autonomous_blocked`), a tool on a server the
person connected themselves, or the inline HTTP and A2A tools.

### When an email goes without a card

`approvalStager.tryEmailGrant` runs last before a card would be staged. By then
the email has passed everything a card would have needed: argument checks, a
"deny all" in the chat, its files and body, the bundle's
`validate_email_content`. It goes only when all of this holds:

| | |
| --- | --- |
| The turn | acts as the person who gave the grant (below) |
| The chat | is theirs, and their account is enabled |
| The call | is the same tool on the same connector and account |
| Private | the email's own `private` argument matches the choice the grant was given with |
| Recipients | To, Cc, Bcc and reply-to are each covered, or are the owner; at least one needed a grant |
| The email | is read with certainty (`emailgrant.Parse`), both as the model wrote it and as the card would show it |
| The count | fewer than 20 emails went this way in the chat in the last 24 hours |

`emailgrant` compares addresses in one form: ASCII, lower case, `local@domain`,
the local part with letters, digits and `. _ + - '` only. An address that has no
such form (a display name, a quoted local part, `%` or `=` in it, another script,
a punycode label, an IP address) is never covered. A domain matches exactly; a
subdomain is another domain.

**The whole email is read, not only its recipients.** Each argument has to be one
of the names in `emailgrant.arguments`, once, and its value exactly the shape that
name has:

| | |
| --- | --- |
| Recipients, reply-to | text, or a list of text |
| Subject, content type, body file | one line of text: no line break, control, direction or invisible character |
| Bodies | text, line breaks included |
| Attachments | paths, or objects with the known keys, each one line of text |
| Private | true or false |
| Custom sender | empty |
| Template arguments | never: the person allowed emails whose text a card shows |

Anything else (an object where text belongs, a number, a nested recipient) brings
the card back.

**Domains that cannot be allowed whole.** Where anyone can get an address, "anyone
at the domain" is anyone. `PublicDomain` refuses a mail provider's name under any
ending (`yahoo.*`, `outlook.*`, `zoho.*`, `mail.*`), about 750 other domains by
name, and any ending that many owners share, such as `co.uk` or `github.io` (the
public suffix list in `golang.org/x/net`). The domains by name are of four kinds:
mail providers (telecoms with customer mailboxes included), mailing lists and
groups (`googlegroups.com`), relays and aliases (`privaterelay.appleid.com`,
`duck.com`), and mail-in addresses of apps (`boards.trello.com`). **No such list is
complete.** A host it does not know is offered as a domain, which is why the option on the card says "anyone with an
address at". The web has the same names, without the public suffix list, for the
recipients a person types; for the email as staged the server says which domains
may be offered.

The approval mode does not matter: this works in Manual, Auto-approve and
Autonomous.

### Which turns

Decided where the turn starts (`chatRequest.mayUseEmailGrants`), never from
anything the model or a message says:

| Turn | May use a grant |
| --- | --- |
| The owner's message from the web UI, sent at once or from the queue | yes |
| The owner's own patrol or timer, on schedule or **Run now** | yes |
| Fleet's turn after a card is answered | when every card it carries on came from a turn that could |
| A turn that took in a message sent mid-reply from another client | no, from that moment, and neither may the turn after a card that waits in the chat |
| Another participant's message or patrol in a Multiplayer chat | no |
| An administrator's message, and a turn continuing one | no |
| A webhook | no |
| An API key, the terminal client, an editor | no |
| A form a countdown submitted | no |

### The receipt

The email leaves a record card like an Autonomous action's: **Email sent without
asking**, with the email, which address or domain allowed it, and **Remove** for
each. Its row is written before the call, so a send that failed or never ran says
so. Past the limit, the card that returns says that 20 emails already went.

A patrol run's result ([PATROL-ALERTS.md](PATROL-ALERTS.md)) is about its turn, not
its email: a run whose email went without a card, failed at the email service,
waits on a card or was refused finished like any other. The receipt or the card
says what became of the email.

### Seeing and removing

- **Patrols & timers** in the chat, and each of the person's own patrols on the
  **Patrols** page, beside the approval mode: this chat's grants.
- **Settings → General → Emails sent without asking**: all chats.
- The receipt itself.

The web shows a grant as held only while the list has it: the card it was given on,
receipts and lists all read the same one, and a receipt says **Removed** only once
the list was read after the receipt appeared, or the server confirmed a removal.

Removing takes the same row lock a send does, so once it is confirmed no later
email relies on the grant, also in a turn that is running.

### When a grant ends

The chat changes owner; the account is disabled or deleted; the chat goes to the
recycle bin (it stops there and is not brought back by a restore); an administrator
changes the instructions or the name of a patrol in the chat, both of which every
run is given (a new schedule, a pause or a resume leaves the grants). That last one
the owner did not ask for, so the chat says it, also when the administrator chose
not to announce the edit. A
branch or a copy of the chat has none.

## Data and API

- `chat.email_grants`: one row per chat, person, tool, connector account and
  address or domain.
- `chat.approvals.email_grant_json`: on a receipt, the grants it relied on; these
  rows are also what the daily limit counts. `email_grant_held`: why a covered
  email asked. `grants_apply`, and the same column on `chat.chat_input_queue`:
  whether the turn that staged a card could use grants, for the turn after it.
- `POST /conversations/{id}/approvals/{approval}` takes
  `"email_grant": {"addresses": [...], "domains": [...]}` with an approval of
  scope `once`, from a browser session only. The entries must be this email's own
  recipients or their domains, and cover all of it. The answer carries
  `email_grant_given` when they were stored.
- A pending card carries `email_grant_offer` (the people on the email, and which of
  their domains may be allowed) and `email_grant_held`; a receipt
  carries `email_grants`.
- `GET /email-grants` lists the caller's; `DELETE /email-grants/{id}` removes one
  (204 also when it is already gone).

The audit log says when a grant is given, used and removed, with ids and counts
and no address.

## Limits

- The limit counts emails fleet handed to the connector, sent or not. One that was
  refused before that does not count.
- A person who allows an address answers for later emails they have not read. In a
  Multiplayer chat, what others wrote is part of what the owner's own turn or
  patrol works from.
- The email's display names and the connector's own default sender are not
  checked: a grant is about where the email goes.
- A grant for an email sent as private does not cover an ordinary one, nor the
  other way round.
- Emails staged on a card before this version keep their card; nothing about them
  changes.
- A grouped card, the terminal client and an answer from a chat app send or
  decline; they do not offer the choice.
- After a restart of fleet's own turn that turns on a connector, the turn asks.

## Deferred

- Allowing recipients while setting up a patrol, in the Launchpad or in the patrol
  form. For now the first email asks.
- A different daily limit per workspace.

## Tests

`internal/emailgrant/emailgrant_test.go` (reading and matching),
`internal/store/email_grants_test.go` (storage, the limit under concurrent sends,
every way a grant ends), `internal/httpapi/email_grants_test.go` (each kind of
turn from its request to the staged email, each email that asks, who may give
one), `web/src/app/chat/ui/EmailGrants.test.tsx`, and
`web/e2e/live/email-grants.spec.ts`, which reads what the run's mail connector
(`cmd/fake-mail`) was asked to send.
