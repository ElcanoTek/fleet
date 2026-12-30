# ADR-0135: An email may be edited on its approval card, and that version is the approved one

- **Status:** Accepted
- **Date:** 2026-12-30
- **Deciders:** fleet maintainers
- **Relates to:** [ADR-0089](0089-an-approval-may-narrow-a-declared-list-argument.md)
  (widened here for one kind of call), the "Governance is one core" invariant
  in `AGENTS.md`.
- **Design note:** [`APPROVAL-EMAIL-EDIT.md`](../APPROVAL-EMAIL-EDIT.md)

## Context

ADR-0089 says what an approval may run: the staged call, or that call with one
declared list argument narrowed to a subset. It rejected free edits, because an
edit could add a record nobody reviewed or change a price.

An email is different in the way that matters. The person reads the whole of it
on the card, and To, Cc, Bcc, Subject and the body are plain text they can judge
by themselves. Nobody else has to review what they type: they are the reviewer.
Meanwhile a typo in an address costs a decline, a message to the assistant, a
model turn and a second card, and the rewritten email may differ in other places
too.

## Decision

The person who may approve an outbound email card may change its recipients,
subject and body there, and approve that version.

1. **Five arguments, nothing else.** `to_email`, `cc_emails`, `bcc_emails`,
   `subject` and `content`. Attachments, sender, reply-to, account, template,
   format and every other argument run as staged. A field the call does not
   carry cannot be edited, except a Cc or Bcc its tool declares. A field the
   call carries twice cannot be edited either. What a card offers is fixed when
   it is staged.
2. **Approve once, by the approver.** An edit goes with an approval of scope
   `once`. It is refused with a decline, a wider scope or a narrowing.
3. **Checked before the claim.** The edited email meets what a staged one
   meets, on the whole edited call: recipient format, a non-empty subject and
   body, size, unfilled placeholders, the tool's own allowed values, a standing
   refusal in the chat, and the bundle's `validate_email_content`. A refusal
   leaves the card pending.
4. **Recorded in the claim.** `approvals.email_edit_json` is written in the
   UPDATE that approves the row: the changed arguments as approved, and the
   digest of the staged call they were made to. `args_json` stays the staged
   call.
5. **Re-checked at execution.** The digest must match the staged call, each
   argument must be editable on it, in the call's own shape and valid. Any
   mismatch refuses the run. The staged email is never sent instead.
6. **The model is told** in one labelled line which fields changed and the
   final recipients and subject, and, when the email was not sent, in a second
   one their body. People are shown the tool's own answer without these lines.
7. **Not where something else judged the staged text.** An email tool with a
   `pre_tool_use` hook or a card describer is not editable: both read the
   staged arguments, and neither can be asked about the edited ones from the
   decision.

## Consequences

- The invariant becomes: an approval runs the staged call; or that call with one
  declared list narrowed (ADR-0089); or, for an outbound email, that call with
  the recipients, subject or body the approving person wrote on its card.
  Nothing else about a staged call can change between the card and the run.
- `args_json` alone no longer says what an approved email was. A reader that
  reports one must lay `email_edit_json` over it; the assistant's record of
  settled actions and the settled card do.
- An email can go to an address that the assistant never proposed. The person
  who approves typed it, on an email they had before them.

## Alternatives considered

- **Re-stage the edited email as a new card.** Two cards for one decision, and
  the second shows the person only what they have just written.
- **Overwrite `args_json`.** Simpler to run, but the record of what the
  assistant staged, and so of what the person changed, would be gone.
- **Edit any critical call's arguments.** Rejected for ADR-0089's reasons, which
  still hold: fleet cannot say what another tool's argument means, nor can the
  card show it.
