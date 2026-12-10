# Chat Clipboard Formatting

Scope note for clean copy-and-paste formatting in the Fleet web chat UI (`web/src/app/shared/lib/cleanCopy.ts`, `web/src/app/shared/lib/clipboard.ts`, and transcript surfaces).

## Problem

When a user selects text in Fleet chat and copies it (`Ctrl+C` / `Cmd+C`), browsers serialize the selection to `text/html` with computed inline styles (`background-color`, `color`, `font-family`, `font-size`). Pasting that HTML into Microsoft Teams, Outlook, Word, or Google Docs renders Fleet's surface background as a colored text highlight/overlay and carries dark/light theme text colors into the destination editor. Separately, clicking the reply **Copy** button previously wrote only raw Markdown (`text/plain`), leaving literal `**` and `|` syntax in rich-text editors.

## What shipped

1. **Transcript selection copy interception (`handleCleanCopy`)**
   - Attached via `onCopy` on `ChatTranscript`, `ReadOnlyTranscript` (public share and team views), and `AdminTranscript`.
   - Leaves editable controls (`<input>`, `<textarea>`, `contentEditable`) and collapsed/empty selections completely untouched.
   - Strips all inline `style`, `class`, `id`, `data-*`, and `aria-*` attributes, plus UI chrome (`.assistant-markdown-pre-toolbar`, `.diff-block-toolbar`, `.reply-actions`, `.sr-only`, `<button>`, `<svg>`, `[aria-hidden="true"]`, `[role="button"]`).
   - **Plain-text-only shortcut:** When the sanitized selection contains no rich formatting (e.g. a single plain paragraph or phrase), only `text/plain` is written to the clipboard so the destination app applies its own native styling with zero highlight or font override.
   - **Rich semantic HTML:** When the selection contains semantic structure (`p` × 2+, `h1`–`h6`, `strong`/`b`, `em`/`i`, `u`, `s`/`del`, `a`, `ul`/`ol`/`li`, `blockquote`, `pre`/`code`, `table`/`thead`/`tbody`/`tfoot`/`tr`/`th`/`td`, `hr`, `br`, `sub`/`sup`), writes both clean style-free `text/html` and `text/plain`.
   - **Partial selection fidelity:**
     - Restores enclosing inline semantic ancestors (`a`, `strong`, `em`, `code`, `pre`, …) when a selection lies wholly inside formatted text.
     - Wraps orphaned `<li>` selections in `<ul>`/`<ol>` and computes the `<ol start="...">` offset from the first selected item's position in the source list.
     - Wraps orphaned table sections/rows/cells in `<table>` and preserves empty `<td>`/`<th>` cells so values stay aligned under the right column header.
     - Reconstructs unified diff rows (`+`/`-`/` ` prefixes) for partial selections crossing a `DiffBlock` without pulling in unselected diff lines.
     - Converts GFM task-list checkboxes to `[x] ` / `[ ] ` markers and preserves `<img>` elements as labeled links (`<a href="...">alt</a>` for `http:`/`https:`/`mailto:`, or plain alt text otherwise).
     - Converts preserved single newlines inside `.assistant-markdown-p` (`white-space: pre-wrap`) into `<br>` elements without doubling `<br>\n` hard breaks or altering `<pre>`/`<code>` whitespace.
     - Filters all `<a href>` attributes to `http:`, `https:`, and `mailto:` (unwrapping unsafe schemes).
2. **Rich reply Copy button & `y` shortcut (`copyRichText`)**
   - `CopyButton` on assistant replies (`ChatTranscript`, `TeamChatViewer`) and the `y` keyboard shortcut (`copyLastResponse`) write both the raw Markdown (`text/plain`) and clean style-free semantic HTML (`text/html`) via `ClipboardItem` when supported, falling back transparently to `navigator.clipboard.writeText(text)` when `ClipboardItem`/`clipboard.write` is unavailable or rejected, when the reply has no rich formatting, or when the reply includes an `InlineHtmlPreview` `<iframe>` whose source is not represented in the parent DOM.
   - Code-block and diff-block Copy buttons (`AssistantContent`, `DiffBlock`) remain plain-text only.

## Deliberately excluded / deferred

- **No binary image blobs on clipboard:** Workspace images and charts are preserved as labeled links (or alt text) rather than fetched and encoded as `image/png` clipboard items, avoiding async fetches that break browser user-gesture clipboard requirements.
- **No Markdown-to-HTML runtime dependency:** Rich HTML is derived by sanitizing the already-rendered ReactMarkdown DOM, keeping `web/package.json` runtime dependencies unchanged.
- **Non-chat pages:** Settings forms, logs, and `/help` guides are outside the chat transcript `onCopy` handler.
