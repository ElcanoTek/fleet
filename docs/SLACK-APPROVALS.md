# Approving from Slack

A person links their own Slack account in **Settings → General**. When a card
waits for them, the bot sends them a direct message that shows what will
happen, with **Approve**, **Reject** and **Open in fleet**. Pressing a button is
the same decision as pressing it on the card in fleet, and the message then
says what became of it.

It is off, and nothing about it is shown, until the operator connects a Slack
app. It is not a way to chat with fleet in Slack. Decision record:
[ADR-0137](adr/0137-approvals-from-a-linked-chat-app.md).

It is separate from [approval alerts](APPROVAL-ALERTS.md), which can post a
notice to a Slack channel through a connector and never carry the request.

## Set it up (operator)

You need a public `https://` address for fleet and permission to install an app
in your Slack workspace.

1. Go to <https://api.slack.com/apps>, choose **Create New App → From a
   manifest**, pick the workspace, and paste this with your own address in the
   two URLs:

   ```yaml
   display_information:
     name: Fleet
     description: Approve or reject what Fleet wants to do
   features:
     app_home:
       home_tab_enabled: false
       messages_tab_enabled: true
       messages_tab_read_only_enabled: true
     bot_user:
       display_name: Fleet
       always_online: true
     slash_commands:
       - command: /fleet
         url: https://fleet.example.com/webhooks/slack/commands
         description: Link or unlink your Fleet account
         usage_hint: link CODE | unlink
         should_escape: false
   oauth_config:
     scopes:
       bot:
         - chat:write
         - commands
   settings:
     interactivity:
       is_enabled: true
       request_url: https://fleet.example.com/webhooks/slack/interactions
     org_deploy_enabled: false
     socket_mode_enabled: false
     token_rotation_enabled: false
   ```

2. **Install to Workspace**.
3. Put two values in `fleet.env`:

   ```sh
   FLEET_SLACK_BOT_TOKEN=        # OAuth & Permissions → Bot User OAuth Token (xoxb-…)
   FLEET_SLACK_SIGNING_SECRET=   # Basic Information → App Credentials → Signing Secret
   ```

   The **Open in fleet** link needs fleet's public address, `FLEET_PUBLIC_BASE_URL`
   (or `FLEET_PUBLIC_URL`). Without it the message has no such button.
4. Restart fleet. The log says `approvals in Slack: enabled`, and everybody
   sees **Approve from Slack** in Settings → General. With only one of the two
   values set, the log says so and the feature stays off.

The two scopes are all it asks for: `chat:write` sends and updates its own
messages, `commands` provides `/fleet`. It cannot read messages, list people or
see email addresses. fleet calls three methods: `auth.test`,
`chat.postMessage` and `chat.update`.

The command must be called `/fleet`: that is the name fleet tells people to
type. If another app in the workspace has it, Slack runs the newest one.

The single-box Caddyfile and the Helm chart already pass `/webhooks/*` through.
If a firewall in front of fleet only admits known addresses, it has to admit
Slack's requests to the two paths above.

Both names also cover their old `CUTLASS_` and `CHAT_` spellings: fleet keeps all
of them out of connector processes, so a connector in your bundle cannot use a
variable of any of these names for its own Slack credentials.

When fleet connects, or connects again after a break, it announces the cards
that were staged in the last hour. An older one waits in fleet without a
message.

To turn it off, remove both values and restart. Messages already sent keep
their last look, and their buttons then do nothing.

## What a person sees

**Linking.** Settings → General → **Link Slack** shows a command such as
`/fleet link 7KQ2M-XW9PA`. Typing it in Slack links that Slack account. The
code is made for the signed-in fleet account, works once, lasts 10 minutes, and
a new one replaces the last. So a link needs both a fleet session and a Slack
session. fleet never matches people by email address or name. One Slack account
(workspace and user id) belongs to one fleet account, and one fleet account to
one Slack account.

**Ending it.** **Unlink** in Settings or `/fleet unlink` in Slack. Disabling or
deleting the fleet account ends the link too, and a later account at the same
address does not get it back. Messages that were waiting lose their content and
their buttons.

**Muting.** The switch in the same row stops new messages. It is separate from
**Approval alerts**. Messages already sent keep working.

**Language.** Messages use the interface language of the browser that linked,
and follow it when Settings is opened in another one.

## What the message shows

