# ADR-0139: An HTML file from a chat runs confined in the side panel

- **Status:** Accepted
- **Date:** 2026-12-30 (date this record was written)
- **Deciders:** fleet maintainers

## Context

The assistant makes HTML reports and decks. Until now every route that serves a
workspace file forced such a file to download, and the reader opened it in a tab
of its own, where it can do what any web page can. People asked to see it beside
the chat (docs/SIDE-PANEL.md).

The file is not trustworthy. A model wrote it, perhaps after reading a web page
or an email that told it what to write. And it cannot simply be shown without
scripts, as a chat's inline HTML preview is: a `.bento.html` deck is a program,
and draws nothing without them.

## Decision

We show an HTML file in the side panel with its scripts running, confined by
three things that hold together:

1. **An origin of its own.** The response carries `sandbox allow-scripts` and the
   frame has `sandbox="allow-scripts"`. Never `allow-same-origin`, which would
   hand the file the reader's session; nor `allow-popups`, `allow-forms`,
   `allow-top-navigation` or `allow-downloads`.
2. **Nothing from outside the file.** Its policy is `default-src 'none'`, with
   only inline, `data:` and `blob:` sources. No directive names a host or
   `'self'`.
3. **A frame that cannot leave.** The app's own policy keeps `frame-src 'self'`,
   so the file cannot carry data away by sending its frame to another address.
   The route refuses to serve the file as anything but a frame
   (`Sec-Fetch-Dest`), because outside the app this third part is missing.

One route does this: `GET /api/conversations/{id}/preview/{path}`. It serves
`.html`, `.htm` and `.pdf`, with a type set from the name. Who may read the file
is decided by the workspace file handler, as for a download. Every other route
still forces an HTML file to download. The app must not act on `message` events
from its window: a confined file can post them.

A PDF is drawn by the browser's own viewer, which keeps it apart from the page.

## Enforcement

- `internal/webui/preview_test.go`: the policy, the refusals, and the page's
  `frame-src`.
- `web/e2e/live/side-panel-documents.spec.ts`: a hostile file on the real server,
  in a real browser, reports what it managed to do.
- `web/src/app/chat/ui/sidepanel/SidePanel.test.tsx`: the frame's `sandbox`.
- Nothing enforces the rule on `message` events. On the day this was written the
  app listened to none.

## Consequences

- A report that loads a chart library from a CDN, or a picture saved beside it,
  shows without them. The panel says so.
- Links in the file do not open. The panel puts the file back and says so.
- **WebRTC is not covered.** No policy in use by browsers today blocks it, so a
  hostile file could send what it contains, and the reader's IP address, to a
  server of its choosing over UDP. It cannot send anything from the chat or the
  app, which it cannot read. The same file opened from a download has the whole
  network.
- A file that loops for ever can slow the tab until the panel is closed or the
  page is reloaded. The panel is not reopened by a reload.

## Alternatives considered

- **Without scripts** (`sandbox=""`): safe, and blank for every deck.
- **A separate domain for files**: the strongest separation, and what large
  hosts do. It needs a second name and certificate for every installation, for
  a gain the opaque origin already gives.
- **Cleaning the HTML**: a sanitiser that keeps scripts protects nothing.
- **A PDF library in the page**: a large dependency and parser for something
  every supported browser does itself.
