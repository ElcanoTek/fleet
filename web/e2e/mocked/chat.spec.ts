import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot, fulfillSse, fulfillRecordedTurn } from "./_mocks";

// Mocked e2e for the chat view. An authenticated /chat load reaches the empty
// composer state, and sending a message streams a recorded turn — tool calls,
// their results, text deltas and a final assistant message — that the shell
// renders. Every /api/* call is intercepted by Playwright (no Go chat-server),
// so the suite is deterministic. CHAT_MOCK_MODE=1 is set on the server so the
// same mock contract the live harness relies on stays wired.

// A streaming turn RECORDED from the real Go producer (the "tool-loop"
// contract recording): turn.started, a bash call that succeeds, one that exits
// non-zero, a view_file that errors, the streamed answer, turn.completed.
// Recorded, not hand-written, so it cannot drift from what the server sends.
async function mockStreamingTurn(page: Page) {
  await page.route("**/api/chat", (r: Route) => fulfillRecordedTurn(r, "tool-loop", "conv-1"));
}

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

test("authenticated /chat reaches the empty composer state", async ({ page }) => {
  await mockChatBoot(page);
  await page.goto("/chat");
  await expect(page.getByRole("heading", { name: /what can i help with/i })).toBeVisible({
    timeout: 15_000,
  });
  // The composer is mounted and ready for input.
  await expect(page.getByRole("textbox").first()).toBeVisible();
});

test("a Git-backed library prompt can be selected into the chat composer", async ({ page }) => {
  const content = "name: Weekly brief\ngoal: Summarize the week\n";
  await mockChatBoot(page);
  await page.route("**/api/orchestrator/prompts", (r: Route) =>
    r.fulfill({
      json: [
        {
          id: "git:weekly.yaml",
          name: "Weekly brief",
          description: "Summarize the week",
          content,
          source: "git",
          visibility: "workspace",
          read_only: true,
          owned_by_caller: false,
          path: "prompts/weekly.yaml",
        },
      ],
    }),
  );

  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });
  await page.getByRole("button", { name: "More options" }).click();
  await page.getByRole("menuitem", { name: "Open prompt library" }).click();
  await expect(page.getByRole("dialog", { name: "Prompt library" })).toBeVisible();
  await page.getByRole("button", { name: "Use prompt" }).click();
  await expect(page.getByRole("textbox").first()).toHaveValue(content);
});

// A Git prompt that declares a form (docs/PROMPT-LIBRARY.md, "Form prompts"):
// picking it shows its fields, and Use prompt inserts the RENDERED template —
// not the YAML file — into the same composer a plain entry fills, with the
// optional line the user left blank dropped.
test("a form prompt from the library is filled in and inserted rendered into the composer", async ({ page }) => {
  await mockChatBoot(page);
  await page.route("**/api/orchestrator/prompts", (r: Route) =>
    r.fulfill({
      json: [
        {
          id: "git:follow-up.yaml",
          name: "Meeting follow-up",
          description: "Draft a follow-up from your notes",
          content: "name: Meeting follow-up\nfields: []\n# the raw YAML file\n",
          source: "git",
          visibility: "workspace",
          read_only: true,
          owned_by_caller: false,
          path: "prompts/follow-up.yaml",
          fields: [
            { key: "meeting", label: "Meeting", type: "text", required: true },
            { key: "tone", label: "Tone", type: "select", options: ["Neutral", "Formal"], default: "Neutral" },
            { key: "extra", label: "Anything else", type: "textarea", advanced: true },
          ],
          prompt_template: "Draft a follow-up.\nMeeting: {meeting}\nTone: {tone}\nAlso: {extra}",
        },
      ],
    }),
  );

  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });
  await page.getByRole("button", { name: "More options" }).click();
  await page.getByRole("menuitem", { name: "Open prompt library" }).click();
  await expect(page.getByRole("region", { name: "Meeting follow-up form" })).toBeVisible();

  const use = page.getByRole("button", { name: "Use prompt" });
  await expect(use).toBeDisabled();
  await page.getByRole("textbox", { name: /^Meeting/ }).fill("Quarterly planning");
  await page.getByRole("combobox", { name: /^Tone/ }).selectOption("Formal");
  await expect(use).toBeEnabled();
  await use.click();

  await expect(page.getByRole("dialog", { name: "Prompt library" })).toBeHidden();
  await expect(page.getByRole("textbox").first()).toHaveValue(
    "Draft a follow-up.\nMeeting: Quarterly planning\nTone: Formal",
  );
});