| Card | Message | Approve |
|---|---|---|
| Email with its text in the call | To, Cc, Bcc, From, subject, the whole body, the names of the attachments, every other argument | yes, for plain text and for a plain letter in HTML |
| Shell command | the whole command and every other argument | yes |
| Connector call | the readable card when the connector provides one, and always every argument by name | yes |
| Any of these that does not fit | the start of it, and a note | no |
| A list to narrow, a group of cards, a schedule, connector suggestions, connector building, a browser session, a template email | what there is to show, and a note | no |
| Any card in a locked-down chat | that something waits, and a link | no, and no Reject |

Approve is only offered on a message that shows the whole call: every argument is
on it, by fleet's label or by its own name, or there is no Approve. The buttons
carry a fingerprint of the call they were drawn for, and a press counts only
while the card still has it.

- **HTML emails** are shown as text. Approve is there only for a plain letter:
  words in paragraphs, headings, lists, links and simple tables, dark letters on
  the white they come on, with ordinary fonts, sizes and spacing. fleet does not
  work out how a design would look. It accepts a short list of tags, attributes
  and style values (`internal/mailtext/grammar.go`), and one thing outside it
  takes Approve away. So an email with a colour behind the text, a picture, a
  button, a style sheet, a `class`, struck-out words, raised or lowered letters,
  pale letters such as `#999`, a comment or a tag left open is approved in fleet.
  Most designed newsletters are of that kind, and so is a table with a shaded
  head.
- **Empty space can mislead too**, so it is added up over everything between two
  words, and between a word and the edge of the page (`internal/mailtext/mailtext.go`).
  Approve goes away when there is
  - more than 160 px on the two sides of a word together, more than 200 px or
    three breaks, lines or empty blocks between two words, or more than three
    hard spaces;
  - less than 8 px of padding between two cells of a row (12 px without a line
    between them, and more for large letters), too little between a word and a
    line that stands beside it, a cell in such a row with a line break or a block in it, or a table or a
    word that is wider than an 800 px page;
  - less room than one letter's height with a line between the cells, or one and a
    half without, in a table that is too wide for one line on a phone: there the
    cells stand beside each other as columns;
  - less than 18 px or more than 60 px for the markers of a list, or no room for
    its longest number;
  - a word smaller than 0.8 or larger than 1.25 times its paragraph.
- **How a letter reads in Slack.** A link has its address beside it. Only one
  that shows its own address, with a space or a line end on both sides, stands
  alone. The cells of a table row are separated by `|`, and an empty one is `—`.
  A hard space is a space; any other special space takes Approve away. A note
  says that formatting is not shown.
- **An email that does not say whether it is HTML** and contains tags or comments
  comes without Approve, and so does one of a type fleet does not know.
- **How this is tested.** `web/e2e/live/mail-text.spec.ts` makes thousands of
  letters at random from more than the grammar allows, lays out the ones fleet
  accepts in Chromium, 360 and 800 px wide, and compares the whole text and
  measures room, sizes and overlaps. Other mail programs are not measured; where
  they are known to differ (no doctype), both ways have to pass.
- **Attachments** are listed by the name the recipient sees and, when it is
  another, the file, with its size while the card waits:
  `Invoice.pdf (hr/salaries.xlsx, 12.4 KB)`. **What is in a file is neither shown
  nor checked**: an Approve covers whatever the file holds when the email is sent.
  Open the chat to look at it first. A file outside the chat's workspace takes
  Approve away.
- **The Private box** of an email card is not in Slack. An email approved there
  goes out as the assistant asked: privately only if the call says so, which the
  message then shows as `private`. To choose, approve it in fleet. The message
  then shows the choice that was used.
- **Editing an email** ([APPROVAL-EMAIL-EDIT.md](APPROVAL-EMAIL-EDIT.md)) is only
  in fleet. Approve in Slack always sends the email as it is on the message.
- **Limits.** Slack takes 50 blocks of at most 3,000 characters. fleet also
  keeps the whole message under 12,000 characters, because Slack refuses larger
  ones although it documents no total. That is about 9,000 characters of email.
- **Text is text.** `&`, `<` and `>` are escaped and values are sent as plain
  text, so nothing in a request can become a link, a mention, bold text or a
  button. Characters that are invisible or reverse the reading order are
  spelled out, such as `\u200b`, except the joiners that a script or an emoji is
  written with.
