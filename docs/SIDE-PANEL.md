# Side panel: one item open beside the chat

Asked for at the December 2026 workflow workshop: reviewing an email, a chart
or a file meant scrolling between it and the message box. On a screen of 64rem
or wider the chat can now keep one item open beside it, as Claude does.

## What shipped

**What opens.** An email card's preview (**Open in side panel** on its
toolbar), a `show_ui` card with nothing to fill in, a picture, and a CSV or TSV
file as a table; an Excel workbook, an HTML file and a PDF came after. A picture or a file opens on a plain click of it in a reply;
Ctrl, ⌘, Shift or Alt with the click keep the browser's own meaning. Every other file
downloads as before.

**The panel holds a target, not a copy** (`web/src/app/chat/ui/sidepanel/`).
What it draws is worked out from the transcript on every render, so there is no
new table, endpoint or event, and nothing tells it to update:

| Item | What it follows |
| --- | --- |
| Email | The newest email card in the chat, if the one opened was the newest. An older one opened on purpose stays, and the panel links to the newer one. |
| Chart | Its slot on the dashboard's board model ([DASHBOARD-VIEW.md](DASHBOARD-VIEW.md)), which already knows which card replaced which. |
| File | Its path. It is read again (`cache: no-cache`) after each finished tool call and at the end of the turn, and redrawn only if its bytes changed: the agent overwrites a file under its own name and nothing records it ([SHARED-FILES.md](SHARED-FILES.md)). |

**An item is drawn once.** While it is in the panel, its place in the chat is a
one-line pointer with **Show here**. An email's card keeps its recipients and
its buttons: sending and approving stay on the card. An email being edited in
its card ([APPROVAL-EMAIL-EDIT.md](APPROVAL-EMAIL-EDIT.md)) shows in the panel
as it is typed, from the same draft store.

**Everything made in the chat.** **Made here**, in the chat's title row, opens a
list in the panel; an open item has a button back to it. Emails and charts come
from the transcript, files from `GET /conversations/{id}/outputs`
([TEAM-SHARING.md](TEAM-SHARING.md)): what a reply linked to and is still there.
It is read again as an open file is. The button is there once the chat has a
reply, whatever was made: files linked before the loaded messages are known only
to the server. Emails older than those messages are listed too, from
`deferredApprovals` ([CHAT-HISTORY-WINDOW.md](CHAT-HISTORY-WINDOW.md)); one of
them has no **Go to card** until its message is loaded. The list is not an item,
so messages sent while it is open say nothing of it.

**What the assistant is told.** Each message sent with the panel open carries
`open_item: {kind, title, ref}`, a queued one included (`view_context`), and
one that steers a running turn (`agentcore.SteerMessage.Injected`).
`appendSidePanelBlock` turns it into one bracketed sentence in the turn's
injected context: what is open, and how to change it so that the panel follows
(stage the email again, `show_ui` with `replaces`, save under the same path).
It is display metadata from the sender's own browser: bounded, cleaned of
anything that could close the bracket, and it grants nothing.

**Safety.** An email is the card's own sandboxed preview, without scripts. A
picture is drawn by an `<img>` from its bytes, where a script inside an SVG
does not run. A CSV file is parsed as text and its cells are text nodes.

**An Excel workbook** (`.xlsx`, `.xlsm`) is read in the browser by a small
reader of our own (`xlsx.ts`), so there is no library to keep patched and no
converter on the server. It unpacks the ZIP parts it needs, each to 48 MB at
most, refuses a part with a document type (entities), and draws text nodes. No
formula is worked out, and no macro, link or outside reference is followed.

- One sheet at a time, with a button for each, under Excel's own column letters
  and row numbers, so "change B7" means the same cell to the assistant.
- Numbers show as their cells format them (`numberFormat.ts`): money, percent,
  thousands, dates and times. A format it does not know shows the plain number.
  Excel's own short date follows the browser's language, as it does in Excel.
- What it leaves out it says: hidden sheets, rows and columns; charts and
  pictures; rows and columns past the limit below. A formula with no saved
  result is shown as written: libraries such as openpyxl save none, and Excel
  works them out on opening.
- Old `.xls`, binary `.xlsb` and password-protected files are not read.

**An HTML file is treated as hostile** ([ADR-0139](adr/0139-a-workspace-page-runs-confined-in-the-side-panel.md)).
Its scripts run, because a deck or a chart needs them, in a frame with an origin
of its own: no session, no access to the chat, and nothing loaded from outside
the file. `GET /api/conversations/{id}/preview/{path}` serves it, and only as a
frame. When the file asks for parts it does not contain (a script from a CDN, a
picture beside it), the panel says they are not shown. A link in it is refused
by the browser; the panel puts the file back and says that links do not open
there.

**A PDF** is drawn by the browser's own viewer, from the same route. A browser
set to download PDFs has none, and the panel says to download it.

**The change to file links says so.** Clicking a picture or a CSV file used to
do nothing or download it. The first one opened in the panel carries a notice
with **Download files instead**, which is also **Settings → General → Open
files beside the chat**. The first Excel file has a notice of its own, because
that type came later. That choice, the notice and the panel's width are kept
in the browser (`fleet.sidePanel.*`).

## Honest scope

- One item at a time, and no history: a file is always its latest copy.
- A table or a sheet draws 1,000 rows and 60 columns, and the panel reads the first 10 MB
  of a file. It says when it shows only part. A larger picture or workbook is not shown.
- A card with fields or buttons does not open here: it is answered in the chat.
- Not on a phone, in dashboard view, in a project's page or in a read-only or
  shared transcript: links there work as before.
- What someone changes inside an HTML file (a deck is also an editor) is not
  saved: the file is the assistant's, and a new version replaces the frame.
- The open item is not kept across a reload or a switch to another chat.
