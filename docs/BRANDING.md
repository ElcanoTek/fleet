# White-labeling fleet from a bundle

Everything a deployment shows about itself — name, login copy, palette, and the
mark in the navigation rail — comes from the client-config bundle's
`manifest.yaml`, not from fleet's source. This page is the complete list of what
is bundle-driven, what is not, and why.

## `branding:` reference

```yaml
branding:
  app_name: "Acme"
  login_title: "Welcome aboard."
  login_tagline: "Sign in to your workspace and pick up where you left off."
  share_title: "Acme — your team's AI workspace"
  share_description: "Persistent multi-turn conversations with real tool use."
  logo: "assets/acme-mark.svg"
  share_image: "assets/acme-share.png"
  loading_logo: "assets/acme-loading.svg"
  support:
    label: "Contact Support"
    email: "support@example.com"
    title: "Direct Support"
    subject: "Workspace Feedback / Support"
    message: |-
      Have a question or want something tuned for your workflow? Reach out anytime.
  colors:
    dark:
      primary: "#e6007e"
      border_strong: "rgba(230, 0, 126, 0.55)"
      rail_hover: "rgba(255, 255, 255, 0.07)"
    light:
      primary: "#a4005a"
```

A sparse block is fine: every field falls back to the generic value in
`clientconfig.applyBrandingDefaults`, which is the same source of truth the
no-bundle UI uses, so a partially branded bundle can never drift from the
default experience.

### Strings

`app_name`, `login_title`, `login_tagline`, `share_title`, `share_description`
reach the browser two ways: through the member-gated `/client-config` for
in-app, post-login surfaces, and through the token-gated, identity-less
`/brand/meta` for everything that renders **without a session**.

`/brand/meta` exists because the surfaces that most define a deployment's
identity are all pre-auth or account-less, and none of them can reach
`/client-config`:

| Surface | Why it can't use `/client-config` |
|---|---|
| The login card's title + tagline | Renders before a session exists |
| `<title>`, `og:*`, `twitter:*` | Resolved server-side with no user; unfurl scrapers are anonymous |
| `<meta name="theme-color">`, the PWA manifest | Same, and neither can read a CSS variable |

The web tier reads it in-process through `internal/webui/brand.go` (cached
for 60s, and it **never fails a page** — every failure path returns the same
defaults `clientconfig.applyBrandingDefaults` gives a sparse manifest). The
page head Go renders into `index.html` (`<title>`, `og:*`, `twitter:*`,
`theme-color`), the bootstrap JSON the login card reads, and
`/manifest.webmanifest` all resolve from that one helper, so the tab, the login
page, the share card, and the installed app cannot disagree about what the
deployment is called ([ADR-0091](adr/0091-go-serves-the-browser-tier.md)).

Every field on `/brand/meta` is public **by construction** — the app name is in
the browser tab, the login copy is printed on the pre-auth page, the share
strings go into OG tags anonymous scrapers read, and the backgrounds are already
served to that audience by `/theme.css`. It deliberately does **not** carry the
rest of `/client-config`: the empty-state catalog is workspace content, not
public identity.

Everything above is resolved per request (Go renders `index.html` on every
page load), so there is no build-time branding to go stale: the old Next.js
tier's two traps — a statically prerendered manifest and metadata baked into
prerendered HTML — cannot recur, and `NEXT_PUBLIC_APP_NAME` is no longer read.

`/api/theme`, `/api/brand/logo`, and `/api/brand/share-image` are in the
web tier's public-path set (`internal/webui/gateway.go`) because something outside a session fetches them.
For the share image that is a hard requirement rather than a convenience:
link-unfurl scrapers are anonymous, so an `og:image` behind the session gate
renders no preview at all. `/brand/meta` has no browser route at all: it
is read only server-side, by `internal/webui/brand.go`, so there is nothing to expose
publicly and the surface stays smaller.

The bar for adding a route to this class is that its response is public **by
construction** — already visible to anyone who can load the login page or scrape
a shared link — not merely that it looks non-sensitive. `/client-config` stays
member-gated because it also carries workspace content.

### Support contact (`branding.support`)

A bundle may optionally declare `branding.support` to render a prominent support
or escalation pill button in the top bar across every authenticated surface
(Chat, Operations Center, Settings, and Guides). Clicking the button opens a
dialog with the configured message, a copyable email address, and a `mailto:`
action.

| Field | Required | Description |
|---|---|---|
| `label` | Yes | Button label shown in the top bar (and fallback dialog title when `title` is omitted). |
| `mobile_label` | No | Compact button label shown in the top bar on narrow viewports (`< 40rem`); defaults to `"Help"` when omitted. |
| `email` | Yes | Plain email address (`local@domain`); validated at bundle load (`fleet validate-config`) and rejected if it contains a display name or URL/query characters. |
| `title` | No | Heading shown at the top of the support dialog (defaults to `label`). |
| `message` | No | Body copy shown inside the dialog; blank lines split paragraphs. |
| `subject` | No | Default subject line URL-encoded onto the `mailto:` link. |

