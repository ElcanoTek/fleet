# Web UI rules from the November 2026 UI audit

A batch of fixes to the web UI, found by auditing every page at phone, tablet
and desktop widths, in light and dark, in English, Spanish and Portuguese, as
an admin and as a member. This note records the rules those fixes left behind,
because several of them replace a guess with a rule and the rule is the part
worth keeping. Per-screen fixes are in the pull request, not repeated here.

## What shipped

### Rules for content a model or a person wrote

- **A literal `<br>`** is a line break only inside a table cell, and only when
  it has content before and after it in that cell. Everywhere else it is shown
  as typed, like any other raw HTML. Outside a table the same characters mean
  either "break here" or "the tag I am talking about", and nothing in the text
  settles which; three attempts to guess each hid something a person had
  typed. One plugin list (`web/src/app/shared/lib/markdownPlugins.ts`) serves
  the chat, run logs and generated cards, so the same text reads the same in
  all three. Cases are pinned as tables in
  `chat-experience.markdown.test.tsx`.
- **Words longer than their line** may break (`overflow-wrap: break-word`,
  inherited from `html`). Text that fits is laid out exactly as before.
  `overflow-wrap: anywhere` is for values (paths, ids, names) in a box that
  must be able to shrink below its longest word; it is wrong for a label made
  of ordinary words, because it lets the box become narrower than a word and
  splits it. `layoutDefaults.test.ts` keeps it off the stat-card titles.

### Layout defaults for long values

Four defaults in `@layer base` of `web/src/app/globals.css`, so they lose to
anything more specific:

1. Tailwind's bare `grid` gets `grid-template-columns: minmax(0, 1fr)`: one
   column that may be narrower than its content. Grids that flow in columns
   or position their column (`place-content-*`, `justify-center`, …) are left
   alone. Every `display: grid` rule in `globals.css` declares its columns.
2. A badge (`[data-slot="badge"]`) is at most as wide as its container. A
   badge that shows a value from data wraps it in `<span class="truncate">`.
3. The word-break default above.
4. A native select (`[data-slot="native-select-wrapper"]` and
   `[data-slot="native-select"]`) is at most as wide as its container. Flag's
   `NativeSelect` given `w-auto` shrink-wraps to its widest option, and an
   option never wraps, so one long option (a persona name, a translated
   "(workspace default)") made it wider than its card. One that does not fit
   now cuts the chosen option short in its box; the open list still shows
   every option whole.