test("a sent turn streams text deltas and a final assistant message", async ({ page }) => {
  await mockChatBoot(page);
  await mockStreamingTurn(page);
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });

  const composer = page.getByRole("textbox").first();
  await composer.fill("Run the checks");
  await composer.press("Enter");

  // The user's message renders inside the conversation (scoped to avoid the
  // conversation-title button, which echoes the same text), then the streamed
  // assistant text (deltas concatenated) lands as the final message.
  const conversation = page.getByRole("region", { name: "Conversation" });
  await expect(conversation.getByText("Run the checks")).toBeVisible();
  await expect(conversation.getByText("All three tools reported back.")).toBeVisible({ timeout: 15_000 });
});

test("the streamed tool.call and tool.result render in the execution trail", async ({ page, context }) => {
  // The tool-call chips live behind the "Show details" toggle (showStats),
  // persisted in localStorage. Pre-seed it ON so the execution trail renders.
  await context.addInitScript(() => window.localStorage.setItem("chat-show-stats", "1"));
  await mockChatBoot(page);
  await mockStreamingTurn(page);
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });

  const composer = page.getByRole("textbox").first();
  await composer.fill("Run the checks");
  await composer.press("Enter");

  // Each tool.call surfaces as a chip labeled with the tool name.
  const conversation = page.getByRole("region", { name: "Conversation" });
  const bashChip = page.getByRole("button", { name: /bash/i }).first();
  await expect(bashChip).toBeVisible({ timeout: 15_000 });
  await expect(page.getByRole("button", { name: /view_file/i })).toBeVisible();

  // Wait for the turn to finish before opening a chip: the chips appear while
  // the recorded stream is still landing, and a chip opened mid-stream closes
  // again when the turn completes (about 1 run in 12 clicked in that window).
  await expect(conversation.getByText("All three tools reported back.")).toBeVisible({ timeout: 15_000 });

  // Expanding the first chip reveals its tool.result (the is_err=false branch).
  await bashChip.click();
  await expect(conversation.locator("pre", { hasText: "CONTRACT_TOOL_OK" }).first()).toBeVisible();
});

test("a stop during a step's first call marks the calls it kept from starting as not run", async ({ page, context }) => {
  // The "stopped-mid-step" recording: three calls in one step and a stop while
  // the first ran, so the other two came back with fleet's fixed "Not run"
  // result and the turn ended cancelled.
  await context.addInitScript(() => window.localStorage.setItem("chat-show-stats", "1"));
  await mockChatBoot(page);
  await page.route("**/api/chat", (r: Route) => fulfillRecordedTurn(r, "stopped-mid-step", "conv-1"));
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });

  const composer = page.getByRole("textbox").first();
  await composer.fill("Run the checks");
  await composer.press("Enter");

  const conversation = page.getByRole("region", { name: "Conversation" });
  await expect(conversation.getByText("Turn stopped.")).toBeVisible({ timeout: 15_000 });
  // The two calls that never started carry the tag; the one that ran does not.
  const notRun = conversation.getByTestId("tool-chip-not-run");
  await expect(notRun).toHaveCount(2);
  await expect(notRun.first()).toHaveText("· not run");
  await expect(conversation.getByRole("button", { name: /bash/ }).first()).not.toContainText("not run");
  await conversation.getByRole("button", { name: /write_file · not run/ }).click();
  await expect(
    conversation.getByText("Not run: the run ended before this call started, so it did nothing."),
  ).toBeVisible();
});