- The notification and the lock screen only say that something waits.
- Previews of an email and the offer to switch to a stronger model send no
  message: neither waits for a decision.

## What a press does

1. fleet checks Slack's signature over the raw body in constant time, refuses a
   request older than five minutes or larger than 512 KiB, and answers at once.
   The work happens afterwards.
2. The message, the workspace, the app and the Slack user must all match the
   message fleet sent. Anybody else's press is ignored and logged.
3. fleet makes the same request the web makes, as the linked account, always
   for this one call. So the account must still exist, be enabled and not be
   read-only, and the card must be theirs, still waiting and not expired. A
   press never creates a standing approval.
4. The approval records `decided_via = slack`, and the card in fleet says
   **Approved in Slack**. A chat that is open in fleet shows it within about five
   seconds, for a person who has linked Slack. A tab that was open before they
   linked learns of the link when they come back to it, or within five minutes.

If the chat is locked down after the message went out, or the person can no
longer open it (it was deleted, or they left it), a press decides nothing. fleet
also takes the content and the buttons off such a message by itself, within
seconds.

A second press, or a press on an old message, changes nothing and brings the
message up to date.

When the card is settled anywhere (in fleet, in Slack, by its deadline, by a
newer request, or because the chat was deleted), the message loses Approve and
Reject and says what happened and where. The result of the action is not on it,
nor what fleet tells the assistant about it. An email that its provider refused
reads as failed. If fleet cannot write down how an action ended, the message says
that the outcome is not known.

If the person edited the email in fleet and sent that, the message changes to the
email that was approved and says so. If fleet can no longer read the record of
the edit, the message shows no email and only says that it was edited. For
another card approved in fleet, the message adds that changes made there are not
shown. A decided message that does not hold all of the request says so.

If a card is answered in Slack while the person has changes to the email open in
fleet, those changes are not sent. The card in fleet says so and keeps their text
until they dismiss it.

## When Slack is slow or down

Nothing in a chat waits for Slack. Staging a card only writes a row; a separate
worker sends it. Calls have a 10 second limit, go only to `slack.com`, follow no
redirect, and wait as long as `Retry-After` asks. A failed message is retried
for about two hours, then given up. A card is always in fleet as well.

If Slack took a message but its answer was lost, the message is sent again.
Both copies work, and the card still runs once.

If Slack cannot be reached for more than two hours after a card is settled, its
message can keep its buttons. Pressing one decides nothing and corrects the
message.

## Where things are

- `internal/messenger` is the contract between approvals and a chat app, and
  the message texts in 18 languages. `internal/slackapp` is Slack and knows
  nothing about approvals. `internal/mailtext` turns an HTML letter into text;
  `web/e2e/live/mail-text.spec.ts` compares a few hundred with what Chromium shows.
  `internal/httpapi/approval_messenger*.go` decides who gets what and what a
  press does. A second app is another
  `messenger.Channel`.
- Tables `chat.messenger_links`, `chat.messenger_link_codes` (hashes only) and
  `chat.approval_messages` (no content, only the fingerprint; settled rows go
  after 30 days).
- The bot token and signing secret stay in the fleet process. They are removed
  from the environment of connector processes, and are never in the sandbox,
  the model's context, a log line or a page. Logs name the approval and Slack's
  error code, never the content or a Slack user.

## What to know before turning it on

- **The request leaves fleet.** The text of an email or a command is stored in
  the person's Slack history under your workspace's retention rules. fleet
  removes the buttons later, not the text (except after unlinking, or when the
  chat was locked down, deleted or closed to the person while the card waited).
- Whoever can use a person's Slack session can answer their approvals.
- One workspace per fleet. Organization-wide installs are not supported.

## Tested against a stand-in only

No real Slack workspace was available. The tests talk to a stand-in written
from Slack's published documentation (read December 2026). Check these when you
first connect a workspace:

- that a real message of about 12,000 characters is accepted;
- that `&lt;`-style escapes in plain-text blocks appear as the characters;
- that a message to a user id opens the direct message with `chat:write` alone;
- how the buttons, long sections and right-to-left text look in Slack's apps;
- that the app id in a press matches the one in the answer to a sent message
  (fleet compares them only when Slack returned one).

## Not in this change

- Microsoft Teams. The contract leaves room for it.
- Chatting with fleet in Slack, or messages in channels.
- Narrowing, forms, schedules and grouped approvals in Slack.
