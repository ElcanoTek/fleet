# Fleet web — Playwright e2e

Browser-driven end-to-end tests for the unified Fleet frontend: the React SPA
(`web/`, built by Vite) served by fleet's Go browser tier (`internal/webui`),
which hosts both the `/chat` and `/orchestrator` views behind one request gate.

There are three lanes, each a separate Playwright project selected by env in
`playwright.config.ts`:

| Lane | Dir | What runs | Backends | LLM | CI |
| --- | --- | --- | --- | --- | --- |
| **mocked** (default) | `e2e/mocked/` | the real browser tier (Go gateway + built SPA) | every `/api/*` call is route-intercepted by Playwright | — | ✅ PR gate (`playwright` job, every PR into `main`) |
| **live** | `e2e/live/` | the *fully real* stack — Postgres, both Go listeners, SSE, scheduler/worker pool, rootless-Podman sandbox | **real** | faked by `cmd/fake-llm` over `OPENROUTER_BASE_URL` | ✅ PR gate (`e2e-live` job, every PR into `main`) |
| **canary** | `e2e/canary/` | the same real stack | **real** | **real** Fleet default OpenRouter model | ❌ nightly/manual, secret-gated, never a PR gate |

```bash
cd web
npm ci
npx playwright install --with-deps chromium

npm run test:e2e            # mocked (default project)
npm run test:e2e:mocked     # mocked, explicit
npm run test:e2e:live       # live — boots the real stack (E2E_LIVE=1, --project=live)
npm run test:e2e:canary     # canary — real model (E2E_CANARY=1; needs OPENROUTER_API_KEY)
```

Both real-stack lanes are booted by `scripts/e2e-boot-server.sh`, which
`playwright.config.ts` launches as the `webServer` in live/canary mode. See
[`live/README.md`](live/README.md) for the full live/canary contract (what is
real, the `[[scenario:NAME]]` / `[[echo:TEXT]]` fake-LLM markers, required env,
and determinism measures).

---

## Mocked suite (the fast CI lane)

Deterministic: it drives the *real* browser tier — `cmd/web-e2e-server`, the
Go gateway (`internal/webui`) booted alone with the production bundle
embedded — but replaces every backend call with Playwright route interception.
No database, no Podman, no API keys — reproducible on a bare runner.

```bash
cd web

# Builds the bundle and the harness, then runs the suite.
npm run test:e2e:mocked

# Reuse the last build (faster loop when only specs changed).
E2E_SKIP_BUILD=1 npm run test:e2e:mocked
```

There is one mode: local runs and CI both drive the shipped bundle behind the
shipped gate. The gateway boots with throwaway test values (a test
`APP_SESSION_SECRET`, and a freshly generated Ed25519 `AUTH_SIGNING_PUBKEY` so
the "Use Elcano email" path renders). An `/api/*` call a spec does not
intercept reaches the gateway and answers 502 (no backend).

### How the mocks work

- **Auth** — `e2e/mocked/_session.ts` mints the two session cookies the
  request gate accepts directly: the `elcano_session` HMAC cookie (password path)
  and the `elcano_auth` Ed25519 cookie (magic-link path, signed with the test
  keypair whose public half is in `playwright.config.ts`). So specs start
  "already logged in" and exercise the *real* middleware gate without a backend.