// A stopped turn must read the same after a reload as it did live. The live
// stream ends in turn.cancelled; what Postgres keeps of the turn is the call,
// its cancelled result and a turn_summary carrying `cancelled: true` — no
// assistant text. Replay once copied that flag onto the summary alone, so the
// reloaded turn said "The assistant finished without a written reply."
// instead of "Turn stopped.", claiming a stopped turn had completed.
test("a stopped turn still reads as stopped after a reload", async ({ page, context }) => {
  // The summary chip ("stopped · …") renders only with Show details on.
  await context.addInitScript(() => window.localStorage.setItem("chat-show-stats", "1"));
  await mockChatBoot(page);

  const conversation = {
    id: "conv-stop",
    title: "Sleep for a minute",
    persona: "default",
    model: "test-model",
    pinned: false,
    archived_at: null,
    updated_at: 1_700_000_000,
    created_at: 1_700_000_000,
    labels: [],
    folder: null,
  };
  const cancelledText = "python execution cancelled (context canceled); sandbox retired: run aborted";
  const summary = {
    cost_usd: 0.0012,
    prompt_tokens: 5100,
    completion_tokens: 40,
    duration_ms: 4200,
    model: "anthropic/claude-sonnet-4.6",
  };
  // The conversation exists server-side only once the prompt was sent, so the
  // first load lands on the empty composer and the reload restores it.
  let sent = false;
  await page.route("**/api/conversations", (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({ json: { conversations: sent ? [conversation] : [] } });
  });
  await page.route(/\/api\/conversations\/conv-stop(?:\?|$)/, (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation,
        history: [
          { id: 1, role: "user", type: "text", content: { text: "Use run_python to sleep for 60 seconds" } },
          {
            id: 2,
            role: "assistant",
            type: "tool_call",
            content: { id: "call-sleep", name: "run_python", input: JSON.stringify({ code: "import time; time.sleep(60)" }) },
          },
          {
            id: 3,
            role: "tool",
            type: "tool_result",
            content: { id: "call-sleep", name: "run_python", text: cancelledText, is_err: true },
          },
          { id: 4, role: "assistant", type: "turn_summary", content: { ...summary, cancelled: true } },
        ],
        pending_approvals: [],
        resolved_approvals: [],
        pending_memory_proposals: [],
        // Which row the tab's own send became, when it asks.
        sent: Object.fromEntries(
          new URL(r.request().url()).searchParams.getAll("sent").map((id) => [id, { state: "completed", message_id: 1 }]),
        ),
      },
    });
  });
  await page.route("**/api/chat", (r: Route) => {
    sent = true;
    return fulfillSse(r, [
      { event: "conversation", id: 1, data: { id: "conv-stop", title: conversation.title, persona: "default" } },
      {
        event: "tool.call",
        id: 2,
        data: { id: "call-sleep", name: "run_python", input: JSON.stringify({ code: "import time; time.sleep(60)" }) },
      },
      { event: "tool.result", id: 3, data: { id: "call-sleep", name: "run_python", text: cancelledText, is_err: true } },
      { event: "turn.cancelled", id: 4, data: { ...summary, reason: "context canceled" } },
    ]);
  });

  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });
  const composer = page.getByRole("textbox").first();
  await composer.fill("Use run_python to sleep for 60 seconds");
  await composer.press("Enter");

  const stopped = page.getByText("Turn stopped.");
  const emptyReply = page.getByText("The assistant finished without a written reply.");
  const stoppedChip = page.getByText(/^stopped · /);

  // Not a check of the live render: fulfillSse hands over the whole stream in
  // one chunk, so the stream's finalizer reads a transcript ref that has not
  // caught up yet, reconciles, and adopts the persisted copy at once. This
  // block is therefore already a replay check (on a build without the replay
  // fix it fails right here, before any reload).
  await expect(stopped).toBeVisible({ timeout: 15_000 });
  await expect(stoppedChip).toBeVisible();
  await expect(emptyReply).toHaveCount(0);

  // The reload proves a cold load from history tells the same story, and the
  // latest turn keeps its Retry.
  await page.reload();
  await expect(
    page.getByRole("region", { name: "Conversation" }).getByText("Use run_python to sleep for 60 seconds"),
  ).toBeVisible({ timeout: 15_000 });
  await expect(stopped).toBeVisible();
  await expect(stopped.getByRole("button", { name: "Retry" })).toBeVisible();
  await expect(stoppedChip).toBeVisible();
  await expect(emptyReply).toHaveCount(0);
});

