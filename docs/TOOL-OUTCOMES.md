# What a tool call's result means: outcome classification

## Why

The run loop marks a tool result as an error or not. A gate that stages a card
(an approval, an email preview, a proposal) answers the call through the
blocked path, so its result carries the error mark although it did exactly what
it is for. The chat's audit ledger (`chat.tool_call_log`) copied that mark, so
every `preview_email` and `schedule_task` call, and many `chat_patrol` and
`manage_tasks` calls, were recorded as `is_error = true`. An error rate read
from the ledger was mostly successes.

## What shipped

`agentcore.ClassifyToolOutcome` (`internal/agentcore/tool_outcome.go`) puts a
finished call in one of ten outcomes. The first four are not errors:

| Outcome | Meaning |
|---|---|
| `succeeded` | The result was not marked as an error, or `propose_memory` said no card was due |
| `awaiting_approval` | An approval card was saved and shown |
| `preview_displayed` | An email preview card was saved and shown |
| `proposal_staged` | A memory, note, skill or model-switch card was staged |
| `validation_failed` | The arguments or content were refused (`*_REFUSED`, `UI_INVALID`, the bundles' email lint codes such as `EI003` and `EM002`) |
| `credential_rejected` | The service refused the credential |
| `policy_denied` | A gate, a guard, a missing capability or the user's own setting said no |
| `cancelled` | The run ended before the call ran or finished |
| `execution_failed` | Everything else that was marked as an error |
| `unknown_outcome` | It failed and may have taken effect (`callOutcomeUnknown`) |

`deriveToolCallEntries` writes `is_error` from the outcome.

**The words alone are never enough.** Any failing tool can print
`APPROVAL_REQUIRED`. An approval, preview or model-switch card counts only when
the text is the gate's own success wording **and** the id in it is one that this
turn saved and announced: the turn buffer keeps the `approval_id` of every
`tool.approval_required` frame, which is sent only after the row is written.
`APPROVAL_REQUIRED: … could not stage`, `PREVIEW_FAILED` and `APPROVAL_BLOCKED`
(which names another call's card) stay errors. A memory, note or skill proposal
is recognised by its gate's prefix on that gate's own tool, whose results are
all written by the gate. Anything unrecognised stays an error.

## Limits

- The ledger stores only `is_error`. The outcome itself has no column: that
  needs a migration, which was left out of this change on purpose.
- Among errors the category is read from the text, best effort. It never
  decides `is_error`: a wrong guess moves a failure between two kinds of
  failure.
- `is_error` changes for new rows only. Older rows keep the old meaning, so an
  error rate drops at the upgrade without anything having improved.
- The model still sees the same result, with the same mark, and the chat's
  escalation signals keep their own rules (`internal/httpapi/escalation.go`).