They do not cover a flex row: there the item that holds the value still needs
`min-w-0` plus `truncate` or a wrap. A label next to a fixed-size chip that
must never split a word uses `min-w-min flex-[1_1_0]` in a wrapping row, so
the chip drops to its own line instead (Connections, category tiles). Nor do
they cover a centred column (`flex-col items-center`): it sizes each block to
its text, longest word included, so a block that holds a value gets
`max-w-full` (or `w-full` with its `max-w-*`) and the word breaks to fit (the
Patrol Launchpad's launch screens). And `truncate` is for values only: a word
of ours (a label, a translated step name) is never cut short, and on a flex
row `truncate` cuts it with no ellipsis at all. Equal columns of such words
(`grid-cols-7`) are sized `minmax(min-content, 1fr)` instead, so a column is
at least as wide as its word (the Launchpad's step bar).

### Top bars

Added in the #2102 QA round, after the Spanish "Nueva patrulla" ran past the
edge of the window at 1024px. A page's top bar (`PageTopBar`) keeps its
buttons at their full width and lets the title side give way: the side
holding the buttons used to shrink with the title, so a longer translation,
a wider sidebar or a support button pushed the buttons out. The title and
the subtitle are ours, so they wrap between words rather than being cut
short. When the title would take more than two lines beside the buttons
with their words showing, or have a word broken, the bar collapses them to
their icons (`data-compact`, measured by the bar). A page's primary action
in the bar (New patrol, New task) is a `TopBarButton` (icon and word): its
word stays its accessible name and becomes its tooltip while only the icon
shows. The support button does the same with its label. A button a page
builds itself keeps its word (Chat's Dashboard, which the guard below finds
with room at every width it checks). The subtitle (Patrols) shows where it
fits in two lines and is otherwise kept for screen readers only (a phone
does not show it).

### Heading rows

Added after the #2102 QA round (follow-up FU-48). The Patrols page's New
patrol form put its heading and "Use guided setup" in one row that did not
wrap, with the heading `min-w-0 flex-1` and the button `shrink-0`: in Spanish
and Portuguese the row gave the heading less room than its longest word, so
"Nueva patrulla" broke as "patrull/a" at 390px and one letter per line at
320px. A heading row is a heading (or the block holding a heading and its
description) with something beside it: a button, a count, a switch, a close
button.

- The row wraps (`flex-wrap`), and the heading, or its block, keeps the
  default `min-width: auto`: never `min-w-0`. With `flex-1` it fills the row,
  and a flex item is never narrower than its longest word, so where that word
  and what sits beside it do not fit on one line, the side item drops to the
  next line. The heading still wraps between its words. (The same rule as a
  label beside a chip, above.) Whatever drops must still fit: a group of
  buttons beside a heading wraps too, so none runs past the edge.
- A close button is the exception: it is never part of a wrapping row, or
  it would drop to a line of its own, away from its corner. A row whose only
  other item is the close button (and an icon hidden from screen readers)
  does not wrap, and the block holding the heading keeps `min-w-0 flex-1`:
  the button is small and fixed, so the title has the rest of the row, and
  every word of ours fits there at 320px in English, Spanish and Portuguese
  (the browser guard below checks). Where a close button shares a row with
  other actions, the actions wrap inside a group of their own, or take a line
  of their own on a phone, and the close button stays in the title's line
  (Prompt library).
- A heading of ours is never `truncate`, `overflow-wrap: anywhere` or
  `break-all`: those cut or split a word. (Prompt library and Save as
  workflow cut their titles short at 320px in Spanish and Portuguese.)
- A heading that shows a value (a chat's, a connector's or a prompt's name)
  takes `max-w-full`: its minimum is then its longest word or the row's
  width, whichever is less, so the side item drops first and only a word
  wider than the whole row breaks, at the row's edge, by the inherited
  `overflow-wrap: break-word`. `max-w-full` caps the minimum only where the
  row has a width of its own (a dialog, a panel, a page column); in a box
  that takes the width of what it holds, the long word widens that box
  instead, so such a value is cut short there. A value may be cut short
  (`min-w-0` with `truncate` or `line-clamp-*`, and its whole text in a
  tooltip), as the chat header does; it is then never split. A value heading
  with nothing beside it in its row may take `overflow-wrap: anywhere`, which
  then breaks only a word wider than the line.
- A block that holds a heading in a wrapping row is a flex column, not a bare
  `grid`: the `:where(.grid)` default column (`minmax(0, 1fr)`) may be
  narrower than its content, so a grid block's minimum is no word at all.

The page top bar is the one heading row with its own rule (the section
above): it measures itself and shows its buttons as icons first.

### Wide tables

Added after the November audit (#2105 QA round). A table wider than its box
scrolls sideways inside it, and the column that names each row must not
scroll away with the rest: on Spend & Budgets grouped by API key the names
left the screen and only the last characters of a key stayed in view. A table
whose rows are named by one column passes `pinnedColumn` (and a
`scrollLabel`) to `Table`, and `pinned` to that column's `TableHead` and
`TableCell`s (`web/src/components/ui/table.tsx`; the look is "Pinned table
column" in `globals.css`):

- The column stays at the box's start edge over an opaque surface (the box
  takes the same surface, so the column is not a stripe on the panel's
  gradient), and a shade along its far edge appears once rows are scrolled
  under it. The edges are logical (`inset-inline-start`), so it sticks to the
  right in a right-to-left box; the shade's fade flips for a right-to-left
  language (the build compiles `:dir(rtl)` to `:lang()`).
- Its content block is at most 40% of the box (18rem at most; with the
  cell's padding the column is about half a phone-width box). The limits sit
  on a block inside the cell, because a table cell does not reliably honour
  `min-width` and `max-width`. Nothing in the column is cut short or
  clipped, so all of a value stays readable on a touch screen, where a
  `title` never shows, and a badge after it and a link's focus ring stay in
  view. The cell keeps its own wrapping within the cap, so pinning never
  makes the column wider than it was and a table that fitted still fits: in
  a `whitespace-normal` cell (a key's "name · id", our parenthesised labels)
  the value wraps between words as before; a value the cell keeps on one
  line (the default: a date, an email, a chat or task title) stays on one
  line up to the cap, however little room the table has, and wraps beyond
  it. A date or week key is one of those: in a `whitespace-normal` cell,
  "2026-11-30" broke at its hyphen, so grouped by day or week the usage cell
  drops `whitespace-normal`. Past the cap, a word splits only where that word
  alone is wider than the column.
- While the table overflows, its box is a focusable group named by
  `scrollLabel` ("{heading}, scrolls sideways"), so the keyboard can scroll a
  table that has no link or button in it; a table that fits is no tab stop.
- The column that names the rows need not be the first: the Team Adoption
  leaderboard pins User (after the rank) and Budgets pins Principal (after the
  scope); the columns before it scroll under it.

Pinned: every table on /analytics (usage, budgets, model breakdown, top
chats, top tasks, user signals, adoption leaderboard), the SLA report, and
Settings → Admin's prompt-cache tables. Not pinned: Recent tasks (it fits
its frame wherever it is a table and turns into cards where it cannot, below;
its rows are click targets with tinted states), the Task sweep table (its naming column is third, after
a selection checkbox the pinned column would cover) and Settings → Admin →
Users' account list (it fits from 390px; at 320px in Spanish and Portuguese
only its two count columns scroll, and its user column, with badges and a
second line, would not fit in 40% of that box).

### A table that fits, or cards

Added after the #2102 QA round (follow-up FU-21). Background tasks' Recent
Tasks table was up to 700px wider than its frame on a laptop, and in Spanish
at 1280px its row buttons sat partly past the frame's edge: a title with no
spaces, a creator's address, a status ("apartado por fallos repetidos"), a
cron's long description and the row's buttons were each kept on one line, so
the browser could not narrow their columns. Where a table's rows carry
controls, every control stays in view:

- No value decides how wide a column must be. A title or prompt breaks
  anywhere it has to (`overflow-wrap: anywhere`); a creator wraps anywhere
  and is cut short past two lines (one line cut an everyday address short up
  to 1366px), with all of it in its tooltip and in the task's summary; a tag
  chip on a row or a card cuts its tag short with an ellipsis (on a span
  inside it: the chip is a flex box, where `text-overflow` does not reach its
  text) and holds it in its tooltip, and the task's summary lists every tag
  whole (below).
- Our own words wrap between words, never inside one, and never cut: a
  status or an SLA pill wraps (a status shown as its name, in English, after
  an underscore; an SLA ratio around its slash, each number kept with its
  unit), and a time keeps itself and its " · " together (`WhenLabel`). Where
  the table has room for every status on one line (68rem), it keeps them so,
  rather than share the squeeze out to a pill while the Task column could
  give.
- Text that may wrap only after a separator (a status after an underscore, a
  zone after a slash: `BreakAfter`, `ZoneName`) gets an empty, aria-hidden
  span after each one, whose `::before` draws a zero-width space
  (`.break-mark`). It is read aloud, copied and found as one word, and keeps
  to one line under `white-space: nowrap`. A piece in an inline block of its
  own, or a `<wbr>`, is read with a space after it ("paused_ awaiting_
  input"), and a `<wbr>` breaks under nowrap in Chromium; a zero-width space
  in the text is copied with it.
- A row's or a card's buttons keep together on one line; in a narrow column
  the logs badge before them takes a line of its own, and on a card whose
  meta line wraps they move to the next line together.
- What is left is the Task column's floor, our longest words and the row's
  buttons: about 53rem in Spanish, the widest. Where the list is narrower
  than 55rem it shows the same tasks as cards (`.recent-tasks`, a container
  query on the list, not the window, since a wide sidebar narrows it too):
  on a phone or a tablet, at 1024px with the sidebar open, at 1280px with it
  at its widest.

### A value cut short

Added after the #2102 QA round (follow-up FU-38). A tooltip (`title`) needs
a pointer that hovers, and a touch screen never shows one. Background tasks'
tag chips cut a long tag short with the rest in a tooltip, and so did the
filter bar's chip once the tag was the board's filter; the task's summary did
not list its tags, so on a phone a 60-character tag could not be read at all.
A value cut short with its whole text in a tooltip also shows all of it
without one: in full elsewhere on the same screen, in the details one tap
away, or it stops being cut short.

- Background tasks: a task's summary lists its tags (each whole, in its
  chip's colour), its whole creator and its whole ID; the filter bar's chip
  shows a tag whole, wrapping; a record's title shows the task's whole title
  and wraps; the live view (under the summary, which scrolls with the steps
  there so a long tag leaves the steps their room on a phone) and a record
  with no transcript show the task's prompt as a card (the title's tooltip
  held it); an open step's
  row shows its tool's whole name and summary; and Upcoming's List view
  shows each run's whole name, which the Week board clamps to two lines.
- Elsewhere a value that had only its tooltip now wraps: a project's name in
  its home's heading (the sidebar's row cuts it short and opens it), an
  attachment's name in the composer, an address in a recipient picker, a
  task's owner in the Task sweep, and an image's name in an admin's view of
  a chat.
- `web/src/app/cutShortValues.test.ts` (below) lists every element cut short
  under a tooltip with where a touch screen shows its whole value. Its "not
  yet" entries are what is left: a chat's title (the sidebar, the chat's
  header and the dashboard cut it short; the Share dialog's heading shows it
  whole, but its owner's one-line rename field does not on a phone), a
  queued message, and an account group's, an account's and an MCP catalog
  chip's names, whose tooltips hold a reason rather than the name.

### Clickable rows and cards

Added after the #2102 QA round (follow-up FU-18). A row or a card that opens
something is not itself a control. Background tasks' Recent Tasks made each
row a `<tr role="button">` and each phone card a `<button>`, with the task's
tag chips and its run, edit, stop and delete buttons inside: a control inside
a button cannot be reached by assistive technology (axe `nested-interactive`),
and a row named "View task …" could not hold every word the row shows (axe
`label-content-name-mismatch`, WCAG 2.5.3: a speech-input user says the words
they see).

- The row's one control is the link or button that names it, its title, marked
  `data-row-primary`. It is the row's Tab stop and opens with Enter or Space;
  the row's other controls follow it in the Tab order as controls of their own.
  Its accessible name starts with every word it shows, as WCAG's
  Understanding 2.5.3 recommends (Recent Tasks: the name as the row shows it,
  then the short id in brackets, "Nightly reconciliation (8f3c8ab1)"; a task
  with neither title nor prompt shows its short id alone and is named that).
- A table row passes `interactive` to `TableRow`
  (`web/src/components/ui/table.tsx`): it takes the hover tint, takes the
  same tint while its primary control has the keyboard focus, and hands a
  pointer click anywhere else on the row to that control
  (`web/src/lib/clickRowPrimary.ts`) unless the click is on another control
  in the row or ends a drag that selected text. The control takes the focus
  first, as a click on it would, so a dialog it opens returns the focus to it
  on close; the row's own `onClick`, if it has one, runs once per click. A
  modifier click (Ctrl or Cmd for a new tab) or a middle click is not carried
  over to a link primary; it works on the link itself. Not a stretched pseudo-element over the row: a table row is
  not a box an overlay can be laid over in every browser, and an overlay would
  hide the cells' tooltips and text from the pointer.
- A card built from a list item does the same with `clickRowPrimary` on the
  `<li>` (Recent Tasks' phone cards), with the lint exception for a pointer
  target whose keyboard path is its primary control, as in the tools popover's
  rows.
- A button's visible word is a word of its name: Recent Tasks' page buttons
  show **Previous** and **Next** for "Previous page" and "Next page" ("Prev" is
  not a word of "Previous page").

### Forms

- `FormActions` (`web/src/app/settings/ui/atoms.tsx`) is the footer of a
  settings form: the buttons are one group that stays on one line; the
  `MissingFieldsHint` sits beside them when the footer fits on a line and
  takes the line above when it does not. A form whose button follows its
  fields in one wrapping row uses the hint's `block` form: a full line under
  the button.
- A greyed-out submit button says which fields are missing
  (`aria-describedby` points at the hint). The `missing` list must be exactly
  the condition that disables the button.
- `useFocusOnOpen(open, item)` puts the cursor in the first field when a form
  opens and when the open form is given another row to edit.

### Keyboard and focus

- The phone sidebar (below `sm`) takes focus when it opens, keeps Tab inside
  and closes on Escape. The one exception: opened by the `j` / `k` shortcut
  while nothing that owns Enter has focus, focus stays where it is so Enter
  opens the chat under the list cursor. The sidebar and that Enter use one
  test (`web/src/app/shared/ui/interactiveTarget.ts`).
- **One Escape closes one layer, the one on top.** A menu, popover, panel or
  dialog over a sidebar (the drawer over a dashboard, the phone drawer, the
  640–900px overlay), or an inline editor, closes by itself, and the sidebar
  stays open with the focus back on the control that opened the layer; the
  next Escape is the sidebar's. Over a dashboard, it never also leaves the
  view. Two halves keep it:
  - A layer that closes on Escape marks the key used: `preventDefault`
    (Radix does; so do `Menu`, `useDialogA11y`, the rename fields, the
    message editor, a generative card's confirmation, an armed Confirm
    button in Settings, the composer's skill popover and `ToolsPopover`), or
    it stops the key outright
    (`DialogShell`, and the composer's model, Tools, persona and More
    pickers, whose React handlers only call `stopPropagation`).
  - Anything under a layer skips a used key (`event.defaultPrevented`):
    chat's Escape shortcuts (`useKeyboardShortcuts` skips every
    default-prevented key, for every binding), NavRail's drawers,
    `DialogShell` under a stacked dialog. These listen in the bubble phase,
    on `window` or `document`, so the layers have had the key first. A look
    for an open `[role="dialog"]` made in the bubble phase is no guard: the
    layer this Escape closed has already left the page.
  - A layer that stays while the focus goes elsewhere hears the key before
    whatever has the focus: the Customize panel (a Radix sheet beside the
    sidebar; Radix listens on the document, capture phase) and the pinned
    chats' reorder mode (`ChatReorderList`). With the focus outside it, such
    a layer does not decide: it passes the key on (`passEscapeOn`,
    `web/src/app/shared/ui/escapeLayers.ts`) and closes only if nothing took
    it, from a `window` listener that hears the key last
    (`useCloseOnLeftOverEscape`). With both open and the focus outside both,
    the one opened last closes, and the other stays for the next Escape.
    Whatever calls `preventDefault` or stops the key after the pass took it
    (so does one used before the pass): a menu, a dialog, a rename field, a
    combobox closing its list, the sidebar search emptying itself. A list
    that is part of the page (a chart's bars) takes nothing, so the panel
    closes. A pass also prevents the browser's own Escape in a search field
    with text (it empties the field), so with the focus in one (the patrols
    search, say) the `window` listener empties it instead of closing, and
    the layer stays for the next Escape. So a handler that is not
    going to close anything leaves the key untouched: a `DialogShell` under
    a stacked one checks that it is on top before it stops the key, or the
    dialog on top would skip it. A handler nearer the focus
    that skips a used key reads it with `escapeUsed` instead, which counts a
    passed-on key as not used until something takes it. Radix closes a
    layer only for a key nobody has default-prevented, so a pass comes after
    the Radix layers above have heard it: from the Radix layer's own
    `onEscapeKeyDown` (Radix asks only the layer on top), or else from a
    capture-phase listener on `<html>`. A new Radix layer that stays open
    while the focus is elsewhere (an `onInteractOutside` or
    `onFocusOutside` that calls `preventDefault`) passes Escape on too:
    `escapeLayers.test.ts` fails until it does. An Escape the input method
    is composing with (`isComposing`, or keyCode 229) is the input
    method's: a handler that acts on Escape itself skips it
    (`isComposing` in `escapeLayers.ts`), and a layer that passes keys on
    stays open for it.
  Chat's own Escapes take their turn in one list (`chat-experience.tsx`,
  "shortcut catalog"): select mode, the drawer over a dashboard, a focused
  dashboard panel, then the view, then the phone drawer; each claims the key
  only when it has something to close.
- Closing a layer hands the focus back to what opened it. A `Menu` closed by
  one of its items puts the focus on its own button first, as its Escape
  does, so a dialog or panel the item opened takes that button as the place
  to return to (the item itself leaves the page with the menu). The
  Customize panel, a sheet with no trigger, is told its opener
  (`openSidebarCustomizer(opener)`) and returns the focus there.
- An inline editor that goes away when the edit ends (a rename field, a
  message being edited) would take the focus with it, to the page. Ended
  from the keyboard or its own buttons, it hands the focus back
  (`web/src/app/shared/ui/focusAfterEdit.ts`): the sidebar's rename field
  (`RenameInput`) to its row's ⋯ button, or the row, and follows the row if
  the saved name moves it (a chat's rename bumps its last activity, so it
  moves to Today; it is found again by `data-conversation-id` or
  `data-project-id` in its section, until the person presses a key or the
  pointer or moves the focus, and for five seconds at most); the chat's title, the admin team rename and the
  message editor to the control the edit started from
  (`useFocusBackAfterEdit`). A message resent from the keyboard (Enter, or
  Resend pressed with a key) starts a new turn that hides Edit, so the focus
  goes on to the composer; a tap or click on Resend leaves it, so a phone's
  keyboard does not open. An edit that ended because the focus went
  elsewhere leaves it there. A field that stays (the Customize panel's
  names) keeps the focus on Enter rather than blurring, except on a touch
  screen, where Enter (Done, `enterKeyHint="done"`) lets go of the field so
  the on-screen keyboard goes away.
- A control that uses a shortcut's key for itself takes it from the
  shortcut (a used key runs none). cmdk menus use `Ctrl+N/P/J/K` to move
  their highlight, and `Ctrl+K` is search from anywhere, so every `<Command>`
  sets `vimBindings={false}`, the one inside Flag's `<CommandDialog>`
  (`web/src/components/ui/command.tsx`) too (`useKeyboardShortcuts.test.ts`
  checks).
- A group of `role="radio"` buttons takes its keys and its one Tab stop from
  `web/src/app/shared/ui/radioGroupKeys.ts`: the arrows move and check; in a
  group whose choice is saved at once (`RADIO_MANUAL`) they only move the
  focus, and Space or Enter picks. `web/src/app/radioGroups.test.ts` fails on
  a radio without them.
- A dialog that changes step (the Patrol Launchpad) moves the focus to the
  new step's heading.
- A followed link to a section of a guide (`/help/chat#in-chat-patrols-and-timers`,
  on a fresh load, in a new tab, from the contents, with Back) brings the
  section into view under the top bar and focuses its heading (`tabIndex`
  -1, out of the Tab order, no focus ring), unless the focus is in a dialog
  or a field being typed in (`web/src/app/help/ui/useSectionFromHash.ts`).
  It acts once per navigation, never on a re-render, and glides only within
  a page and never under reduced motion.
- A new page starts at the top of its shell's scroller. Settings and the
  Guides keep their shell (and its `<main>`, the scroller) mounted across
  their pages, so a page opened from the sub-nav or with Back starts at its
  top (`web/src/app/shared/ui/usePageStartsAtTop.ts`). Only a change of path
  is a new page: a tab, picker or search on the same page keeps its place
  (#2376), and so does a `#fragment`.
- A control disabled while it has the focus does not drop it onto the page.
  Natively `disabled` (or removed, hidden or made inert), a focused control
  loses the focus in Chromium: it moves to `<body>`, the next Tab starts from
  the top of the page and a screen reader loses its place. Added after the
  #2102 QA round, three shared mechanisms stop that:
  - Flag's `Button` and `Switch` keep the focus: one disabled while it has
    the focus (pressed, then busy) is `aria-disabled` instead, ignores a
    press, and is natively `disabled` again once the focus leaves it
    (`web/src/hooks/use-disabled-keeps-focus.ts`). A raw `<button>` spreads
    the same hook: the composer's Send does, so Send pressed from the
    keyboard keeps the focus when the emptied field disables it.
  - `DialogShell` and `useDialogA11y` put a focus lost any other way (a raw
    button or a field disabled while busy, a control removed) back on the
    dialog element, a frame later and only if nothing else has taken it by
    then (`web/src/app/shared/ui/focusRescue.ts`). The dialog, not a control
    in it: the person may press Enter again, and the Cancel beside a busy
    button would take that press. A screen reader reads the dialog's name
    again. A dialog that moves the focus somewhere better itself (the
    Launchpad's step heading) keeps that choice; only the top dialog acts.
    The dialog left on top when a layer above closes does the same if that
    layer found nothing to give the focus back to.
    A dialog element the rescue makes focusable (a full-screen backdrop)
    draws no focus ring. Every hand-built modal is on one of the two. Flag's
    Radix dialogs (Dialog, AlertDialog, Sheet: the sidebar customizer, the
    command menu) are not: they rely on Radix's own focus handling, which in
    a modal one puts a removed control's focus back on the dialog but not a
    disabled one's, and they are not in the dialog stack.
  - The composer's Stop goes away when the turn ends. If it has the focus
    from the keyboard then (`:focus-visible`), whether it was pressed or the
    turn ended by itself, it hands the focus to the message field first;
    not when it was pressed by touch or mouse, where the field would open the
    on-screen keyboard.

### Layers

Added after the #2102 QA round. Between 640 and 900px wide the expanded
sidebar floats over the page above a scrim, and most of the dialogs it opens
(Delete chat, Share, Transfer ownership, Move to project, a project's delete
and settings, the bulk delete, New project, the shortcuts list) were drawn
under it: `DialogShell` sat at `z-50`, the sidebar at `z-[390]`. A click on
the dialog's button landed on the sidebar's scrim, which closed the sidebar
and did nothing else. Only the dialogs that had asked for a `"rail"` layer
of their own were above it.

There is now one order for everything that floats, as custom properties in
`web/src/app/globals.css` (`--layer-*`, with the order written out beside
them), lowest to highest:

1. **Page** (`z-1` to `z-50`): sticky bars, in-page menus and popovers, the
   composer's hints, the update notice (`z-[45]`). Two in-page popovers sit
   higher and keep their numbers: the settings user editor (`z-[400]`, with
   the labels) and the model picker's list (`.model-picker-dropdown`, 1100,
   on the admin Features page and in the Operations Center's task dialog).
2. **Sidebar** (`--layer-sidebar`, its scrim `--layer-sidebar-scrim` one step
   below): the sidebar wherever it floats over the page, the phone drawer,
   the 640–900px overlay and the drawer over a dashboard alike. On a phone
   the open drawer therefore also covers what floats in the page (the update
   notice, a reply's More actions sheet, the composer's menus and Tools
   popover at `z-30`); those menus close on a press outside them, and the
   button that opens the drawer is one.
3. **Labels** (400–600): tooltips and labels drawn beside the sidebar or the
   page.
4. **Dialog** (`--layer-dialog`, and `--layer-dialog-stacked` for a dialog
   opened from inside another): `DialogShell`'s `"modal"` and `"stacked"`
   layers, Flag's Dialog, AlertDialog and Sheet (`z-[1100]`), and the
   full-screen pickers (`z-[1200]`). The Operations Center's dialogs
   (`.modal-overlay`, 1000) sit just below this layer, above the sidebar and
   the labels; its confirm dialog (`.confirm-overlay`, 1100) is ordered
   against them, so they keep their numbers.
5. **Popover** (`--layer-popover`): `Menu.tsx` and Flag's Popover, Select,
   DropdownMenu and Tooltip (`z-[1300]`), and `DialogShell`'s `"topmost"`,
   which the Autonomous mode confirmation and the approval modes explainer
   use to clear the Patrol Launchpad or any other dialog they open over.
6. **Toast** (`--layer-toast`): the chat's notices, the sidebar's error
   notice and the Operations Center's toasts, readable over all of the above.
   A toast raised while a dialog is open is that dialog's, and shows over it.
   A toast already up when a dialog, or the floating sidebar, opens waits
   behind it (below).

So nothing opened from the sidebar, or while it is open, has to ask for a
layer to be above it, and `DialogShell` no longer has a `"rail"` layer. A
new overlay takes a token. `layers.test.ts` fails on a full-screen overlay
below the dialog layer where it can see one: a single line of a `.tsx` file
that carries `fixed`, `inset-0` and a `z-` class together (the sidebar's
own scrims are the allowed exception), or a stylesheet rule with
`position: fixed` and `inset: 0` (the Operations Center's `.modal-overlay`
and the shared page's background are named there as known). It does not
see a class list built over several lines or an inline style;
`DialogShell.test.tsx` pins `DialogShell`'s own layers.

**A toast waits behind a dialog opened after it** (FU-85, after #2102). A
toast up when a dialog opened was drawn over it, on a phone over the dialog's
close button, and its own close button was out of the keyboard's reach,
behind the dialog's Tab trap. The Connections page's failed sign-in was a
toast that stayed until it was dismissed (#2483), so it lay there for as
long as the dialog was open, and on a phone over the top bar's **Open
sidebar**. Where a toast landed also depended on things nobody chose: toasts
were drawn inside the page, and the settings section's entrance animation
makes a stacking context, so with motion on a toast went under a dialog
portalled to the page body (even one that dialog raised itself: a failed save
in the Microsoft 365 setup dialog said nothing on screen) and over one that
was not, and with reduced motion over both. Now:

- A message that stays until it is dismissed is the page's status, not a
  toast. The failed sign-in is a notice at the top of the Connections section
  (`NoticeBanner`, with a close button), in the reading and tab order like
  the rest of the page.
- Every toast is drawn on the page body (`ToastLayer`), so `--layer-toast`
  holds everywhere. While a dialog opened after a toast is open, the toast is
  not drawn (nothing over the dialog, nothing in the tab order or the
  accessibility tree beside it). It comes back when the dialog closes: an
  error or a warning with the time it had left, a success or an info message
  only if its time is not up (it keeps counting while it waits). The
  shared `Toast` goes by its type; a chat toast (`ChatToasts.tsx`) that says
  something failed or was only partly done sets `tone`, and one without is a
  confirmation. A toast raised while a dialog is open shows over it, and
  waits in turn behind a confirm opened over that dialog.
- A dialog that shows its own failures does not toast them as well.
  Connections' **Show all** shows a failed save above its cards (#1925), and
  a toast repeated it: a screen reader read it twice, and on a phone the
  toast lay over the dialog's title. It shows only what was raised while it
  was open, so not the page's failed sign-in.
- The two toast providers, `shared/ui/Toast.tsx` and the chat's
  `ChatToasts.tsx`, and the chat sidebar's error notice
  (`RailErrorNotice.tsx`) take their toasts from `useToastQueue` and draw
  them in `ToastLayer` (`shared/ui/toastQueue.ts`); the queue reads the order
  dialogs opened in from `dialogStack.ts`, where every `DialogShell` and every
  `useDialogA11y` dialog is. The sidebar, while it floats over the page (the
  phone drawer while the window is phone-width, the 640–900px overlay while
  the window is that wide, the sidebar slid in over a chat dashboard), keeps
  Tab inside itself too, so it goes on the stack as a cover layer
  (`pushCoverLayer`): a toast up before it opened waits behind it as well,
  while the dialogs' "am I on top?" test (Escape, Tab) looks past it.
- A dialog that one component replaces with another while it stays open (the
  task log viewer's live view and its finished record) names one
  `layerKey`, and keeps its place on the stack; a layer closed and opened
  again in the same commit (development StrictMode does this to every
  dialog) keeps its number the same way. Drawn again under a layer above it
  (the run starts while the viewer's delete confirm is open), a
  `useDialogA11y` dialog leaves the focus in that layer, gives it back to
  its first drawing's trigger when it closes, and skips an Escape that layer
  has used (`escapeUsed`): its key listener now comes after the confirm's,
  and in a browser the confirm has closed by the time it runs. When the
  confirm closes, the control it gives the focus back to (the record's
  Delete) went away with the record, and the dialog, on top again, takes
  the focus (the focus rescue, above) instead of the page behind it.

A new toast uses `useToastQueue` and `ToastLayer`; a new modal goes on that
stack (it does, through either primitive). Not covered: Flag's Radix
`Dialog` and `AlertDialog` are not on the stack, and are not used as modals
here (the sidebar customizer's `Sheet` is `modal={false}`); one used as a
modal would need to be.

### Landmarks and headings

- A page has one main, and the page shell writes it. Patrols, Guides and
  Settings have one banner, the `PageTopBar` above their main; on Chat,
  Background tasks and Analytics the top bar sits inside the main, so those
  pages have none, which axe allows.
- A dialog adds no banner, main, contentinfo or complementary landmark. Its
  title row, footer and panes are `<div>`s, not `<header>`, `<footer>`,
  `<main>` or `<aside>`. A `<main>` is always a main; a `<header>` or
  `<footer>` is a banner or contentinfo unless it sits inside a main or a
  section; an `<aside>` is complementary unless it is unnamed inside a
  section. A dialog is neither, so the Patrol Launchpad's title row was a
  second banner over the Patrols page, and the Prompt library and Email
  templates each a second main over Chat. A screen reader already knows the
  dialog by its role and its title. Labelled navigation and regions inside a
  dialog (the Tools library's Categories and Status filters, the Email
  templates' example) are left as they are.
  `web/src/app/landmarks.test.ts` lists the files that may write those four
  elements and why; a dialog is never one.
- Headings go down one level at a time from the page's h1, the top bar's
  title. A section of a page is an h2 (Background tasks' Sleeping list was an
  h3 straight under the h1). A form used on a page and in a dialog takes its
  level from where it sits: `PatrolForm`'s `headingLevel` is 2 on the Patrols
  page and 3 under the Patrols & timers dialog's h2. The Guides pages have a
  second h1, the page's own title under the top bar's "Guides"
  (`web/src/app/help/page.tsx`, `web/src/app/help/[slug]/page.tsx`): axe
  allows two h1s, and it is a known gap.
- axe checks both in `web/e2e/mocked/a11y.spec.ts` (Guard tests, below).

### Spoken names

- `aria-label` and `aria-labelledby` go only on an element with a role that
  may be named. A `<div>`, `<span>`, `<label>`, `<p>` or `<kbd>` with no role
  (and Flag's `Card`, `Badge`, `Label` and the other components that render
  one) may not be named: screen readers may skip such a label or read it in
  place of the text, each in its own way. The #2102 QA round found fifteen:
  a stat card, the → between two values, an upload's ✓, a check list's ✓ and
  ✗, a radio's and a checkbox's `<label>`, a model's "Free", a run's step
  strip, a tab's count of fields to fix, a chat row's Live chip and link
  glyph, a chat's totals line; the guard below found a connection's
  "Connected" chip. The words go where a screen reader reads them: a
  role (`group` for a set of controls, `img` for a glyph that means
  something), text (an `sr-only` span beside an `aria-hidden` glyph, which
  changes nothing on screen), the control itself (the `<input>`, not its
  `<label>`), or nowhere when the label only repeated the visible text.
  In a chat, the clean copy (`web/src/app/shared/lib/cleanCopy.ts`) leaves
  out `aria-hidden` and `sr-only` content, so a glyph that belongs in copied
  text (the → in an approval card) is an `img`, not hidden.
- axe reports such a label only as "needs review" when the element has text,
  so `web/e2e/mocked/a11y.spec.ts` fails on that rule's needs-review too.

### Tabs

- Flag's `<TabsContent>` mounts only the open tab's panel, so a hidden tab
  neither fetches nor polls, and its panel's state goes when another tab
  opens. What a person chose or typed on a tab (a filter, a window, a sort,
  the week a board was paged to, a draft) is kept in the page's memory
  instead: the page owns a `PageMemoryProvider` and the panel reads
  `usePageMemory`, or `usePageMemoryObject` for fields that change together
  (`web/src/app/shared/hooks/usePageMemory.tsx`). It is kept until a reload
  or leaving the page, and never written to browser storage or the URL.
  Analytics, Background tasks, an open chat under Settings → Admin → Chats
  (its tabs, and its three ways to step in) and the Memories dialog (My
  memory and Team learnings) do this; a dialog's memory lasts until it
  closes. A secret typed into a form (an API key, a client secret) is not
  kept: it stays with the part that showed it.
- A Segmented or a row of chips that swaps which part of a page renders is a
  tab for this rule too (Memories' My memory / Team learnings, Upcoming's
  List / Week, the admin chats' Group by), and so is a list whose rows take
  turns being open. A choice that must outlive such a switch, and is not
  worth a provider, can live in the parent that stays mounted (the admin
  chats overview keeps the person it unfolded), or its part can stay mounted
  but hidden (an admin chat's three ways to step in, so a message being
  followed is still followed while a note is written; an edit in progress on a /patrols row, or a card of a chat's
  Patrols & timers, while another one, the new-patrol form or a search that
  leaves it out is shown: none is lost, and in Patrols & timers one form
  shows at a time; closing the row itself, Cancel or a save ends the edit,
  and a card that goes away hides nothing; the /patrols page's new-patrol
  form has one place, so the first patrol appearing beside it does not
  remount it). A part of such an edit left alone shows the patrol as it is
  now (and the chat's approval mode as it is), so a change made elsewhere
  meanwhile shows and is not sent back; a part changed in the edit shows,
  and saves, what was put in it.
  A form prompt's answers are kept by its id (`PromptLibraryForm`'s
  `keepAs`): for the page on Settings → Prompts, and while the prompt or
  email-template picker is open; an answer the prompt's current fields no
  longer take (a field gone, a choice no longer offered, an answer of
  another kind such as text for a field now a number) is not used. The
  connections directory keeps a card's **Set up…** form by connector while
  its chips or search show other cards, apart from the API key and the
  client secret and a URL field named like a credential (a token, key or
  password some vendors take in the address); a card shown again with its form open
  leaves the focus in the search box. A wizard's steps take turns too: the
  Patrol Launchpad holds its Ground rules step's typed rule and its save,
  and whether its Schedule step shows the custom builder, in the Launchpad
  itself while it is open. A draft that belongs to one row is
  keyed by that row, never shared by the rows (a project's team learning in
  the Projects dialog), and so is what is read for a row (that project's
  learnings: never another's while its own are read). Where a reader was in
  a scrolling view is kept too (an open admin chat's conversation opens
  again where it was read, or at the end if that is where the reader was,
  with the tool rows that were open).
- One editor that **Edit** on another entry fills is a choice, not a lost
  view: pressing Edit on another prompt (Settings → Prompts), memory
  (Settings → Memories), model provider or team learning replaces the open
  edit with that entry's, as it always has. So do a connection's **Rename**,
  **Share** and **Update key** under Settings → Connections (one of them
  open at a time, on one connection) and its **Add another account** (on
  one connection at a time).
- A kept form also keeps the flag that its request is on its way (saving,
  sending, deleting). The request clears it when it settles, even after its
  panel unmounted, so a panel that opens again while it is out shows the
  form busy instead of offering to send the same input twice. A list the
  write changes is read again where it is shown when the write settles
  (`useReadAfterWrite`): by the panel that sent it, or, if that one closed
  meanwhile, by the panel open by then, whose own read can predate the write.
  A result that lands late clears or closes only what still holds what it
  sent, and only its own form: a patrol's Pause, Resume or instructions save
  leaves its schedule editor open (and the other way round). An editor
  typed in meanwhile stays, and moves onto what the result left when it
  checks a version (a patrol's instructions and schedule) or is dropped
  when the settings it was started from change (a chat's settings, though
  not while its own save is out), so it neither warns about its own save
  nor is dropped by it. A draft that no
  longer applies (the chat's settings changed under it by someone else, or
  by a save of exactly that draft) is dropped when the form sees the
  change; a change and its undo made while the form was on another tab
  leave the draft in place, since it applies to the settings as they are
  again.
- Forms that kept what they sent after a recorded request still do (a
  transfer, a move to the recycle bin, a patrol's reason), so a request that
  fails when it runs can be corrected and sent again.
- A recorded request that a panel follows (`useRequestFollower`: a message,
  a transfer, a move to the recycle bin, a stop) is kept by the open chat
  too. Polling stops when the panel goes; the panel that opens next reads
  the request again and follows it to the end, so its status is back and
  the form does not look as if nothing had been sent. One poll per form: a
  new request replaces the one followed before. The Stop form in an admin
  chat's header keeps its request's progress, and that the stop is on its
  way, when **Cancel** closes it and it is opened again.
- Not kept: errors, statuses and loaded data (a tab loads again when it
  opens; a followed request's status is read again, as above), and a title
  typed to confirm a permanent delete, which is asked for again after a look
  elsewhere.

### Following the end of a chat

`web/src/app/chat/ui/stickToBottom.ts`:

- "The reader is at the end" is kept from scroll events (`trackPin`), measured
  from where they were last level with the end, not from the previous event,
  so a slow scroll up in sub-pixel steps counts.
- A reader at the end is carried to new content however far it moved. A
  reader who scrolled up further than the follow window (240px while a reply
  streams, 160px at rest) is not pulled back. A row that only changes height
  at rest is followed only for a reader who was at the end.
- While our own smooth scroll is under way, distance is judged when it lands.
- A hidden transcript (the Dashboard's Board pane, a page laid over the chat)
  takes no decision, and the reader is put back where they were when it shows
  again. The app placing the reader (the Board's jump to a message) overrides
  that (`requestHoldPosition`); a send or Jump to latest asks to be taken to
  the end (`requestFollowBottom`).

### Guard tests

- `web/e2e/mocked/escape-one-layer.spec.ts`: on each sidebar that floats over
  the page (the drawer over a dashboard at 1360px, the phone drawer at 390px,
  the overlay at 800px), each layer opened from it (the account menu, the
  gear's popover, the Customize panel with the focus on its select, on
  **Done**, and opened from **More options**): one Escape closes that layer
  only, the focus is back on its opener, and the next Escape closes the
  sidebar. Also a chat's rename field, the Customize panel's close button
  and **Done** by keyboard, the dialogs opened from the sidebar's menus, a
  menu, a rename field, `DialogShell` and `useDialogA11y` dialog opened from
  the sidebar over the open Customize panel (in chat view and over a
  dashboard), the chat's title rename and a chart's bars beside the open
  panel, and the inline editors ended by Enter or Escape (a renamed chat
  that moves to Today, a message resent by Enter). A new layer over a
  sidebar gets a row there. `useKeyboardShortcuts.test.ts` pins the hook's
  rule for every binding and the cmdk menus' keys (every `<Command>` in
  `src/app` and `src/components`); `Menu.test.tsx` the menu's hand-back;
  `escapeLayers.test.ts` the pass-on, and that each Radix layer in
  `src/app` and `src/components` whose outside handler calls
  `preventDefault` (read per element, whatever its parameter is called)
  passes Escape on.

- `web/src/app/layoutDefaults.test.ts`: the four defaults exist, no grid in
  `globals.css` goes without declared columns, label titles do not break
  inside a word.
- `web/e2e/mocked/layout-long-values.spec.ts`: System checks, Prompts and the
  chat sidebar with 100-character unbroken values at 320, 390, 768 and
  1280px; nothing past the screen, no sideways scroll, no button pushed out
  of view. The Patrol Launchpad there is held to a stricter rule, because a
  dialog's body scrolls on its own and its header and launch screens clip:
  every step, the launched, refused, unfinished and kept screens and the
  schedule-problem notices, at 320, 360, 390, 640 and 768px (the dialog is at
  its widest from 768px), in English, Spanish and Portuguese, with ordinary
  values and with the longest ones (an 80-character name with no space, long
  instructions, a long time zone, persona, tool and memory, a long server
  reason); every box ends inside each box that holds it and on screen, no
  text runs out of a box that shows it, and no word of ours is cut off by a
  box that clips (`truncate`, `overflow-hidden`) or broken across two lines.
  A value may be cut short where its box truncates it, or broken to fit.
  Its heading rows part (the checks in `_headingRows.ts`) walks the main
  pages (Patrols with the New patrol form, Chat, Background tasks with the
  New task form, Analytics, the Guides, Settings and its Connections,
  Prompts, Personas, Memories and Team pages, and Admin, Server, System
  checks, Users and Chats with a chat open) and the dialogs with a heading row (Keyboard
  shortcuts, Memories, Approval modes, Prompt library, Email templates, the
  Tools library with a long connector name, New project, Customize sidebar,
  and a chat's Patrols & timers, Share, Enable Autonomous mode, Download chat
  and Save as workflow), at 320 and 390px in Spanish and Portuguese. For
  every visible heading (h1–h3, `role="heading"`, a dialog's title): no word
  has its letters on two lines (a word longer than 30 characters is a value
  and may break), none of ours is cut short, everything in the rows it sits
  in ends inside the row, inside the nearest box that clips it and on
  screen, and a close button in those rows stays at the row's end beside the
  heading. A second set opens Share, the Tools library and an admin chat
  with a name made of one 58-character word, in English and Spanish at 320,
  390, 768 and 1280px, with the same checks; and every case fails when the
  page fell over to the error screen.
- `web/src/app/headingRows.test.ts`: reads the source. No heading element
  wears `break-all`, nor `overflow-wrap: anywhere` / `wrap-anywhere` unless
  it has nothing beside it, nor `min-w-0` unless it is cut short
  (`truncate`, `line-clamp-*`) or its only neighbour is a close button in a
  row that does not wrap, outside two listed exceptions (the top bar's
  title; the chat header's name, cut short by the rename button inside it);
  no `min-w-0` block holds a heading as its first child, with the same
  close-button exception, outside the top bar; no wrapping row holds a
  heading and a close button, outside the Prompt library (whose actions take
  a line of their own on a phone and whose row stops wrapping from sm); and
  the picker dialogs' title class (`.picker-modal__title`) has no
  `min-width: 0`.
- `web/e2e/mocked/layout-top-bar.spec.ts`: the top bar of Patrols,
  Background tasks, Chat and Settings at 320, 390, 768, 1024, 1280 and
  1440px, in English, Spanish and Portuguese, with the default sidebar and
  with the widest one plus a support button: every control ends inside the
  bar and on screen, the title and the subtitle take two lines at most, no
  word of ours is cut off or split, no button's word wraps, each control's
  name holds the words it shows, a button whose word gave way to its icon
  has a tooltip, with room to spare every button shows its word, and no
  "ResizeObserver loop" error is raised. Two more cases change the buttons
  after load (New patrol goes when the account turns out read-only; a
  label's words grow and shrink back) and check that the bar measures
  again.
- `web/e2e/mocked/layout-task-list.spec.ts`: Background tasks' Recent Tasks
  at 1920, 1440, 1280, 1024, 768 and 390px, in English, Spanish and
  Portuguese, with the sidebar at its default width, collapsed and at its
  widest, filled with the rows that make the table widest (every status, an
  unbroken title, a long creator, many and long tags, long zones and cron
  descriptions, every row button): the page never scrolls sideways; the
  table fits its frame; every button of every row or card and its logs badge
  sits wholly inside the frame or the card and on screen, and a click at its
  centre reaches it; a row's or a card's run, edit, stop and delete buttons
  sit on one line; no pill or task name is cut short, a creator or tag cut
  short has a tooltip holding all of it, and an everyday address is not cut
  short; the table shows where the list's own width is more than 55rem and
  the cards where it is not (and 1280px with the sidebar open shows the
  table), and at 1920px no status wraps. It then steps the window 2px at a
  time across the width where the list turns into cards and the one where a
  status may wrap; and checks that a status and a zone that may wrap have the
  accessible name, and copy with a real Ctrl+C, as one word.
- `web/src/app/cutShortValues.test.ts`: reads the source. Every element cut
  short (`truncate`, `text-ellipsis`, `line-clamp-*`, or a class whose rule
  in `globals.css` sets `text-overflow: ellipsis` or a line clamp) that
  carries a `title`, or sits in an element that does, is listed in its
  `ALLOWED` map per file and tag, with where a touch screen shows the whole
  value ("shown:"), why there is no value to show ("not a value:"), or that
  there is none yet ("not yet:"); it is compared exactly. It does not see a
  class list built outside the `className` attribute, a title in a spread, a
  value cut short in code (`id.slice(0, 8)`), a title passed to a component
  that cuts short inside it, or one with no tooltip at all. It also pins the
  project home's heading, where the sidebar's "shown:" entry sends a reader,
  as never cut short.
  `web/e2e/mocked/task-tags-readable.spec.ts`: Background tasks at 320 and
  390px with touch, in English, Spanish and Portuguese, with a 60-character
  tag, a long creator and a 120-character title: by tapping alone, the
  task's summary shows every tag, the creator and the ID whole and in view,
  the record's title shows the whole title, a record with no transcript
  shows the prompt, and the filter bar's chip shows the tag whole. A running
  task's live view at 320×568 and 390×844, with a 97-character tag, keeps
  the steps' box at least half the window (and 300px), the newest step in
  it and the dialog's header in view, with the tag whole in the summary
  above the steps.
- `web/src/app/radioGroups.test.ts`: every `role="radio"` has the shared
  radio-group keys and Tab stop.
- `web/src/app/clickableRows.test.ts`: no element in fleet's source wears
  `role="button"` (a `<button>` is always there to use), no table row takes a
  `role` or a `tabIndex` (an exception is listed in its `ALLOWED` map with the
  reason), and every `interactive` `TableRow`, and every element whose
  `onClick` is `clickRowPrimary`, holds its `data-row-primary` control.
  `web/e2e/mocked/a11y.spec.ts` runs axe over Background tasks' task list at
  1280 and 390px, in both themes and in English, Spanish and Portuguese, in a
  window tall enough to show the whole list (axe judges a name against the
  words shown only on screen), and checks that `nested-interactive` and
  `label-content-name-mismatch` reached every task's open button and both
  page buttons. `table.test.tsx` and `TasksTable.test.tsx` pin the click
  hand-off, the focus it moves, the keyboard path and the names.
- `web/src/app/focusKeptWhileBusy.test.ts`: every hand-built modal (an
  `aria-modal` in fleet's own markup) is built on `DialogShell` or
  `useDialogA11y` (the two that install the focus rescue; Flag's Radix
  dialogs are not checked),
  and no new raw control (a `<button>`, a field, a select, a fieldset, or a
  component that renders one) is natively disabled while busy: its `KNOWN`
  list holds the ones left, per file, and only shrinks. "Busy" is read from
  the name in `disabled={…}` (busy, saving, deleting, …). Flag's Button and
  Switch, and the settings atoms built on them, are not counted.
  `button.test.tsx`, `switch.test.tsx`, `focusRescue.test.ts` and the
  `DialogShell`, `useDialogA11y` and composer tests pin the behaviour; they
  fail if `button.tsx` or `switch.tsx` is re-added from Flag without the
  hook. `web/e2e/mocked/focus-kept-while-busy.spec.ts` presses busy controls
  from the keyboard in Chromium: Transfer ownership (the Button keeps the
  focus; Enter in the email field gives it to the dialog), Delete chat (a
  raw button: the focus goes to the dialog), and the composer's Send and
  Stop.
- `web/src/app/layers.test.ts`: the layers are in order, the labels sit
  between the sidebar and the dialogs, Flag's seven overlay components that
  portal are on the dialog or popover layer, no one-line `fixed inset-0`
  overlay in a `.tsx` file but the sidebar's own scrims is below the dialog
  layer, and the stylesheet's full-screen overlays below it are exactly the
  two it names (`.modal-overlay` at 1000, the shared page's background).
  Class lists built over several lines and inline styles are not scanned;
  `DialogShell.test.tsx` pins `DialogShell`'s layers.
  `web/e2e/mocked/sidebar-overlay-dialogs.spec.ts` opens each dialog the
  sidebar opens at 640, 768 and 900px with the sidebar still open behind it
  and checks that the element under the middle of its controls is the
  dialog's own; it clicks Delete in "Delete chat?" (at those widths, on a
  phone and over a dashboard) and Delete all in "Delete all temporary
  chats?" and waits for the request.
- `web/src/app/landmarks.test.ts`: only the files it lists (page shells,
  and headers and footers that only render inside a main or a section) write
  `<header>`, `<footer>`, `<main>` or `<aside>`, each as many times as listed;
  a dialog is never one. `web/e2e/mocked/a11y.spec.ts` runs axe's landmark
  and heading rules (best-practice: one main, at most one banner and
  contentinfo, no landmark of those or complementary inside another, unique
  names, nothing outside a landmark, an h1, no skipped heading level) with
  the WCAG ones, on its pages and with the Launchpad and the Prompt library
  open over a page.
- `web/src/app/ariaLabelNeedsRole.test.ts`: no `aria-label` or
  `aria-labelledby` in fleet's source (Flag's `components/ui` aside) on a
  role-less element that may not be named, on one with a role that may not
  be (`presentation`, `paragraph`, …), or on a component listed as rendering
  one (found through the file's imports, under any local name), unless it is
  given a role; exceptions go in its `ALLOWED` map with the reason, and it has
  none. cmdk's `CommandGroup` and `CommandEmpty` replace a role passed in, so
  they may never be named; Flag's `Separator` may be once it is
  `decorative={false}`. It parses the source (a role or label passed in an
  object-literal spread counts; one in a spread variable is not seen). A
  second check fails when a component anywhere in `src` that hands its rest
  props to such an element as its first is missing from the list, and a
  third when a listed name is no longer exported. `web/e2e/mocked/a11y.spec.ts`
  fails on `aria-prohibited-attr`'s needs-review as well as its violations,
  over every page it checks, among them Background tasks with its agent-pool
  stat cards and a task's log with its overview strip.
- `web/src/app/tabPanels.test.ts`: every file that renders tab panels
  (`<TabsContent>`, `role="tab"`) is listed, either with the page that owns
  its `PageMemoryProvider` and the test that runs `expectKeptAcrossTabSwitch`
  (`web/src/test/tabSwitch.ts`: set a tab's controls, visit each other tab,
  come back, the controls hold their values), or with why nothing on its
  tabs needs keeping; and a file that keeps something in page memory keeps
  its in-flight flags there too, apart from a listed few with the reason. It
  cannot tell a Segmented that swaps views from one that picks a value, nor a
  list whose rows take turns being open, nor see a kept form that has no
  in-flight flag at all, so those are checked in their own tests, named in
  its header (/patrols, a chat's Patrols & timers, Settings → Prompts and
  the pickers among them). `web/src/test/tabSwitch.test.tsx` checks the
  check itself: a panel holding its choice in component state fails it.
- `web/e2e/mocked/table-pinned-column.spec.ts`: every pinned table above at
  390, 768, 1280 and 1920px, in English, Spanish and Portuguese, with short
  and long names; scrolled to its end, the pinned header and cells sit at the
  box's start edge, wholly inside it, with nothing painted over them, on an
  opaque background, at most half the box wide, with no value cut short and
  no link's focus ring clipped; the pinned column is never wider than
  without the pinned cells' width rules, and a table that fits without them
  fits with them; the usage table with long key names overflows
  at every width; the page does not scroll sideways; a date in the first
  column is one line; and axe finds nothing in the tables at phone width in
  either theme. Each view is also measured in a desktop window opened at
  1280px, where the navigation rail starts open.
  `web/src/components/ui/table.test.tsx` pins the markup and scroll state.

## Deviations

- Four `@flag/*` registry components were edited in place:
  `web/src/components/ui/switch.tsx` (a larger touch target, and keeping the
  focus when disabled, above), `web/src/components/ui/tabs.tsx` (a focus
  ring that renders), `web/src/components/ui/table.tsx` (the pinned column,
  above) and `web/src/components/ui/button.tsx` (keeping the focus when
  disabled), with the focus hook in `web/src/hooks/` (the registry's `hooks`
  alias). They are not in `flag.lock`, so a later `npx shadcn add` would
  overwrite them; all of it should go upstream to Flag.
- Flag's seven overlay components (dialog, alert-dialog, sheet, popover,
  select, dropdown-menu, tooltip) were already edited in place to fleet's
  values (`z-[1100]`, `z-[1300]`) when fleet moved onto them (#2146). The
  layers keep those numbers, so the components were not edited again and
  still name the numbers rather than the tokens; `layers.test.ts` fails if a
  re-add resets them. A layer scale belongs upstream in Flag.
- Dashboard view between 640 and 767px no longer shows the mark beside the
  title or the Esc keycap on Exit: that is the room the status needs to stay
  whole in Spanish and Portuguese. Escape still exits.
- Below 375px the six Background-tasks stat cards are two across rather than
  three, so no title has to split a word.

## What it does not do

- Outside a dialog, a raw control disabled while busy still drops the focus
  onto the page: the approval cards, the settings editors (Personas, Skills,
  Prompts, Shared files, Features, Providers, Connections' cards and rows),
  the project home's editors, the Patrols page's actions, the inline chat
  rename field and the others listed in `focusKeptWhileBusy.test.ts`. Many
  of them also close or remove their buttons once the work is done (a saved
  persona closes its editor, a decided approval card loses its buttons), so
  keeping the focus while busy would not be enough: each needs to say where
  the focus goes next. Flag's Input, Textarea and NativeSelect do not keep
  the focus either; in a dialog it goes back to the dialog.
- In a dialog, a raw button disabled while busy gives the focus to the dialog,
  not back to the button when the work is done.
- Chromium was measured (the focus moves to `<body>` for a native disable, a
  removal, `hidden`, `inert` and a disabled fieldset, with a `focusout`);
  Firefox and Safari were not.
- `<br>` outside a table is not a line break, so an address written with the
  tag at the end of each line shows the tag (as it did before this work).
  While a table streams in, a tag at the end of the cell being written shows
  until the next piece of text arrives.
- The Patrol Launchpad's Launch button still gives no reason when it is
  greyed out.
- Sending while a reply is still running queues the message and does not take
  the reader to the end.
- Inside the follow window a new message or streamed text still carries the
  reader to the end even if they had scrolled up a little: while a reply is
  streaming, one mouse-wheel notch up (about 100px) is taken back by the next
  piece of text, and only a larger scroll holds. The windows are unchanged
  from before this work; now that "the reader scrolled up" is tracked
  reliably, they could be dropped for such a reader.
- Under reduced motion, a last row that grows by more than the idle window
  after a reply finishes is not followed (the same as before).
- At 320px in Spanish and Portuguese, Background tasks, Prompts and Features
  still scroll sideways by 12–43px. That predates this work.
- The long-value defaults were tested with fields a person can type and with
  status, label and path fields. A value in a flex row without `min-w-0` can
  still widen its container; two such places are known and need
  system-defined values to trigger (a connection category, a memory kind).
- The layers order what floats; they cannot lift a dialog out of a box that
  makes a stacking context of its own (an animated settings panel, a
  transformed sidebar). `DialogShell` renders where it is used, so a dialog
  rendered inside such a box is still bounded by it. Of the dialogs the
  sidebar opens, Sign out and the Patrol Launchpad portal to `<body>` for
  that reason (Customize is Flag's Sheet, which portals too); the row menu's,
  the projects' and the shortcuts' dialogs render from `chat-experience.tsx`,
  outside the sidebar. The Connections page's dialogs portal out of the
  settings panel's entrance animation the same way.
  The other literal values (the labels at 400–600, `.modal-overlay` at 1000,
  the pickers at `z-[1200]`, the settings user editor at `z-[400]`, the
  model picker's list at 1100) keep their numbers inside the documented
  order rather than taking tokens.