- **API surface** — `e2e/mocked/_mocks.ts` provides `mockChatBoot()` (the chat
  shell's mount calls) and `sse()`/`fulfillSse()` (server-sent-event framing
  matching chat-server's wire format). Each spec layers its scenario-specific
  routes (the chat stream, the orchestrator task list, …) on top.
  `fulfillRecordedTurn()` serves a turn **recorded from the real Go producer**
  (`testdata/contracts/chat-stream/*.sse`, see
  [`docs/TESTING-STRATEGY.md`](../../docs/TESTING-STRATEGY.md)) — prefer it to
  hand-written `fulfillSse()` frames whenever a spec just needs a realistic turn,
  because a recording is regenerated when the protocol changes and a
  hand-written stream is not.

### Specs

| Spec | Asserts |
| --- | --- |
| `login.spec.ts` | unauthenticated `/chat` redirects to `/login`; `/orchestrator` is gated by the same middleware; the chat login card renders the password form and the "Use Elcano email" link; a verified password login lands on `/chat`; an invalid password stays on `/login`; the magic-link button bounces to the auth-service flow; a valid `elcano_auth` cookie authenticates the same as a password session; a signed-in non-member sees the Operations Center no-access card (no username/password bypass). |
| `a11y.spec.ts` | axe (`@axe-core/playwright`) finds no violations on `/login`, the empty `/chat`, `/help`, `/patrols` with its New patrol form open, the Patrol Launchpad over `/patrols` and the Prompt library over `/chat`, in both the light and the dark colour scheme; and on the keyboard shortcuts overlay over `/chat` (the `?` key), in both schemes, on a desktop and on a phone, in en, es and pt, where it once failed `aria-prohibited-attr` (an `aria-label` on each row's `<kbd>`) and `scrollable-region-focusable` (a list that scrolls with nothing a keyboard can reach); on Background tasks' task list, with the agent-pool stat cards, on a desktop and on a phone in en, es and pt; and on a task's log with its overview strip, in en and es. It also fails on `aria-prohibited-attr`'s "needs review", not only its violations: an `aria-label` on a role-less element that has text (the stat cards and the overview strip once had one) is never a violation in axe (`src/app/ariaLabelNeedsRole.test.ts` pins the rule in the source). It runs WCAG 2.x A + AA and, from axe's best-practice set, the rules for the page's structure: `landmark-one-main`, `landmark-no-duplicate-banner`, `landmark-no-duplicate-contentinfo`, `landmark-no-duplicate-main`, the four `landmark-*-is-top-level` rules for banner, contentinfo, main and complementary (`landmark-complementary-is-top-level` is deprecated in axe 4.x, so the spec names it to run it), `landmark-unique`, `region`, `page-has-heading-one` and `heading-order`. The rest of best-practice is not run: those rules are not about structure, and turning them on is a change of its own. |
| `schedule-picker-a11y.spec.ts` | the shared schedule picker in the Launchpad, the composer's Patrols & timers dialog, the Patrols page form and Settings → Personas: axe (WCAG 2.x A + AA, which includes label in name) finds no violations, in light and dark (one host per scheme in every mode, the others in the modes that differ by host), and on the Patrols page in es and pt; each mode button is named by its own words, a click on Repeat or Time zone focuses that field, the day buttons are named by their abbreviations, announce their state and toggle with Space or Enter, and the only day on says why it cannot be turned off and stays in the tab order. |
| `admin-chats.spec.ts` | Settings → Admin → Chats at desktop and phone widths: people needing attention first; the attention tile narrows the page; a chat opens with what it is waiting on and the conversation read-only as its owner sees it; pinning a note sends the text and shows it unacknowledged; the owner sees the note above their conversation and **Got it** folds it and reports which text was read. No sideways scrolling, no axe violations. |
| `chat.spec.ts` | authenticated `/chat` reaches the empty composer; a sent turn streams text deltas + a final assistant message; the streamed `tool.call`/`tool.result` render in the execution trail; config-driven empty-state cards render from a stubbed `/api/client-config`. |
| `protocol-pills.spec.ts` | the neutral fallback pills render; the Summarize form templates its prompt and the mocked chat echoes it; the Draft form gates on its required field then sends the template. |
| `orchestrator.spec.ts` | the dashboard loads stats + the task list; a task is created via `<McpServerPicker>` with an `mcp_selection` and no `target_node_name`; opening a task renders its log viewer. |
| `cross-view.spec.ts` | one authenticated session navigates `/chat` ↔ `/orchestrator` via in-app links, never bouncing to `/login`. |
| `sidebar-redesign.spec.ts` | the sidebar with a lot in it (about 200 chats, a dozen projects, teammates' chats, patrols): it scrolls as one and never sideways, and passes axe, in light and dark, on a desktop and on a phone; the + menu, the Chats menu and a row's ⋯ menu; one status per row; the gear's quick Customize panel and the full one; drag and keyboard resize; the collapsed strip; the `/patrols` page (mine, shared with me, empty, failed); the same sidebar on `/orchestrator` with a way back to a chat; the strip and slide-over in dashboard view. |

---

## Live & canary suites (real stack)

These boot the whole real stack and are documented in
[`live/README.md`](live/README.md). The live lane runs on every PR (`e2e-live`);
the canary is a nightly/manual drift detector that skips cleanly without an
`OPENROUTER_API_KEY` secret and is never a PR gate.
