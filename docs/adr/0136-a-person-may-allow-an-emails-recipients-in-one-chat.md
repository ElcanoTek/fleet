# ADR-0136: A person may allow an email's recipients, in one chat

- **Status:** Accepted
- **Date:** 2026-12-30
- **Deciders:** fleet maintainers
- **Relates to:** [ADR-0135](0135-an-email-may-be-edited-on-its-approval-card.md)
  (the edited email is the one a choice is about),
  [ADR-0083](0083-a-settled-approval-card-may-start-a-turn.md) (which turns a resume
  carries on), [ADR-0115](0115-chat-administration.md)
  (an administrator's message is not the owner's).
- **Design note:** [`EMAIL-GRANTS.md`](../EMAIL-GRANTS.md)

## Context

An email to anyone but the chat's owner stages a card in every approval mode,
Autonomous included. A patrol that writes to the same client every Monday
therefore waits every Monday for a click that is always the same. The only way
around it is to approve every later email in the chat, whoever it goes to.

What the person decides on such a card is mostly one thing: may this chat write
to these people. That can be remembered without giving up the rest.

## Decision

The owner of a chat may, with the click that sends an email, allow its
recipients for later emails in that chat: a **grant**, for an exact address or
for a whole domain.

1. **It replaces the click and nothing else.** Every other check runs first and
   can still refuse: argument checks, blocked tools, a chat's standing refusal,
   the email's files and body, the bundle's validator.
2. **Every recipient must be covered**, by a grant or by being the owner: To,
   Cc, Bcc and reply-to. An email that is not read with certainty stages its
   card: a display name, a custom sender, an argument fleet does not know, a
   name written twice, a template, or any value that is not the plain shape its
   argument has, down to a line break in the subject.
3. **A grant is narrow.** One chat, one person, one tool of one connector
   account, and the Private choice it was given with. A domain matches itself
   only, and a domain where anyone can get an address (a mail provider, a mailing
   list host, a relay), or an ending many owners share, cannot be allowed. The
   list of those is never complete, so the card says what a domain means: anyone
   with an address there.
4. **Only turns acting as that person use it**: a message they send from the
   web, their own patrol, and fleet's turn after a card when every card it
   carries on came from such a turn. Who started the turn is recorded by the
   server where the turn starts, and any turn not named asks.
5. **Only a press in the web UI makes one.** The approve request says who to
   allow; the server takes it from a browser session only, for the email's own
   recipients only. No tool can make, widen or propose one, and no other way of
   answering a card can.
6. **It is checked where it is spent.** The grants, the person's ownership and
   account, and the count are read under the chat's row lock in the transaction
   that writes the receipt, so removing one holds from the next email on.
7. **At most 20 emails in 24 hours per chat.** Then the card returns and says
   why.
8. **Every such email leaves a receipt** naming the grant, with a way to remove
   it.
9. **It ends** with the chat's ownership, the person's account or the chat, and
   when an administrator rewrites or renames a patrol in the chat, which the
   chat then says. A branch starts without.

## Consequences

- The rule "an email to someone else always asks" becomes "asks, unless the
  chat's owner allowed every one of its recipients in this chat". The approval
  mode does not matter to it.
- A person who allows a client's address answers for what later emails to it say:
  they read the first one, not the next. The receipt and the daily limit are
  what they have afterwards.
- A connector whose email arguments fleet does not know never uses a grant. A
  new argument name has to be added on purpose, with the shape it holds.

## Alternatives considered

- **Allow in the approval mode or for the whole workspace.** Both allow far more
  than the person looked at.
- **Let the assistant propose it.** The text of an email or a web page the
  assistant reads could then ask for it.
- **Store it with the patrol.** The same chat's other turns would still ask, and
  a patrol that is deleted and set up again would lose it.
- **Match subdomains.** `mail.client.example` is often run by someone else.
