# Approving from Microsoft Teams

A person links their own Teams account in **Settings → General**. When a card
waits for them, the bot sends them a message in their personal chat with it,
with **Approve**, **Reject** and **Open in fleet**. It is the same feature as
[approving from Slack](SLACK-APPROVALS.md): what a message shows, when Approve
is offered, what a press does, and what happens when the app is slow are
described there and are the same here, because it is the same code. This page is
what differs. Decision record:
[ADR-0137](adr/0137-approvals-from-a-linked-chat-app.md).

It is off, and nothing about it is shown, until the operator connects a bot. It
is not a way to chat with fleet in Teams.

**It has not been run against a real Teams tenant.** See
[what to check first](#tested-against-a-stand-in-only).

## Set it up (operator)

You need a public `https://` address for fleet, an Azure subscription in your
Microsoft 365 tenant, and permission to add a custom app in Teams.

1. In the [Azure portal](https://portal.azure.com) create an **Azure Bot**.
   Choose **Single Tenant** and **Create new Microsoft App ID**. (Microsoft no
   longer lets anybody create multi-tenant bots, and fleet does not support a
   managed identity.)
2. In the bot's **Configuration**, set the **Messaging endpoint** to
   `https://fleet.example.com/webhooks/teams/messages`, with your own address.
   Copy the **Microsoft App ID** and the **App Tenant ID**.
3. Next to the app id choose **Manage Password**, then **New client secret**.
   Copy its **Value**; it is shown once. Note when it expires.
4. In **Channels** add **Microsoft Teams**, for the commercial cloud.
5. Make the Teams app: a zip file with these three files at its top level.

   `manifest.json`, with the app id in both places and your own addresses:

   ```json
   {
     "$schema": "https://developer.microsoft.com/en-us/json-schemas/teams/v1.25/MicrosoftTeams.schema.json",
     "manifestVersion": "1.25",
     "version": "1.0.0",
     "id": "00000000-0000-0000-0000-000000000000",
     "developer": {
       "name": "Your organization",
       "websiteUrl": "https://example.com",
       "privacyUrl": "https://example.com/privacy",
       "termsOfUseUrl": "https://example.com/terms"
     },
     "name": { "short": "Fleet", "full": "Fleet" },
     "description": {
       "short": "Approve or reject what Fleet wants to do",
       "full": "Sends you a message when something in Fleet is waiting for your approval, so you can approve or reject it here."
     },
     "icons": { "color": "color.png", "outline": "outline.png" },
     "accentColor": "#7272AB",
     "bots": [
       {
         "botId": "00000000-0000-0000-0000-000000000000",
         "scopes": ["personal"],
         "supportsFiles": false,
         "isNotificationOnly": false
       }
     ],
     "validDomains": ["fleet.example.com"]
   }
   ```

   `color.png`, 192 × 192, and `outline.png`, 32 × 32, white on transparent.
   You can use
   [`icon-192.png`](../web/public/app-icons/icon-192.png) and
   [`teams-outline.png`](img/teams-outline.png) from this repository.
6. Upload the zip in Teams (**Apps → Manage your apps → Upload an app**) for
   yourself or for the organization, or have a Teams administrator do it in the
   Teams admin center.
7. Put three values in `fleet.env` and restart fleet:

   ```sh
   FLEET_TEAMS_APP_ID=          # Microsoft App ID
   FLEET_TEAMS_TENANT_ID=       # App Tenant ID
   FLEET_TEAMS_CLIENT_SECRET=   # the secret's Value, not its Secret ID
   ```

   The log says `approvals in Microsoft Teams: enabled`, and everybody sees
   **Approve from Microsoft Teams** in Settings → General. With only some of the
   three set, or with an id that is not an id, the log says so and the feature
   stays off; fleet starts either way. The **Open in fleet** button needs
   `FLEET_PUBLIC_BASE_URL` (or `FLEET_PUBLIC_URL`).

The app asks for a personal chat and nothing else: no team or group chat, no
permission to read messages, no directory permission. fleet connects to
`login.microsoftonline.com` (to sign in), `login.botframework.com` (Teams'
signing keys) and `smba.trafficmanager.net` (to send). The single-box Caddyfile
and the Helm chart already pass `/webhooks/*` through.

When the client secret expires, messages stop, and Settings says that Microsoft
Teams cannot be reached. Create a new one, replace the value and restart. To
turn the feature off, remove all three values and restart.

## What a person sees

**Linking.** Settings → General → **Link Microsoft Teams** shows a message such
as `link 7KQ2M-XW9PA`. The person opens their chat with the app in Teams and
sends it. That is a message only their Teams account can send, with a code only
their fleet session was shown, so both sides are proven. The code works once,
for Teams only, and lasts 10 minutes. One Teams account (tenant id and Entra
object id) belongs to one fleet account.

**Ending it.** **Unlink** in Settings, or `unlink` as a message to the app.
Removing or blocking the app in Teams does not end the link: fleet finds out
when a message is refused, gives that message up, and sends the next one again
when it is due.

Anything else said to the app is answered with how to link. In a group chat or a
channel, which the manifest does not allow, it never answers.

**A press** first says that it was received; the card then shows the result.

**Both apps.** Somebody who linked Slack too gets a message in each. The first
answer counts, and the other message loses its buttons and says where it was
answered.

## What the card shows

- **Text is text.** Teams reads Markdown and mentions in some card elements
  (`TextBlock`, `FactSet`). fleet uses neither: every line is a run in a
  `RichTextBlock`, which is not read as Markdown. So a value cannot become a
  link, a mention, a list or bold text.
- **Marks fleet adds.** `{{DATE(…)}}` and `{{TIME(…)}}` would be replaced by a
  date even there, so fleet puts a zero-width space between two braces. It puts
  more in long unbroken text, at most every 20 characters and sooner for wide
  signs, so that a long address or a row of dashes wraps instead of running out
  of sight. Text copied from the card carries these marks. One that is in the
  request itself is spelled out as `\u200b`, as in Slack.
- **Text that cannot wrap.** Arabic and a few other scripts join their letters,
  and a break would change the writing. A word of more than 20 joined letters, or
  a sequence of signs drawn as one that is as wide, may run off the card. Such a
  request comes without Approve and says that it is not shown in full.
- **Limits.** Teams takes about 100 KB a message, counted in UTF-16, and asks
  bots to stay within 80 KB. fleet stays within 60 KB, with everything around
  the text counted. That is about 12,000 characters of ordinary email, and fewer
  when the lines are short. A longer request comes without Approve.
- The notification says only that something waits.

## How a request from Teams is checked

Before anything else, fleet checks the bearer token on it, following
Microsoft's page: signed (RS256) with a key from Microsoft's published list that
is endorsed for Teams, issued by the Bot Connector, for this app id, within its
time give or take five minutes, and for the same service address as the message.
The message must then come from the configured tenant and be at most 512 KiB, and
its service address must be Teams' own host, because fleet sends its answers,
with its own token, to that address.

The key list is read from a fixed address, kept for up to a day, and read again
at most once a minute when a token names an unknown key.

A press counts only when it comes from the person the message was for, in their
own chat with the app, and the button carries the request as it is now. If Teams
took a message but its answer was lost, the message is there twice: either copy
works, and the action still runs once. The same card pressed by somebody else, or
in another kind of chat, decides nothing.

**Nothing arrives?** The log says why, in one word, and nothing about the request
or the person:

- `teams: refused a request whose token does not check out`, with a reason such as
  `audience` (another app id), `issuer`, `expired`, `unknown_key` or
  `no_signing_keys` (fleet cannot read Microsoft's key list). Each reason is
  logged at most once a minute, since anybody can send such a request.
- `teams: refused a request that names an unknown service address`, with the host.
- `teams: ignored a request`, with `another_tenant`, `not_a_personal_chat`,
  `no_person` (no Entra object id), `another_button`, `reply_to_id`,
  `nothing_to_do` (an edit, a reaction, a removal) and the like.

## When Teams is slow or down

As for Slack: nothing in a chat waits, `Retry-After` is honoured, and failed
messages are tried again for about two hours. A limit holds back the one chat it
came from; a limit on the bot's sign-in holds back everybody.

A press is answered at once and decided afterwards, because Teams waits for the
answer and an approved action may run for minutes.

## Where things are

- `internal/teamsapp` is Teams and knows nothing about approvals. The rest is
  shared; see [the Slack page](SLACK-APPROVALS.md#where-things-are).
- The client secret stays in the fleet process. It is removed from the
  environment of connector processes. Neither it nor the token fleet gets for it
  is in the sandbox, the model's context, a log line or a page.
- `FLEET_TEAMS_API_URL` points fleet at a stand-in for tests. It accepts a
  loopback address only.

## What to know before turning it on

- **The request leaves fleet.** Its text is stored in the person's Teams history
  under your organization's retention rules, as for Slack.
- Whoever can use a person's Teams session can answer their approvals.
- **The public cloud only.** Teams for US government and other national clouds
  use other hosts, which fleet refuses. The log then names the refused host.
- If Microsoft ever moves a person's chat to another service address, their
  messages stop until they unlink and link again.
- Removing the Teams channel from the Azure bot and adding it again may make the
  stored chats unusable. People then have to link again.

## Tested against a stand-in only

No real tenant was available. The tests talk to a stand-in written from
Microsoft's documentation (read December 2026). Sample cards were also drawn with
Microsoft's public JavaScript renderer (`adaptivecards` 3.0.5), which showed
their text as typed; the Teams apps draw cards with their own. Check these with the first real
one:

- linking: that a message to the bot is answered within a few seconds;
- that a card of nearly 60 KB is accepted, on a phone too;
- that Approve works on Windows, macOS, the web, iOS and Android, that the short
  answer after a press is shown, and that the card changes by itself;
- that `*`, `_`, `[a](https://example.com)`, `<at>x</at>` and
  `{{DATE(2017-02-14T06:00:00Z)}}` in a subject appear as typed;
- how long lines, long addresses and right-to-left text look;
- that the service address begins with `https://smba.trafficmanager.net/`. If it
  does not, the log says which host was refused. Look for
  `smba.onyx.prod.teams.trafficmanager.net`: Microsoft's SDK for Python listed it
  for the public cloud for a week in April 2026
  ([added](https://github.com/microsoft/teams.py/pull/370),
  [reverted](https://github.com/microsoft/teams.py/pull/415)). The name did not
  resolve in December 2026, so fleet does not accept it;
- that the `replyToId` of a press is the id Teams returned when the message was
  sent. fleet treats another id as a second copy of the message: the press still
  counts, and the copy is updated too. An id of more than 256 characters is
  refused, and the log says `reply_to_id`;
- what a press on a forwarded card does (nothing, by anybody else).

## Not in this change

- Chatting with fleet in Teams, group chats and channels.
- Multi-tenant bots, managed identities and national clouds.
- Narrowing, forms, schedules and grouped approvals in Teams.

## Sources

Microsoft Learn, read 30 December 2026:

- [Authenticate requests with the Bot Connector API](https://learn.microsoft.com/en-us/azure/bot-service/rest-api/bot-framework-rest-connector-authentication)
- [Create an Azure Bot](https://learn.microsoft.com/en-us/azure/bot-service/abs-quickstart),
  [register a bot](https://learn.microsoft.com/en-us/azure/bot-service/bot-service-quickstart-registration)
  (single tenant and managed identity are what can still be created) and
  [connect it to Teams](https://learn.microsoft.com/en-us/azure/bot-service/channel-connect-teams)
- [Proactive messages](https://learn.microsoft.com/en-us/microsoftteams/platform/bots/how-to/conversations/send-proactive-messages),
  [status codes](https://learn.microsoft.com/en-us/microsoftteams/platform/bots/build-conversational-capability)
  and [rate limits](https://learn.microsoft.com/en-us/microsoftteams/platform/bots/how-to/rate-limit)
- [Message size](https://learn.microsoft.com/en-us/microsoftteams/platform/bots/how-to/format-your-bot-messages),
  [text in cards](https://learn.microsoft.com/en-us/microsoftteams/platform/task-modules-and-cards/cards/cards-format)
  and [text features](https://learn.microsoft.com/en-us/adaptive-cards/authoring-cards/text-features)
- [Universal actions](https://learn.microsoft.com/en-us/adaptive-cards/authoring-cards/universal-action-model)
  and [card actions](https://learn.microsoft.com/en-us/microsoftteams/platform/task-modules-and-cards/cards/cards-actions)
- [Upload a custom app](https://learn.microsoft.com/en-us/microsoftteams/platform/concepts/deploy-and-publish/apps-upload)