`branding.support` is served **only** on the member-gated `/client-config`
route (never on `/brand/meta`), so operator or escalation contact details are
not exposed to unauthenticated visitors or link-unfurl scrapers. When omitted,
no support button is rendered.

### Loading logo (`branding.loading_logo`)

While the assistant works, the chat shows an animated mark beside the status
line. Which one, first match wins:

1. **`loading_logo`**: the bundle's own animated SVG, shown as it ships.
2. **`logo`**: the bundle's still mark inside a halo Fleet animates in the
   theme's primary color.
3. Neither: Fleet's orbital mark.

`loading_logo` is an SVG that animates itself with CSS `@keyframes` in its own
`<style>`. It is rendered in an `<img>`, so it runs no script, loads no other
file (fonts and images must be inline) and does not see the page's CSS
variables: give it literal colors that read on both the light and the dark
background. Draw it for about 20 px, and stop the motion for people who ask for
that, which Fleet does for its own marks but cannot do inside your file:

```css
@media (prefers-reduced-motion: reduce) { * { animation: none !important; } }
```

A bad file fails at bundle load (`fleet validate-config` reports it). It must be
a bundle-relative regular file that stays inside the bundle after symlinks are
resolved, end in `.svg`, be at most 256 KiB, be well-formed XML with an `<svg>`
root, and hold no `<script>` and no `on*` event handler.

It is served at `/api/brand/loading-logo` with an ETag, `nosniff` and a
`default-src 'none'; style-src 'unsafe-inline'; sandbox` policy. Unlike the logo
it is **not** a public path: only the signed-in chat shows it. A manifest is
decoded strictly, so add the field only once every deployment that loads the
bundle runs a Fleet release that knows it.

## Applying a change

Bundle branding is read when the bundle loads, so a re-theme takes a restart
(`fleet restart`); downstream caching is 5 minutes. `fleet validate-config`
reports a bad `logo`, `share_image` or `loading_logo` before you restart into it.

Unfurl scrapers cache aggressively on their own side, so a changed `share_image`
can take a while to appear in Slack even after a restart — Slack's
`/slackdebug` unfurl tools and `cards-dev.twitter.com/validator` force a refetch.

## Demo mode

`FLEET_DEMO_MODE=true` is for a dedicated demo box: it adds **Settings →
Branding**, where a presenter puts a prospect's brand on the running Fleet
without touching the bundle or restarting. Off (the default), the page and its
nav and search entries are gone, `/demo-branding*` answers 404, and branding is
the bundle's alone. Do not turn it on in production: any signed-in member who
is not a Viewer can change the brand for everyone.

What the page sets, each on top of the bundle and each optional:

| Setting | Effect |
|---|---|
| Logo | PNG, JPEG, WebP or SVG, up to 1 MiB. Replaces `branding.logo` everywhere it shows. The type is read from the file's bytes; an SVG with scripts, event handlers, embedded pages or links to other sites is refused. |
| Loading spinner | `ring`, `halo`, `pulse` or `orbit` around the logo. Choosing one, or uploading a logo, sets the bundle's `loading_logo` aside. |
| Primary, Accent | The same color in both themes. The text on primary buttons (white or near-black), their hover and the other derived colors are computed for WCAG AA. Accent also fills an unset `secondary`. |
| Light and Dark background | `background` of that theme only; panel surfaces keep their colors. |
| App name, Sign-in title and tagline | The sidebar, the tab, the sign-in page and link previews. `share_title` follows the app name. |

The sign-in page shows the rebrand too. The presenter's own page repaints on
save; other open pages pick it up on their next load. **Reset to default** drops
every override and the logo.

The same from a shell on the box, applied to the running server with no restart:

```sh
fleet demo-branding show
fleet demo-branding set --app-name "Globex" --primary '#0d9488' --spinner ring --logo ./globex.svg
fleet demo-branding set --login-title ""    # an empty value goes back to the bundle's
fleet demo-branding reset
```

`set` changes only what you pass; `--clear-logo` removes the logo, and `--json`
prints the resulting state. Quote the colors, or the shell reads `#` as a
comment. The command calls the orchestrator's `/admin/demo-branding` with
`ADMIN_API_KEY`, both found in the server env file as for `fleet mcp reload`.
It exits 4 when the server is not in demo mode, 1 for a refused value.

The overrides live in `<FLEET_DATA_DIR>/demo-branding/` (`branding.json` and
`logo.<ext>`, mode 0600) and survive a restart. In demo mode the theme, logo and
brand metadata are served `no-cache`.

Not rebranded: `share_image`, the support contact, the empty state, and the
name in approval alerts and the A2A agent card, which stay the bundle's.