// Retry re-runs the conversation's LAST turn wherever it is clicked: it
// truncates the newest turn server-side and re-sends the newest prompt. Under
// an older stopped turn that deletes a later reply and re-runs a later prompt,
// so only the latest turn offers it; an older one keeps its label alone.
test("only the latest turn offers Retry; an older stopped turn keeps its label", async ({ page }) => {
  const conversation = { id: "conv-mixed", title: "Stopped, then done, then stopped" };
  await mockChatBoot(page, { conversations: [conversation] });
  const stoppedTurn = (first: number, prompt: string): Array<Record<string, unknown>> => [
    { id: first, role: "user", type: "text", content: { text: prompt } },
    {
      id: first + 1,
      role: "assistant",
      type: "tool_call",
      content: { id: `call-${first}`, name: "run_python", input: "{}" },
    },
    {
      id: first + 2,
      role: "tool",
      type: "tool_result",
      content: { id: `call-${first}`, name: "run_python", text: "python execution cancelled", is_err: true },
    },
    { id: first + 3, role: "assistant", type: "turn_summary", content: { cost_usd: 0.001, cancelled: true } },
  ];
  await page.route(/\/api\/conversations\/conv-mixed(?:\?|$)/, (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { ...conversation, persona: "default", model: "test-model", pinned: false },
        history: [
          ...stoppedTurn(1, "first: sleep for a minute"),
          { id: 5, role: "user", type: "text", content: { text: "second: just say hi" } },
          { id: 6, role: "assistant", type: "text", content: { text: "Hi there." } },
          { id: 7, role: "assistant", type: "turn_summary", content: { cost_usd: 0.001 } },
          ...stoppedTurn(8, "third: sleep again"),
        ],
        pending_approvals: [],
        resolved_approvals: [],
        pending_memory_proposals: [],
      },
    });
  });

  await page.goto("/chat");
  await expect(page.getByText("Hi there.")).toBeVisible({ timeout: 15_000 });

  const stopped = page.getByText("Turn stopped.");
  await expect(stopped).toHaveCount(2);
  // The older stopped turn: the label, no button.
  await expect(stopped.first().getByRole("button", { name: "Retry" })).toHaveCount(0);
  // The latest turn is stopped too, and it still offers Retry.
  await expect(stopped.last().getByRole("button", { name: "Retry" })).toBeVisible();
  // One Retry in the whole transcript, and no empty-reply net.
  await expect(page.getByRole("button", { name: "Retry" })).toHaveCount(1);
  await expect(page.getByText("The assistant finished without a written reply.")).toHaveCount(0);
});

// Edit deletes the last turn (locally and with /truncate?mode=edit_last) and
// sends the edited text as a new one. While the chat's selected model is
// unavailable (here /api/model-check rejects it, as a Lockdown allow-list that
// no longer lists it does) the send is refused, so Edit must refuse before it
// deletes anything: otherwise the turn is gone from Postgres and nothing
// replaces it.
test("Edit while the selected model is unavailable keeps the turn and deletes nothing", async ({ page }) => {
  const conversation = { id: "conv-edit-gate", title: "Model blocked" };
  await mockChatBoot(page, { conversations: [conversation] });
  await page.route("**/api/model-check**", (r: Route) =>
    r.fulfill({
      json: { allowed: false, message: "This model is not allowed in this workspace.", models_url: "/settings" },
    }),
  );
  await page.route(/\/api\/conversations\/conv-edit-gate(?:\?|$)/, (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { ...conversation, persona: "default", model: "test-model", pinned: false },
        history: [
          { id: 1, role: "user", type: "text", content: { text: "Summarize the report" } },
          { id: 2, role: "assistant", type: "text", content: { text: "Here is the summary." } },
          { id: 3, role: "assistant", type: "turn_summary", content: { cost_usd: 0.001 } },
        ],
        pending_approvals: [],
        resolved_approvals: [],
        pending_memory_proposals: [],
      },
    });
  });
  const deletesAndSends: string[] = [];
  page.on("request", (req) => {
    const url = new URL(req.url());
    if (req.method() === "POST" && (url.pathname.endsWith("/truncate") || url.pathname === "/api/chat")) {
      deletesAndSends.push(`${url.pathname}${url.search}`);
    }
  });

  await page.goto("/chat");
  await expect(page.getByText("Here is the summary.")).toBeVisible({ timeout: 15_000 });
  await expect(page.getByText("This model is not allowed in this workspace.")).toBeVisible();

  await page.getByRole("button", { name: "Edit", exact: true }).click();
  // The edit box is the transcript's textarea, ahead of the composer's.
  const editBox = page.locator("textarea").first();
  await expect(editBox).toHaveValue("Summarize the report");
  await editBox.fill("Summarize the report in French");
  await editBox.press("Enter");

  // The send is refused where it is asked for: the editor stays open with the
  // edit in it behind a disabled Resend, as the composer keeps its text behind
  // a disabled Send. Closing it would throw the edit away (F-225).
  await expect(page.getByRole("button", { name: "Resend" })).toBeDisabled();
  await expect(editBox).toHaveValue("Summarize the report in French");
  await page.getByRole("button", { name: "Cancel" }).click();

  // Both messages stay on screen, and nothing was deleted or sent.
  await expect(page.getByText("Summarize the report", { exact: true })).toBeVisible();
  await expect(page.getByText("Here is the summary.")).toBeVisible();
  await page.waitForTimeout(500);
  expect(deletesAndSends).toEqual([]);
});

// Every retry re-sends the last user turn as the owner's own prompt. When
// that turn is fleet's (an automatic continue, a patrol run) or an
// administrator's message, the re-send would post fleet's wrapper text as the
// owner's words, delete the administrator's provenance and drop the limits
// the turn's kind carries (an admin message always asks before acting). So
// none of the retries is offered under its reply.
for (const [kind, text, notice] of [
  [
    "admin_message",
    "[Message from an administrator: robbie@ops]\nPublish the log.\n\n(Sent by a Fleet administrator of this workspace.)",
    "admin-message-notice",
  ],
  ["chat_patrol", "[Scheduled patrol: Pacing (run #3)]\ncheck pacing", "patrol-turn-notice"],
  ["approval_resume", "The approval card was settled. Continue.", "auto-continue-notice"],
] as const) {
  test(`a ${kind} turn offers no Retry or Regenerate under its reply`, async ({ page }) => {
    const conversation = { id: `conv-${kind}`, title: `Latest turn is ${kind}` };
    await mockChatBoot(page, { conversations: [conversation] });
    const truncates: string[] = [];
    await page.route(/\/api\/conversations\/[^/]+\/truncate/, (r: Route) => {
      truncates.push(r.request().url());
      return r.fulfill({ status: 204 });
    });
    const history = (last: Array<Record<string, unknown>>) => [
      { id: 1, role: "user", type: "text", content: { text: "Set up the pacing check" } },
      { id: 2, role: "assistant", type: "text", content: { text: "Set up." } },
      { id: 3, role: "assistant", type: "turn_summary", content: { cost_usd: 0.001 } },
      { id: 4, role: "user", type: "text", content: { text, kind, ...(kind === "admin_message" ? { admin_email: "robbie@ops" } : {}) } },
      ...last,
    ];
    let reply: Array<Record<string, unknown>> = [
      { id: 5, role: "assistant", type: "text", content: { text: "Published the log." } },
      { id: 6, role: "assistant", type: "turn_summary", content: { cost_usd: 0.001 } },
    ];
    let pending: Array<Record<string, unknown>> = [];
    await page.route(new RegExp(`/api/conversations/${conversation.id}(?:\\?|$)`), (r: Route) => {
      if (r.request().method() !== "GET") return r.fulfill({ json: {} });
      return r.fulfill({
        json: {
          conversation: { ...conversation, persona: "default", model: "test-model", pinned: false },
          history: history(reply),
          pending_approvals: pending,
          resolved_approvals: [],
          pending_memory_proposals: [],
        },
      });
    });

    // A finished reply: Copy, but no Regenerate or Retry with.
    await page.goto("/chat");
    await expect(page.getByText("Published the log.")).toBeVisible({ timeout: 15_000 });
    await expect(page.getByTestId(notice)).toBeVisible();
    await expect(page.locator(".reply-actions").last().getByRole("button", { name: "Copy" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Regenerate", exact: true })).toHaveCount(0);
    await expect(page.getByTestId("retry-with-advanced")).toHaveCount(0);

    // A stopped reply: the label, but no Retry.
    reply = [
      { id: 5, role: "assistant", type: "tool_call", content: { id: "call-5", name: "run_python", input: "{}" } },
      { id: 6, role: "tool", type: "tool_result", content: { id: "call-5", name: "run_python", text: "python execution cancelled", is_err: true } },
      { id: 7, role: "assistant", type: "turn_summary", content: { cost_usd: 0.001, cancelled: true } },
    ];
    await page.reload();
    await expect(page.getByText("Turn stopped.")).toBeVisible({ timeout: 15_000 });
    await expect(page.getByRole("button", { name: "Retry" })).toHaveCount(0);

    // A reply the model failed, with a switch card waiting: the banner keeps
    // its model picker and the card its Just switch, but neither retries.
    reply = [
      { id: 5, role: "assistant", type: "text", content: { text: "Working on it" } },
      {
        id: 6,
        role: "assistant",
        type: "turn_summary",
        content: { cost_usd: 0.001, failure: { reason: "fatal", message: "The model stopped responding.", failed_model: "test-model" } },
      },
    ];
    pending = [
      { approval_id: "ap-switch", tool: "suggest_advanced_model", summary: { reason: "This needs a stronger model." } },
    ];
    await page.reload();
    await expect(page.getByText("The model stopped responding.")).toBeVisible({ timeout: 15_000 });
    await expect(page.getByRole("button", { name: "Open model picker" })).toBeVisible();
    await expect(page.getByRole("button", { name: /Retry with/ })).toHaveCount(0);
    const card = page.locator('[data-approval-id="ap-switch"]');
    await expect(card.getByRole("button", { name: "Just switch" })).toBeVisible();
    await expect(card.getByRole("button", { name: /Switch & retry/ })).toHaveCount(0);
    expect(truncates).toEqual([]);
  });
}

// The owner may steer a message into a turn fleet started or an
// administrator sent. Re-sending that steer would replace the rest of the
// turn, its reply included, and leave the turn's prompt unanswered ahead of an
// ordinary owner turn without the limits its kind carries, so the steer
// offers no Edit and its reply no Regenerate.
for (const kind of ["admin_message", "chat_patrol", "approval_resume"] as const) {
  test(`a steer into a ${kind} turn offers no Edit or Regenerate`, async ({ page }) => {
    const conversation = { id: `conv-steer-${kind}`, title: `Steer into ${kind}` };
    await mockChatBoot(page, { conversations: [conversation] });
    const truncates: string[] = [];
    await page.route(/\/api\/conversations\/[^/]+\/truncate/, (r: Route) => {
      truncates.push(r.request().url());
      return r.fulfill({ status: 204 });
    });
    await page.route(new RegExp(`/api/conversations/${conversation.id}(?:\\?|$)`), (r: Route) => {
      if (r.request().method() !== "GET") return r.fulfill({ json: {} });
      return r.fulfill({
        json: {
          conversation: { ...conversation, persona: "default", model: "test-model", pinned: false },
          history: [
            { id: 1, role: "user", type: "text", content: { text: "Publish the log.", kind, ...(kind === "admin_message" ? { admin_email: "robbie@ops" } : {}) } },
            { id: 2, role: "user", type: "text", content: { text: "also attach the CSV", steered: true } },
            { id: 3, role: "assistant", type: "text", content: { text: "Published with the CSV." } },
            { id: 4, role: "assistant", type: "turn_summary", content: { cost_usd: 0.001 } },
          ],
          pending_approvals: [],
          resolved_approvals: [],
          pending_memory_proposals: [],
        },
      });
    });

    await page.goto("/chat");
    await expect(page.getByText("Published with the CSV.")).toBeVisible({ timeout: 15_000 });
    await expect(page.getByText("also attach the CSV")).toBeVisible();
    await expect(page.locator(".reply-actions").last().getByRole("button", { name: "Copy" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Regenerate", exact: true })).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Edit", exact: true })).toHaveCount(0);
    expect(truncates).toEqual([]);
  });
}

// In a Multiplayer chat the latest message may be a teammate's. Edit, Retry
// and Regenerate delete it and post its words again as the viewer's own turn,
// which would then run with the owner's connections and approval mode under
// the owner's name. So the owner is offered none of them under a teammate's
// message, and keeps them under their own (a Multiplayer chat stamps the
// owner's messages with their email too).
test("in a Multiplayer chat the owner cannot Edit or Retry a teammate's message", async ({ page }) => {
  const conversation = {
    id: "conv-multiplayer",
    title: "Budget review",
    user_email: "e2e@example.com",
    multiplayer: true,
  };
  await mockChatBoot(page, { conversations: [conversation] });
  const truncates: string[] = [];
  await page.route(/\/api\/conversations\/[^/]+\/truncate/, (r: Route) => {
    truncates.push(r.request().url());
    return r.fulfill({ status: 204 });
  });
  let sender = "bob@example.com";
  let reply: Array<Record<string, unknown>> = [
    { id: 5, role: "assistant", type: "text", content: { text: "Raised it." } },
    { id: 6, role: "assistant", type: "turn_summary", content: { cost_usd: 0.001 } },
  ];
  await page.route(new RegExp(`/api/conversations/${conversation.id}(?:\\?|$)`), (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { ...conversation, persona: "default", model: "test-model", pinned: false },
        history: [
          { id: 1, role: "user", type: "text", content: { text: "Pull the budget", sender_email: "e2e@example.com" } },
          { id: 2, role: "assistant", type: "text", content: { text: "Here it is." } },
          { id: 3, role: "assistant", type: "turn_summary", content: { cost_usd: 0.001 } },
          { id: 4, role: "user", type: "text", content: { text: "Raise the budget to $50k", sender_email: sender } },
          ...reply,
        ],
        pending_approvals: [],
        resolved_approvals: [],
        pending_memory_proposals: [],
      },
    });
  });

  // A finished reply to the teammate: Copy, but no Edit, Regenerate or Retry with.
  await page.goto("/chat");
  await expect(page.getByText("Raised it.")).toBeVisible({ timeout: 15_000 });
  await expect(page.getByTestId("user-message-sender").last()).toHaveText(sender);
  await expect(page.locator(".reply-actions").last().getByRole("button", { name: "Copy" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Edit", exact: true })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Regenerate", exact: true })).toHaveCount(0);
  await expect(page.getByTestId("retry-with-advanced")).toHaveCount(0);
  // The e shortcut (edit the last message) does not open it either.
  await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
  await page.keyboard.press("e");
  await expect(page.getByRole("button", { name: "Resend" })).toHaveCount(0);

  // A stopped reply to the teammate: the label, but no Retry.
  reply = [
    { id: 5, role: "assistant", type: "tool_call", content: { id: "call-5", name: "run_python", input: "{}" } },
    { id: 6, role: "tool", type: "tool_result", content: { id: "call-5", name: "run_python", text: "python execution cancelled", is_err: true } },
    { id: 7, role: "assistant", type: "turn_summary", content: { cost_usd: 0.001, cancelled: true } },
  ];
  await page.reload();
  await expect(page.getByText("Turn stopped.")).toBeVisible({ timeout: 15_000 });
  await expect(page.getByRole("button", { name: "Retry" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Edit", exact: true })).toHaveCount(0);
  expect(truncates).toEqual([]);

  // The owner's own latest message, stamped with their email in another
  // case: Edit and Retry are offered as in any chat.
  sender = "E2E@Example.com";
  await page.reload();
  await expect(page.getByText("Turn stopped.")).toBeVisible({ timeout: 15_000 });
  await expect(page.getByRole("button", { name: "Retry" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Edit", exact: true })).toBeVisible();
  await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
  await page.keyboard.press("e");
  await expect(page.getByRole("button", { name: "Resend" })).toBeVisible();
});

test("config-driven empty-state cards render from a stubbed /api/client-config", async ({ page }) => {
  // The protocol-pill empty-state cards render whenever the client config
  // supplies any (persona-AGNOSTIC — regression guard for #80, where the gate
  // was hardcoded to the legacy "victoria" persona and so never showed on a
  // stock install whose default persona is "assistant"). Their catalog is
  // config-driven via /api/client-config; stub a bespoke client catalog and
  // assert those cards (not the neutral defaults) render under the DEFAULT
  // persona.
  await mockChatBoot(page);
  await page.route("**/api/client-config", (r: Route) =>
    r.fulfill({
      json: {
        branding: { app_name: "Acme AI" },
        empty_state: {
          cards: [
            {
              id: "deal-report",
              type: "form",
              icon: "bar-chart",
              title: "Pull a deal report",
              desc: "Fetch yesterday's programmatic deal performance.",
              cta: "Pull report",
              promptTemplate: "Pull yesterday's deal report.",
            },
            {
              id: "draft-memo",
              type: "form",
              icon: "edit",
              title: "Draft a client memo",
              desc: "Summarize the week for a client.",
              cta: "Draft memo",
              promptTemplate: "Draft a weekly client memo.",
            },
          ],
        },
      },
    }),
  );

  await page.goto("/chat");
  await expect(page.getByRole("heading", { name: /what can i help with/i })).toBeVisible({
    timeout: 15_000,
  });

  // The config-driven cards render…
  await expect(page.getByRole("button", { name: /pull a deal report/i })).toBeVisible();
  await expect(page.getByRole("button", { name: /draft a client memo/i })).toBeVisible();
  // …and the neutral fallback pills (DEFAULT_PILLS) do NOT, proving the catalog
  // came from the stubbed config rather than the hardcoded default.
  await expect(page.getByRole("button", { name: /analyze a dataset/i })).toHaveCount(0);
});

// A follow-up the server refused before taking it (here a 429) is never
// stored, yet its failed turn still offers Retry and its bubble Edit. A
// re-send deletes a stored turn by naming its row
// (/truncate?mode=edit_last&row=<id>), and this prompt has none, so both
// re-send it and delete nothing: deleting "the latest user turn" by position
// erased the earlier, completed turn and its reply for good (F-110).
for (const action of ["Retry", "Edit"] as const) {
  test(`${action} on a refused follow-up re-sends it and deletes nothing`, async ({ page }) => {
    const conversation = { id: "conv-refused", title: "Report" };
    await mockChatBoot(page, { conversations: [conversation] });
    await page.route(/\/api\/conversations\/conv-refused(?:\?|$)/, (r: Route) => {
      if (r.request().method() !== "GET") return r.fulfill({ json: {} });
      return r.fulfill({
        json: {
          conversation: { ...conversation, persona: "default", model: "test-model", pinned: false },
          history: [
            { id: 1, role: "user", type: "text", content: { text: "Summarize the report" } },
            { id: 2, role: "assistant", type: "text", content: { text: "Here is the summary." } },
            { id: 3, role: "assistant", type: "turn_summary", content: { cost_usd: 0.001 } },
          ],
          pending_approvals: [],
          resolved_approvals: [],
          pending_memory_proposals: [],
        },
      });
    });
    await page.route(/\/api\/conversations\/conv-refused\/truncate/, (r: Route) => r.fulfill({ status: 204 }));
    await page.route("**/api/chat", (r: Route) =>
      r.fulfill({ status: 429, headers: { "Retry-After": "30" }, body: "rate limit exceeded" }),
    );
    const deletesAndSends: string[] = [];
    page.on("request", (req) => {
      const url = new URL(req.url());
      if (req.method() === "POST" && (url.pathname.endsWith("/truncate") || url.pathname === "/api/chat")) {
        deletesAndSends.push(`${url.pathname}${url.search}`);
      }
    });

    await page.goto("/chat");
    await expect(page.getByText("Here is the summary.")).toBeVisible({ timeout: 15_000 });
    const composer = page.getByRole("textbox").last();
    await composer.fill("Now in French");
    await composer.press("Enter");
    await expect(page.getByText(/rate limit/i).first()).toBeVisible({ timeout: 10_000 });
    await expect(page.getByRole("button", { name: "Retry", exact: true })).toBeVisible();

    if (action === "Retry") {
      await page.getByRole("button", { name: "Retry", exact: true }).click();
    } else {
      await page.getByRole("button", { name: "Edit", exact: true }).last().click();
      const editBox = page.locator("textarea").first();
      await expect(editBox).toHaveValue("Now in French");
      await editBox.fill("Now in German");
      await editBox.press("Enter");
    }

    // The re-send went out (and was refused again); nothing was truncated.
    await expect.poll(() => deletesAndSends.length).toBe(2);
    await page.waitForTimeout(500);
    expect(deletesAndSends).toEqual(["/api/chat", "/api/chat"]);
    await expect(page.getByText("Here is the summary.")).toBeVisible();
  });
}
