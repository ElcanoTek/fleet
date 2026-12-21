import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { fulfillSse, mockChatBoot } from "./_mocks";

// Mocked e2e for the approval-card cluster after the cards rework:
//
//   1. A non-email critical tool (a pages deploy) renders the GENERIC action
//      card — never the email chrome it used to fall through to.
//   2. RESOLVED approvals re-hydrate on conversation open: the notify-mode
//      "ran without asking" record (with its undo hint) and a timed-out card
//      survive a reload instead of vanishing with the SSE stream.
//   3. A timed-out card offers one-click "Ask again", which submits a user
//      turn asking the agent to re-stage.
//
// Every /api/* call is Playwright-intercepted; the conversation GET payload
// mirrors the server's pending_approvals / resolved_approvals contract.

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

// One conversation whose history holds the deploy's tool_call, so the reload
// path can anchor the resolved card to the message that staged it.
async function mockConversationWithApprovals(page: Page) {
  await mockChatBoot(page, {
    conversations: [{ id: "conv-cards", title: "Pages deploy thread" }],
  });
  await page.route(/\/api\/conversations\/conv-cards(?:\?|$)/, (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: {
          id: "conv-cards",
          title: "Pages deploy thread",
          persona: "default",
          model: "test-model",
          pinned: false,
        },
        history: [
          { id: 1, role: "user", type: "text", content: { text: "publish the q3 page and email me" } },
          { id: 2, role: "assistant", type: "text", content: { text: "Deploying the page now." } },
          {
            id: 3,
            role: "assistant",
            type: "tool_call",
            content: { id: "call-deploy-1", name: "mcp_pages_deploy_page", input: `{"slug":"q3-report"}` },
          },
          {
            id: 4,
            role: "tool",
            type: "tool_result",
            content: {
              id: "call-deploy-1",
              name: "mcp_pages_deploy_page",
              text: `{"version":{"id":"143"},"status":"approved"}`,
              is_err: false,
            },
          },
        ],
        pending_approvals: [],
        resolved_approvals: [
          {
            approval_id: "ap-record-1",
            tool: "mcp_pages_deploy_page",
            summary: {
              tool: "mcp_pages_deploy_page",
              args: [{ key: "slug", value: "q3-report" }],
            },
            status: "approved",
            is_err: false,
            result_text:
              "Ran without asking: this tool is declared notify-mode in the client bundle. Undo with mcp_pages_rollback_page(slug, version_id).",
            recorded: true,
            tool_call_id: "call-deploy-1",
          },
          {
            approval_id: "ap-timeout-1",
            tool: "mcp_sendgrid_send_email",
            summary: {
              tool: "mcp_sendgrid_send_email",
              to: "brad@example.com",
              subject: "Q3 page is live",
              content: "<p>done</p>",
              content_type: "text/html",
            },
            status: "rejected",
            result_text: "Approval timed out — auto-denied. The action was not taken.",
          },
        ],
        pending_memory_proposals: [],
      },
    });
  });
  await page.goto("/chat");
  const row = page.locator('[data-conversation-id="conv-cards"]');
  await row.waitFor({ timeout: 15_000 });
  await row.click();
}

test("resolved cards survive a reload: the notify record and its undo hint re-hydrate on the generic card", async ({
  page,
}) => {
  await mockConversationWithApprovals(page);

  const record = page.getByTestId("generic-action-card");
  await expect(record).toBeVisible();
  await expect(record).toContainText("Deploy page · ran without asking");
  await expect(record).toContainText("mcp_pages_rollback_page");
  // The deploy is anchored to the assistant message that staged it, and it
  // never wears the email chrome.
  await expect(record).not.toContainText(/email sent/i);
});

test("a timed-out email card re-hydrates and Ask again submits a re-stage turn", async ({ page }) => {
  await mockConversationWithApprovals(page);

  const timedOut = page.locator('[data-approval-id="ap-timeout-1"]');
  await expect(timedOut).toBeVisible();
  await expect(timedOut).toContainText("Send cancelled");
  await expect(timedOut).toContainText("Approval timed out");

  // Ask again fires a new user turn asking the agent to re-stage.
  const chat = page.waitForRequest(
    (req) => req.url().includes("/api/chat") && req.method() === "POST",
  );
  await timedOut.getByTestId("approval-ask-again").click();
  const req = await chat;
  expect(req.postData() ?? "").toContain("timed out");
});

// A bundle can require a decision per call for a critical tool
// (agent_policy.critical_tool_no_session_approval). The pending card arrives
// with no_session_approval: true on reload and offers no apply-all checkbox;
// a card for any other tool keeps it.
test("a per-call tool's pending card has no apply-all checkbox; other cards keep it", async ({ page }) => {
  await mockChatBoot(page, {
    conversations: [{ id: "conv-per-call", title: "Per-call thread" }],
  });
  await page.route(/\/api\/conversations\/conv-per-call(?:\?|$)/, (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { id: "conv-per-call", title: "Per-call thread", persona: "default", model: "test-model", pinned: false },
        history: [
          { id: 1, role: "user", type: "text", content: { text: "create the deal and publish the page" } },
          { id: 2, role: "assistant", type: "text", content: { text: "Both need your approval." } },
        ],
        pending_approvals: [
          {
            approval_id: "ap-per-call",
            tool: "mcp_deals_create_deal",
            summary: { tool: "mcp_deals_create_deal", args: [{ key: "deal_name", value: "Q4 Video" }] },
            no_session_approval: true,
          },
          {
            approval_id: "ap-batchable",
            tool: "mcp_pages_deploy_page",
            summary: { tool: "mcp_pages_deploy_page", args: [{ key: "slug", value: "q3-report" }] },
            no_session_approval: false,
          },
        ],
        resolved_approvals: [],
        pending_memory_proposals: [],
      },
    });
  });
  await page.goto("/chat");
  const row = page.locator('[data-conversation-id="conv-per-call"]');
  await row.waitFor({ timeout: 15_000 });
  await row.click();

  const perCall = page.locator('[data-approval-id="ap-per-call"]');
  await expect(perCall).toBeVisible();
  await expect(perCall.getByRole("button", { name: "Approve & run" })).toBeVisible();
  await expect(perCall.getByTestId("approval-apply-all")).toHaveCount(0);

  const batchable = page.locator('[data-approval-id="ap-batchable"]');
  await expect(batchable.getByTestId("approval-apply-all")).toBeVisible();
});

// A bundle-declared describer's readable card (docs/APPROVAL-CARD-DESCRIBERS.md)
// re-hydrates from the conversation GET on both the pending and the resolved
// card: plain-words title, the record with its id, link and flag, before →
// after, and the raw arguments collapsed under Details. The resolved one
// collapses to a one-line outcome.
test("a described card renders in plain words, pending and resolved", async ({ page }) => {
  const card = {
    title: "Update 1 deal",
    subtitle: "Raise the floor",
    items: [
      {
        label: "Q4 Video",
        id: "PM-123",
        link: "https://ssp.example.com/deals/123",
        link_label: "Open in PubMatic",
        changes: [{ label: "Floor", before: "$2.00", after: "$2.50" }],
        flags: [{ code: "deal_active", label: "Deal is Active" }],
      },
    ],
  };
  await mockChatBoot(page, {
    conversations: [{ id: "conv-readable", title: "Readable thread" }],
  });
  await page.route(/\/api\/conversations\/conv-readable(?:\?|$)/, (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { id: "conv-readable", title: "Readable thread", persona: "default", model: "test-model", pinned: false },
        history: [
          { id: 1, role: "user", type: "text", content: { text: "raise the floor on Q4 Video" } },
          { id: 2, role: "assistant", type: "text", content: { text: "Here is the change." } },
        ],
        pending_approvals: [
          {
            approval_id: "ap-readable",
            tool: "mcp_deals_update_deal",
            summary: { tool: "mcp_deals_update_deal", args: [{ key: "etag", value: 'W/"77"' }] },
            card,
          },
        ],
        resolved_approvals: [
          {
            approval_id: "ap-readable-done",
            tool: "mcp_deals_update_deal",
            summary: { tool: "mcp_deals_update_deal", args: [{ key: "etag", value: 'W/"76"' }] },
            status: "approved",
            is_err: false,
            result_text: '{"updated":1}',
            card: { ...card, title: "Update 1 deal (earlier)" },
          },
        ],
        pending_memory_proposals: [],
      },
    });
  });
  await page.goto("/chat");
  const row = page.locator('[data-conversation-id="conv-readable"]');
  await row.waitFor({ timeout: 15_000 });
  await row.click();

  const pending = page.locator('[data-approval-id="ap-readable"]');
  await expect(pending.getByTestId("approval-eyebrow")).toHaveText(/approval needed/i);
  await expect(pending.getByTestId("generic-action-title")).toHaveText("Update 1 deal");
  const item = pending.getByTestId("approval-card-item");
  await expect(item).toContainText("Q4 Video");
  await expect(item).toContainText("PM-123");
  await expect(item.getByRole("link", { name: /Open in PubMatic/ })).toHaveAttribute("href", "https://ssp.example.com/deals/123");
  await expect(item.getByTestId("approval-card-flag")).toHaveText("Deal is Active");
  await expect(pending.getByTestId("approval-card-change")).toContainText("$2.50");
  // The raw arguments are behind Details, collapsed; the toggle sits on the
  // action row with Approve and Cancel.
  const details = pending.getByTestId("approval-card-details");
  await expect(details.getByText('W/"77"')).toBeHidden();
  await pending.getByTestId("approval-card-details-toggle").click();
  await expect(details.getByText('W/"77"')).toBeVisible();
  await expect(pending.getByRole("button", { name: "Approve", exact: true })).toBeVisible();
  await expect(pending.getByRole("button", { name: "Cancel" })).toBeVisible();

  const done = page.locator('[data-approval-id="ap-readable-done"]');
  await expect(done.getByTestId("generic-action-title")).toHaveText("Applied · Update 1 deal (earlier)");
  await expect(done.getByTestId("approval-card-readable")).toHaveCount(0);
  await expect(done.getByTestId("approval-result")).toContainText('{"updated":1}');
});

// Grouped approvals (docs/GROUPED-APPROVALS.md): two pending cards one turn
// staged for tools in agent_policy.critical_tool_group_approval share a
// group_id and render as ONE card. Unchecking a row and pressing Approve all
// sends one group decision (approve the checked, decline the unchecked); the
// answers settle each call on its own card. "One at a time" falls back to the
// individual cards.
async function mockGroupedConversation(page: Page, conv: string) {
  await mockChatBoot(page, {
    conversations: [{ id: conv, title: "Plan thread" }],
  });
  await page.route(new RegExp(`/api/conversations/${conv}(?:\\?|$)`), (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { id: conv, title: "Plan thread", persona: "default", model: "test-model", pinned: false },
        history: [
          { id: 1, role: "user", type: "text", content: { text: "book the plan" } },
          { id: 2, role: "assistant", type: "text", content: { text: "Two systems need your approval." } },
        ],
        pending_approvals: [
          {
            approval_id: "ap-grp-pm",
            tool: "mcp_pubmatic_execute_plan",
            summary: { tool: "mcp_pubmatic_execute_plan", args: [{ key: "plan_id", value: "p1" }] },
            group_id: "grp-1",
            mcp_server: "pubmatic",
            mcp_account: "client_a",
            card: { title: "Create 12 deals on PubMatic", items: [{ label: "Q4 Video", id: "PM-1" }] },
          },
          {
            approval_id: "ap-grp-mg",
            tool: "mcp_magnite_execute_plan",
            summary: { tool: "mcp_magnite_execute_plan", args: [{ key: "plan_id", value: "p1" }] },
            group_id: "grp-1",
          },
        ],
        resolved_approvals: [],
        pending_memory_proposals: [],
      },
    });
  });
  await page.goto("/chat");
  const row = page.locator(`[data-conversation-id="${conv}"]`);
  await row.waitFor({ timeout: 15_000 });
  await row.click();
}

test("a turn's grouped cards render as one card and Approve all sends one decision", async ({ page }) => {
  await mockGroupedConversation(page, "conv-group");
  let posted: unknown = null;
  await page.route("**/api/conversations/conv-group/approval-groups/grp-1", (r: Route) => {
    posted = r.request().postDataJSON();
    return r.fulfill({
      json: {
        group_id: "grp-1",
        results: [
          { approval_id: "ap-grp-pm", decision: "approve", status_code: 200, result: { status: "approved", is_err: false, result_text: "12 deals created" } },
          { approval_id: "ap-grp-mg", decision: "decline", status_code: 200, result: { status: "rejected" } },
        ],
      },
    });
  });

  const group = page.getByTestId("approval-group-card");
  await expect(group).toBeVisible();
  await expect(group.getByTestId("approval-group-title")).toHaveText("2 actions to approve");
  await expect(group.getByTestId("approval-group-row")).toHaveCount(2);
  await expect(group).toContainText("Create 12 deals on PubMatic");
  await expect(group).toContainText("Runs as client_a on PubMatic");
  // The individual cards are not rendered beside the group.
  await expect(page.getByTestId("generic-action-card")).toHaveCount(0);

  await group.getByTestId("approval-group-check").nth(1).uncheck();
  await group.getByRole("button", { name: "Approve all (1)" }).click();

  // Each call now shows its own outcome card.
  await expect(page.locator('[data-approval-id="ap-grp-pm"]').getByTestId("generic-action-title")).toHaveText(
    "Applied · Create 12 deals on PubMatic",
  );
  await expect(page.locator('[data-approval-id="ap-grp-mg"]').getByTestId("generic-action-title")).toHaveText(
    "Execute plan · cancelled",
  );
  await expect(page.getByTestId("approval-group-card")).toHaveCount(0);
  expect(posted).toEqual({ approve: ["ap-grp-pm"], decline: ["ap-grp-mg"] });
});

test("One at a time falls back to the individual approval cards", async ({ page }) => {
  await mockGroupedConversation(page, "conv-group-split");
  const group = page.getByTestId("approval-group-card");
  await expect(group).toBeVisible();
  await group.getByRole("button", { name: "One at a time" }).click();
  await expect(page.getByTestId("approval-group-card")).toHaveCount(0);
  await expect(page.locator('[data-approval-id="ap-grp-pm"]').getByRole("button", { name: "Approve", exact: true })).toBeVisible();
  await expect(page.locator('[data-approval-id="ap-grp-mg"]').getByRole("button", { name: "Approve & run" })).toBeVisible();
});

// Approval progress (docs/APPROVAL-PROGRESS.md): a running approved call of a
// tool in agent_policy.critical_tool_progress re-hydrates with its latest
// progress ("12 of 24 · message" and a bar), and the card polls the one-card
// GET until the call ends, then settles on its outcome by itself.
test("a running card shows its progress and settles on its own when the call ends", async ({ page }) => {
  await mockChatBoot(page, {
    conversations: [{ id: "conv-progress", title: "Plan run" }],
  });
  await page.route(/\/api\/conversations\/conv-progress(?:\?|$)/, (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { id: "conv-progress", title: "Plan run", persona: "default", model: "test-model", pinned: false },
        history: [
          { id: 1, role: "user", type: "text", content: { text: "book the plan" } },
          { id: 2, role: "assistant", type: "text", content: { text: "Booking." } },
        ],
        pending_approvals: [],
        resolved_approvals: [
          {
            approval_id: "ap-run",
            tool: "mcp_pubmatic_execute_plan",
            summary: { tool: "mcp_pubmatic_execute_plan", args: [{ key: "plan_id", value: "p1" }] },
            status: "approved",
            executing: true,
            result_text: "Approved — executing…",
            progress_updates: true,
            progress: { progress: 12, total: 24, message: "creating deal 12", updated_at: 1 },
            card: { title: "Create 24 deals on PubMatic", items: [] },
          },
        ],
        pending_memory_proposals: [],
      },
    });
  });
  let polls = 0;
  await page.route("**/api/conversations/conv-progress/approvals/ap-run", (r: Route) => {
    polls += 1;
    return r.fulfill({
      json: {
        pending_approvals: [],
        resolved_approvals: [{ approval_id: "ap-run", tool: "mcp_pubmatic_execute_plan", status: "approved", is_err: false, result_text: "24 deals created" }],
      },
    });
  });
  await page.goto("/chat");
  const row = page.locator('[data-conversation-id="conv-progress"]');
  await row.waitFor({ timeout: 15_000 });
  await row.click();

  const card = page.locator('[data-approval-id="ap-run"]');
  await expect(card.getByTestId("generic-action-title")).toHaveText("Running · Create 24 deals on PubMatic");
  await expect(card.getByTestId("approval-progress-text")).toHaveText("12 of 24 · creating deal 12");
  await expect(card.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "50");

  // The poll finds the call finished: the card settles without Check result.
  await expect(card.getByTestId("generic-action-title")).toHaveText("Applied · Create 24 deals on PubMatic", { timeout: 10_000 });
  await expect(card.getByTestId("approval-result")).toContainText("24 deals created");
  expect(polls).toBeGreaterThan(0);
});

// A critical call fleet staged for approval resolves its tool call with the
// gate's is_err APPROVAL_REQUIRED placeholder. Its chip used to render red, as
// if the call had failed, right above the card asking for approval; it now
// renders neutral and says "sent for approval". A real tool error stays red.
test("a call staged for approval shows a neutral chip, a failed call stays red", async ({ page, context }) => {
  await context.addInitScript(() => window.localStorage.setItem("chat-show-stats", "1"));
  const staged =
    "APPROVAL_REQUIRED: mcp_deals_execute_plan is a critical action and has been staged for explicit user approval (approval_id=ap-staged-1). Do NOT retry.";
  await mockChatBoot(page, { conversations: [{ id: "conv-chips", title: "Staged chips" }] });
  await page.route(/\/api\/conversations\/conv-chips(?:\?|$)/, (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { id: "conv-chips", title: "Staged chips", persona: "default", model: "test-model", pinned: false },
        history: [
          { id: 1, role: "user", type: "text", content: { text: "book it" } },
          { id: 2, role: "assistant", type: "tool_call", content: { id: "call-x", name: "mcp_deals_execute_plan", input: "{}" } },
          { id: 3, role: "tool", type: "tool_result", content: { id: "call-x", name: "mcp_deals_execute_plan", text: staged, is_err: true } },
          { id: 4, role: "assistant", type: "tool_call", content: { id: "call-y", name: "mcp_deals_list_deals", input: "{}" } },
          { id: 5, role: "tool", type: "tool_result", content: { id: "call-y", name: "mcp_deals_list_deals", text: "upstream 503", is_err: true } },
          { id: 6, role: "assistant", type: "text", content: { text: "Waiting for your approval." } },
        ],
        pending_approvals: [
          {
            approval_id: "ap-staged-1",
            tool: "mcp_deals_execute_plan",
            summary: { tool: "mcp_deals_execute_plan", args: [{ key: "plan_id", value: "dp_1" }] },
            tool_call_id: "call-x",
          },
        ],
        resolved_approvals: [],
        pending_memory_proposals: [],
      },
    });
  });
  await page.goto("/chat");
  const row = page.locator('[data-conversation-id="conv-chips"]');
  await row.waitFor({ timeout: 15_000 });
  await row.click();

  const stagedChip = page.getByRole("button", { name: /deals_execute_plan/ }).first();
  await expect(stagedChip).toBeVisible();
  await expect(stagedChip).toContainText("sent for approval");
  await expect(stagedChip).not.toHaveAttribute("style", /--color-danger/);
  const failedChip = page.getByRole("button", { name: /deals_list_deals/ }).first();
  await expect(failedChip).toHaveAttribute("style", /--color-danger/);
  await expect(failedChip).not.toContainText("approval");
});

// A tool in critical_tool_result_cards (docs/APPROVAL-RESULT-CARDS.md): the
// settled card reads the outcome card its own result carried. One created
// deal reads "Created … · verified" with both ids, its status and its link;
// a plan with a failure names it plainly and offers Retry failed (N), which
// sends a user turn naming the failed key (a new approval follows). A
// settled card of a tool without a result card renders as before.
test("a settled card reads its result card, and Retry failed sends a user turn", async ({ page }) => {
  const pendingCard = {
    title: "Create 1 Index Exchange deal for Elcano",
    items: [{ label: "Elcano_ChatTest_IX_BidSwitch_Display_US", settings: [{ label: "Floor", value: "$1.00" }] }],
  };
  await mockChatBoot(page, { conversations: [{ id: "conv-result", title: "Result thread" }] });
  await page.route(/\/api\/conversations\/conv-result(?:\?|$)/, (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { id: "conv-result", title: "Result thread", persona: "default", model: "test-model", pinned: false },
        history: [
          { id: 1, role: "user", type: "text", content: { text: "book the deals" } },
          { id: 2, role: "assistant", type: "text", content: { text: "Booked." } },
        ],
        pending_approvals: [],
        resolved_approvals: [
          {
            approval_id: "ap-created",
            tool: "mcp_indexexchange_mcp_ix_execute_plan",
            summary: { tool: "mcp_indexexchange_mcp_ix_execute_plan", args: [{ key: "plan_id", value: "dp_1" }] },
            status: "approved",
            is_err: false,
            result_text: '{"success": true, "results": [{"deal_id": "Elcano_ChatTest_IX_BidSwitch_Display_US"}]}',
            card: pendingCard,
            result_card: {
              outcome: "done",
              title: "Created 1 Index Exchange deal · verified",
              items: [
                {
                  key: "Elcano_ChatTest_IX_BidSwitch_Display_US",
                  label: "Elcano_ChatTest_IX_BidSwitch_Display_US",
                  id: "IX151710246087067804",
                  internal_id: "666624",
                  link: "https://app.example.com/deals/666624",
                  link_label: "Open in Index Exchange",
                  status: "done",
                },
              ],
            },
          },
          {
            approval_id: "ap-plan",
            tool: "mcp_pubmatic_execute_plan",
            summary: { tool: "mcp_pubmatic_execute_plan", args: [{ key: "plan_id", value: "dp_2" }] },
            status: "approved",
            is_err: false,
            result_text: '{"success": false}',
            result_card: {
              outcome: "partial",
              title: "1 of 2 PubMatic deals created · 1 failed",
              items: [
                { key: "Deal A", label: "Deal A", id: "PM-1", status: "done" },
                { key: "Deal B", label: "Deal B", status: "failed", note: "PubMatic refused the floor. Nothing was created." },
              ],
              retry: { keys: ["Deal B"] },
            },
          },
          {
            approval_id: "ap-record",
            tool: "mcp_deal_sheet_next_campaign_id",
            summary: { tool: "mcp_deal_sheet_next_campaign_id", args: [{ key: "idempotency_key", value: "booking:936155c7" }] },
            status: "approved",
            is_err: false,
            recorded: true,
            result_text: "Ran without asking: this tool is declared notify-mode in the client bundle. Nothing to undo.",
            result_card: { outcome: "done", title: "Campaign ID ELC07375 allocated", items: [] },
          },
          {
            approval_id: "ap-plain",
            tool: "mcp_deals_update_deal",
            summary: { tool: "mcp_deals_update_deal", args: [] },
            status: "approved",
            is_err: false,
            result_text: '{"updated":1}',
            card: { title: "Update 1 deal", items: [] },
          },
          {
            approval_id: "ap-record-not-run",
            tool: "mcp_pages_deploy_page",
            summary: { tool: "mcp_pages_deploy_page", args: [] },
            status: "approved",
            is_err: true,
            not_run: true,
            recorded: true,
            result_text: "Approved without asking. Not run: the run ended before this call started, so it did nothing.",
          },
          {
            approval_id: "ap-record-unknown",
            tool: "mcp_pages_deploy_page",
            summary: { tool: "mcp_pages_deploy_page", args: [] },
            status: "approved",
            execution_unknown: true,
            recorded: true,
            result_text: "Ran without asking, outcome unknown: this chat is in Autonomous mode.",
          },
          {
            approval_id: "ap-record-unwritten",
            tool: "mcp_pages_deploy_page",
            summary: { tool: "mcp_pages_deploy_page", args: [] },
            status: "rejected",
            recorded: true,
            result_text: "Not run without asking: its record could not be written.",
          },
        ],
        pending_memory_proposals: [],
      },
    });
  });
  await page.goto("/chat");
  const row = page.locator('[data-conversation-id="conv-result"]');
  await row.waitFor({ timeout: 15_000 });
  await row.click();

  const createdCard = page.locator('[data-approval-id="ap-created"]');
  await expect(createdCard.getByTestId("generic-action-title")).toHaveText("Created 1 Index Exchange deal · verified");
  await expect(createdCard.getByTestId("approval-result-approved")).toHaveText("Approved: Create 1 Index Exchange deal for Elcano");
  await expect(createdCard.getByTestId("approval-result-id")).toHaveText("IX151710246087067804");
  await expect(createdCard.getByTestId("approval-result-internal-id")).toContainText("666624");
  await expect(createdCard.getByTestId("approval-result-status")).toHaveText(/Done/);
  await expect(createdCard.getByRole("link", { name: /Open in Index Exchange/ })).toHaveAttribute("href", "https://app.example.com/deals/666624");
  // The raw JSON is collapsed under Details.
  await expect(createdCard.getByTestId("approval-result")).toBeHidden();
  await createdCard.getByTestId("approval-card-details-toggle").click();
  await expect(createdCard.getByTestId("approval-result")).toContainText('"success": true');

  const plan = page.locator('[data-approval-id="ap-plan"]');
  await expect(plan.getByTestId("approval-result-note")).toHaveText("Not applied: PubMatic refused the floor. Nothing was created.");
  const chat = page.waitForRequest((req) => req.url().includes("/api/chat") && req.method() === "POST");
  await plan.getByTestId("approval-retry-failed").click();
  const req = await chat;
  expect(req.postData() ?? "").toContain("Retry the 1 failed item");
  expect(req.postData() ?? "").toContain("approval_id=ap-plan");

  // A notify record says what it did, and keeps the raw key under Details.
  const record = page.locator('[data-approval-id="ap-record"]');
  await expect(record.getByTestId("generic-action-title")).toHaveText("Campaign ID ELC07375 allocated · ran without asking");
  await expect(record.getByText("booking:936155c7")).toBeHidden();

  // No result card: today's settled card, unchanged.
  const plain = page.locator('[data-approval-id="ap-plain"]');
  await expect(plain.getByTestId("generic-action-title")).toHaveText("Applied · Update 1 deal");
  await expect(plain.getByTestId("approval-result-card")).toHaveCount(0);
  await expect(plain.getByTestId("approval-result")).toContainText('{"updated":1}');

  // A record whose call its turn's end refused before it ran stays a record
  // (notebook, muted) and says it was not run, not that it ran or failed.
  const notRun = page.locator('[data-approval-id="ap-record-not-run"]');
  await expect(notRun.getByTestId("generic-action-title")).toHaveText("Deploy page · not run");
  await expect(notRun.getByText("📓")).toBeVisible();

  // A record whose call ran with an outcome that leaves open whether it took
  // effect says so: neither completed nor failed.
  const unknown = page.locator('[data-approval-id="ap-record-unknown"]');
  await expect(unknown.getByTestId("generic-action-title")).toHaveText("Deploy page · ran without asking, outcome unknown");
  await expect(unknown.getByText("📓")).toBeVisible();

  // A record row declined because its record could not be written was not
  // run; no one declined it.
  const unwritten = page.locator('[data-approval-id="ap-record-unwritten"]');
  await expect(unwritten.getByTestId("generic-action-title")).toHaveText("Deploy page · not run");
  await expect(unwritten.getByText("📓")).toBeVisible();
});

// Every card reads a record the generic card's way (approvalRecord.ts), not
// only the generic card: after a reload, an Autonomous email to its owner
// that was sent, one still sending, one whose send failed and one its turn's
// end kept from running, an optional connector turned on without asking, and
// a deploy still running, each show the record's notebook and say what became
// of the call (or that it is still running), never a person's decision or a
// plain ✓. A chat_patrol card is never recorded today (it always asks), but
// reads a record that was not run the same way.
test("a specialized card reloads a record as a record: sent, sending, failed, not sent, ran without asking, running, not run", async ({ page }) => {
  await mockChatBoot(page, { conversations: [{ id: "conv-records", title: "Records thread" }] });
  await page.route(/\/api\/conversations\/conv-records(?:\?|$)/, (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { id: "conv-records", title: "Records thread", persona: "default", model: "test-model", pinned: false },
        history: [
          { id: 1, role: "user", type: "text", content: { text: "email me the numbers and read my mail" } },
          { id: 2, role: "assistant", type: "text", content: { text: "On it." } },
        ],
        pending_approvals: [],
        resolved_approvals: [
          {
            approval_id: "ap-email-ran",
            tool: "send_email",
            summary: { tool: "send_email", to: ["owner@example.com"], subject: "Q2 numbers" },
            status: "approved",
            is_err: false,
            recorded: true,
            result_text: "Ran without asking: this chat is in Autonomous mode. Email sent to owner@example.com.",
          },
          {
            approval_id: "ap-email-running",
            tool: "send_email",
            summary: { tool: "send_email", to: ["owner@example.com"], subject: "Q4 numbers" },
            status: "approved",
            record_running: true,
            recorded: true,
            result_text: "Running without asking: this chat is in Autonomous mode.",
          },
          {
            approval_id: "ap-deploy-running",
            tool: "mcp_pages_deploy_page",
            summary: { tool: "mcp_pages_deploy_page", args: [{ key: "slug", value: "q4" }] },
            status: "approved",
            record_running: true,
            recorded: true,
            result_text: "Running without asking: this tool is declared notify-mode in the client bundle.",
          },
          {
            approval_id: "ap-email-failed",
            tool: "send_email",
            summary: { tool: "send_email", to: ["owner@example.com"], subject: "Q3 draft" },
            status: "approved",
            is_err: true,
            recorded: true,
            result_text: "Ran without asking: this chat is in Autonomous mode. Error: the mail service refused the message.",
          },
          {
            approval_id: "ap-email-not-run",
            tool: "send_email",
            summary: { tool: "send_email", to: ["owner@example.com"], subject: "Q3 numbers" },
            status: "approved",
            is_err: true,
            not_run: true,
            recorded: true,
            result_text: "Approved without asking. Not run: the run ended before this call started, so it did nothing.",
          },
          {
            approval_id: "ap-connectors-ran",
            tool: "enable_mcp_connectors",
            summary: { connectors: ["gmail", "slack"], labels: ["Gmail", "Slack"], reason: "to read your mail" },
            status: "approved",
            is_err: false,
            recorded: true,
            result_text: "Ran without asking: this chat is in Autonomous mode. Enabled optional MCP connectors gmail, slack.",
          },
          {
            approval_id: "ap-patrol-not-run",
            tool: "chat_patrol",
            summary: {
              tool: "chat_patrol",
              args: [{ key: "cron", value: "0 9 * * *" }],
              patrol: { action: "create", kind: "patrol", title: "Morning pacing", cron: "0 9 * * *", timezone: "UTC", prompt: "Check pacing." },
            },
            status: "approved",
            is_err: true,
            not_run: true,
            recorded: true,
            result_text: "Approved without asking. Not run: the run ended before this call started, so it did nothing.",
          },
        ],
        pending_memory_proposals: [],
      },
    });
  });
  await page.goto("/chat");
  const row = page.locator('[data-conversation-id="conv-records"]');
  await row.waitFor({ timeout: 15_000 });
  await row.click();

  const sent = page.locator('[data-approval-id="ap-email-ran"]');
  await expect(sent).toHaveAttribute("data-record-outcome", "ran");
  await expect(sent.getByText("Email sent without asking", { exact: true })).toBeVisible();
  await expect(sent.getByText("📓")).toBeVisible();
  await expect(sent).not.toContainText("✓");

  // A record whose call has not returned says so: no ✓, no "sent", muted.
  const sending = page.locator('[data-approval-id="ap-email-running"]');
  await expect(sending).toHaveAttribute("data-record-outcome", "running");
  await expect(sending.getByText("Sending without asking…", { exact: true })).toBeVisible();
  await expect(sending.getByText("📓")).toBeVisible();
  await expect(sending).not.toContainText("✓");
  await expect(sending).not.toContainText("Email sent");
  await expect(sending).not.toHaveAttribute("style", /--color-danger-border/);
  const deploying = page.locator('[data-approval-id="ap-deploy-running"]');
  await expect(deploying).toHaveAttribute("data-record-outcome", "running");
  await expect(deploying.getByTestId("generic-action-title")).toHaveText("Deploy page · running without asking");
  await expect(deploying).not.toContainText("✓");

  // A send that failed is still a record, with the danger border so the
  // failure is seen.
  const failed = page.locator('[data-approval-id="ap-email-failed"]');
  await expect(failed).toHaveAttribute("data-record-outcome", "failed");
  await expect(failed.getByText("Send failed", { exact: true })).toBeVisible();
  await expect(failed.getByText("📓")).toBeVisible();
  await expect(failed).toHaveAttribute("style", /--color-danger-border/);

  const email = page.locator('[data-approval-id="ap-email-not-run"]');
  await expect(email).toHaveAttribute("data-record-outcome", "not_run");
  await expect(email.getByText("Not sent", { exact: true })).toBeVisible();
  await expect(email.getByText("📓")).toBeVisible();
  await expect(email).not.toHaveAttribute("style", /--color-danger-border/);

  const ran = page.locator('[data-approval-id="ap-connectors-ran"]');
  await expect(ran).toHaveAttribute("data-record-outcome", "ran");
  await expect(ran.getByText("Enable MCP connectors · ran without asking")).toBeVisible();
  await expect(ran.getByText("📓")).toBeVisible();
  await expect(ran).not.toContainText("✓");

  const patrol = page.locator('[data-approval-id="ap-patrol-not-run"]');
  await expect(patrol).toHaveAttribute("data-record-outcome", "not_run");
  await expect(patrol.getByTestId("generic-action-title")).toHaveText("The patrol “Morning pacing” · not run");
  await expect(patrol.getByText("📓")).toBeVisible();
});

// Approval narrowing (docs/APPROVAL-NARROWING.md): a pending readable card of
// a tool in agent_policy.critical_tool_narrowable_args has a checkbox on every
// row that names a staged value. Unticking one shows it Left out, the button
// reads "Approve 2 of 3", and one click posts the ticked values; the settled
// card says what was approved and keeps the left-out row marked.
test("a narrowable card leaves an unticked deal out and approves the rest in one click", async ({ page }) => {
  const conv = "conv-narrow";
  await mockChatBoot(page, { conversations: [{ id: conv, title: "Floor change" }] });
  await page.route(new RegExp(`/api/conversations/${conv}(?:\\?|$)`), (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { id: conv, title: "Floor change", persona: "default", model: "test-model", pinned: false },
        history: [
          { id: 1, role: "user", type: "text", content: { text: "raise the floors" } },
          { id: 2, role: "assistant", type: "text", content: { text: "Here's the plan." } },
        ],
        pending_approvals: [
          {
            approval_id: "ap-narrow",
            tool: "mcp_ix_execute_plan",
            summary: { tool: "mcp_ix_execute_plan", args: [{ key: "deal_ids", value: '["k1","k2","k3"]' }] },
            no_session_approval: true,
            expires_at: Math.floor(Date.now() / 1000) + 3600,
            narrowable: { arg: "deal_ids", values: ["k1", "k2", "k3"] },
            card: {
              title: "Update floor on 3 Index Exchange deals",
              subtitle: "Floor $0.10 → $5.00 · uncheck any deal to leave it out",
              items: [
                { key: "k1", label: "Deal one", id: "IX1", changes: [{ label: "Floor", before: "$0.10", after: "$5.00" }] },
                { key: "k2", label: "Deal two", id: "IX2", changes: [{ label: "Floor", before: "$0.10", after: "$5.00" }] },
                { key: "k3", label: "Deal three", id: "IX3", changes: [{ label: "Floor", before: "$0.10", after: "$5.00" }] },
              ],
            },
          },
        ],
        resolved_approvals: [],
        pending_memory_proposals: [],
      },
    });
  });
  let posted: unknown = null;
  await page.route(`**/api/conversations/${conv}/approvals/ap-narrow`, (r: Route) => {
    posted = r.request().postDataJSON();
    return r.fulfill({
      json: {
        status: "approved",
        is_err: false,
        result_text: '{"success":true}',
        narrowed: { arg: "deal_ids", staged: ["k1", "k2", "k3"], approved: ["k1", "k3"] },
      },
    });
  });
  await page.goto("/chat");
  const row = page.locator(`[data-conversation-id="${conv}"]`);
  await row.waitFor({ timeout: 15_000 });
  await row.click();

  const pending = page.locator('[data-approval-id="ap-narrow"]');
  await expect(pending.getByTestId("approval-narrow-count")).toHaveText("3 of 3 selected");
  await pending.getByRole("checkbox", { name: "Include Deal two (IX2)" }).uncheck();
  await expect(pending.getByTestId("approval-card-left-out")).toHaveText("Left out");
  await expect(pending.getByTestId("approval-narrow-count")).toHaveText("2 of 3 selected");
  await pending.getByRole("button", { name: "Approve 2 of 3" }).click();

  await expect(pending.getByTestId("approval-narrowed-summary")).toHaveText("Approved 2 of 3 · 1 left out");
  expect(posted).toEqual({ approved: true, scope: "once", approved_values: ["k1", "k3"], narrowed_arg: "deal_ids" });
});

// Stopping a running call (docs/APPROVAL-STOP.md): a running card of a tool in
// agent_policy.critical_tool_stop shows Stop; pressing it posts to the stop
// route and the card reads Stop requested; the poll then finds the call settled as
// stopped, and its result card offers "Run the remaining N".
test("a running card stops after its current item and offers to run the rest", async ({ page }) => {
  const conv = "conv-stop";
  await mockChatBoot(page, { conversations: [{ id: conv, title: "Plan run" }] });
  await page.route(new RegExp(`/api/conversations/${conv}(?:\\?|$)`), (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { id: conv, title: "Plan run", persona: "default", model: "test-model", pinned: false },
        history: [
          { id: 1, role: "user", type: "text", content: { text: "raise the floors" } },
          { id: 2, role: "assistant", type: "text", content: { text: "Updating." } },
        ],
        pending_approvals: [],
        resolved_approvals: [
          {
            approval_id: "ap-stop",
            tool: "mcp_ix_execute_plan",
            summary: { tool: "mcp_ix_execute_plan", args: [{ key: "deal_ids", value: '["k1","k2","k3"]' }] },
            status: "approved",
            executing: true,
            stoppable: true,
            result_text: "Approved — executing…",
            card: { title: "Update floor on 3 Index Exchange deals", items: [] },
          },
        ],
        pending_memory_proposals: [],
      },
    });
  });
  let stopped = false;
  await page.route(`**/api/conversations/${conv}/approvals/ap-stop/stop`, (r: Route) => {
    stopped = true;
    return r.fulfill({ json: { status: "approved", executing: true, stopping: true, stoppable: true, result_text: "Approved — executing…" } });
  });
  await page.route(`**/api/conversations/${conv}/approvals/ap-stop`, (r: Route) =>
    r.fulfill({
      json: {
        pending_approvals: [],
        resolved_approvals: [
          stopped
            ? {
                approval_id: "ap-stop",
                tool: "mcp_ix_execute_plan",
                status: "approved",
                is_err: false,
                stoppable: true,
                stopped: true,
                result_text: '{"stopped_reason":"stopped_by_user"}',
                result_card: {
                  outcome: "partial",
                  title: "Stopped after 1 of 3 · 1 updated",
                  items: [
                    { key: "k1", label: "Deal one", status: "done" },
                    { key: "k2", label: "Deal two", status: "not_run" },
                    { key: "k3", label: "Deal three", status: "not_run" },
                  ],
                  retry: { keys: ["k2", "k3"] },
                },
              }
            : { approval_id: "ap-stop", tool: "mcp_ix_execute_plan", status: "approved", executing: true, stoppable: true },
        ],
      },
    }),
  );
  await page.goto("/chat");
  const row = page.locator(`[data-conversation-id="${conv}"]`);
  await row.waitFor({ timeout: 15_000 });
  await row.click();

  const card = page.locator('[data-approval-id="ap-stop"]');
  await expect(card.getByTestId("generic-action-title")).toHaveText("Running · Update floor on 3 Index Exchange deals");
  await card.getByRole("button", { name: "Stop" }).click();
  await expect(card.getByTestId("approval-stopping")).toBeVisible();
  await expect(card.getByTestId("generic-action-title")).toHaveText("Stopped after 1 of 3 · 1 updated", { timeout: 10_000 });
  await expect(card.getByTestId("approval-retry-failed")).toHaveText("Run the remaining 2");
});

// A reload in the middle of a turn reads the turn's record while its call is
// not in the conversation's history yet, so the record lands on the message
// before; the stream's replay then announces it again on the turn's own
// reply, and its later events say what became of the call. There is one
// card, and it ends saying the call ran: no copy is left saying it is running.
test("a record read in the middle of its turn is one card, and ends saying the call ran", async ({ page }) => {
  const conv = "conv-midturn";
  const running = "Running without asking: this tool is declared notify-mode in the client bundle.";
  const ran = "Ran without asking: this tool is declared notify-mode in the client bundle.";
  await mockChatBoot(page, { conversations: [{ id: conv, title: "Deploy thread" }] });
  await page.route(new RegExp(`/api/conversations/${conv}(?:\\?|$)`), (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { id: conv, title: "Deploy thread", persona: "default", model: "test-model", pinned: false },
        history: [
          { id: 1, role: "user", type: "text", content: { text: "check the page" } },
          { id: 2, role: "assistant", type: "text", content: { text: "It is up." } },
          { id: 3, role: "user", type: "text", content: { text: "deploy it" } },
        ],
        pending_approvals: [],
        resolved_approvals: [
          {
            approval_id: "ap-midturn",
            tool: "mcp_pages_deploy_page",
            tool_call_id: "call-deploy",
            summary: { tool: "mcp_pages_deploy_page", args: [{ key: "slug", value: "q4" }] },
            status: "approved",
            record_running: true,
            recorded: true,
            result_text: running,
          },
        ],
      },
    });
  });
  let probes = 0;
  await page.route(`**/api/conversations/${conv}/inflight`, (r: Route) => {
    probes++;
    return r.fulfill({ json: probes === 1 ? { inflight: true, turn_id: "t-deploy" } : { inflight: false } });
  });
  await page.route(`**/api/conversations/${conv}/stream**`, (r: Route) =>
    fulfillSse(r, [
      { id: 1, event: "turn.started", data: { turn_id: "t-deploy" } },
      { id: 2, event: "tool.call", data: { id: "call-deploy", name: "mcp_pages_deploy_page", input: '{"slug":"q4"}' } },
      {
        id: 3,
        event: "tool.action_recorded",
        data: {
          approval_id: "ap-midturn",
          tool: "mcp_pages_deploy_page",
          summary: { tool: "mcp_pages_deploy_page", args: [{ key: "slug", value: "q4" }] },
          result_text: running,
          record_running: true,
        },
      },
      { id: 4, event: "tool.result", data: { id: "call-deploy", name: "mcp_pages_deploy_page", text: '{"ok":true}', is_err: false } },
      { id: 5, event: "tool.action_record_ran", data: { approval_id: "ap-midturn", tool: "mcp_pages_deploy_page", result_text: ran } },
      { id: 6, event: "text.delta", data: { text: "Deployed." } },
      { id: 7, event: "turn.completed", data: { model: "test-model" } },
    ]),
  );
  await page.goto("/chat");
  const row = page.locator(`[data-conversation-id="${conv}"]`);
  await row.waitFor({ timeout: 15_000 });
  await row.click();

  await expect(page.getByText("Deployed.")).toBeVisible({ timeout: 15_000 });
  const cards = page.locator('[data-approval-id="ap-midturn"]');
  await expect(cards).toHaveCount(1);
  await expect(cards).toHaveAttribute("data-record-outcome", "ran");
  await expect(cards.getByTestId("generic-action-title")).toHaveText("Deploy page · ran without asking");
  await expect(page.getByText("Deploy page · running without asking")).toHaveCount(0);
});

// The first turn of a conversation: no reply exists yet, so a reload in the
// middle of it parks the record on an empty reply made to hold it. The
// replay moves the record to the turn's reply, and the holder goes with it:
// no "finished without a written reply" is left behind.
test("a record read in the middle of a conversation's first turn leaves no empty reply behind", async ({ page }) => {
  const conv = "conv-first";
  const running = "Running without asking: this tool is declared notify-mode in the client bundle.";
  const ran = "Ran without asking: this tool is declared notify-mode in the client bundle.";
  await mockChatBoot(page, { conversations: [{ id: conv, title: "First" }] });
  await page.route(new RegExp(`/api/conversations/${conv}(?:\\?|$)`), (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { id: conv, title: "First", persona: "default", model: "test-model", pinned: false },
        history: [{ id: 1, role: "user", type: "text", content: { text: "deploy it" } }],
        pending_approvals: [],
        resolved_approvals: [
          {
            approval_id: "ap-first",
            tool: "mcp_pages_deploy_page",
            tool_call_id: "call-deploy",
            summary: { tool: "mcp_pages_deploy_page", args: [{ key: "slug", value: "q4" }] },
            status: "approved",
            record_running: true,
            recorded: true,
            result_text: running,
          },
        ],
        pending_memory_proposals: [],
      },
    });
  });
  let probes = 0;
  await page.route(`**/api/conversations/${conv}/inflight`, (r: Route) => {
    probes++;
    return r.fulfill({ json: probes === 1 ? { inflight: true, turn_id: "t-1" } : { inflight: false } });
  });
  await page.route(`**/api/conversations/${conv}/stream**`, (r: Route) =>
    fulfillSse(r, [
      { id: 1, event: "turn.started", data: { turn_id: "t-1" } },
      { id: 2, event: "tool.call", data: { id: "call-deploy", name: "mcp_pages_deploy_page", input: '{"slug":"q4"}' } },
      {
        id: 3,
        event: "tool.action_recorded",
        data: {
          approval_id: "ap-first",
          tool: "mcp_pages_deploy_page",
          summary: { tool: "mcp_pages_deploy_page" },
          result_text: running,
          record_running: true,
        },
      },
      { id: 4, event: "tool.result", data: { id: "call-deploy", name: "mcp_pages_deploy_page", text: '{"ok":true}', is_err: false } },
      { id: 5, event: "tool.action_record_ran", data: { approval_id: "ap-first", tool: "mcp_pages_deploy_page", result_text: ran } },
      { id: 6, event: "text.delta", data: { text: "Deployed." } },
      { id: 7, event: "turn.completed", data: { model: "test-model" } },
    ]),
  );
  await page.goto("/chat");
  const row = page.locator(`[data-conversation-id="${conv}"]`);
  await row.waitFor({ timeout: 15_000 });
  await row.click();

  await expect(page.getByText("Deployed.")).toBeVisible({ timeout: 15_000 });
  const cards = page.locator('[data-approval-id="ap-first"]');
  await expect(cards).toHaveCount(1);
  await expect(cards).toHaveAttribute("data-record-outcome", "ran");
  await expect(page.getByText("The assistant finished without a written reply.")).toHaveCount(0);
});

// A reload in the middle of a turn that superseded the tool's older card and
// staged a new one: the reload reads the new card pending, then the replay
// delivers the supersede before the new card's announcement. The supersede
// names the cards it rejected, so the new card stays approvable; an older
// server's, which named only the tool, is undone by the announcement.
for (const [server, superseded] of [
  ["names the cards it rejected", { tool: "mcp_pages_deploy_page", count: 1, approval_ids: ["ap-old"] }],
  ["names only the tool (an older server)", { tool: "mcp_pages_deploy_page", count: 1 }],
] as const) {
  test(`a card staged after a supersede stays approvable after a mid-turn reload, when the supersede ${server}`, async ({ page }) => {
    const conv = "conv-supersede";
    const summary = { tool: "mcp_pages_deploy_page", args: [{ key: "slug", value: "q4" }] };
    await mockChatBoot(page, { conversations: [{ id: conv, title: "Deploy thread" }] });
    await page.route(new RegExp(`/api/conversations/${conv}(?:\\?|$)`), (r: Route) => {
      if (r.request().method() !== "GET") return r.fulfill({ json: {} });
      return r.fulfill({
        json: {
          conversation: { id: conv, title: "Deploy thread", persona: "default", model: "test-model", pinned: false },
          history: [
            { id: 1, role: "user", type: "text", content: { text: "deploy q3" } },
            { id: 2, role: "assistant", type: "text", content: { text: "Needs your approval." } },
            { id: 3, role: "user", type: "text", content: { text: "make it q4 instead" } },
          ],
          pending_approvals: [{ approval_id: "ap-new", tool: "mcp_pages_deploy_page", tool_call_id: "call-new", summary }],
          resolved_approvals: [],
          pending_memory_proposals: [],
        },
      });
    });
    let probes = 0;
    await page.route(`**/api/conversations/${conv}/inflight`, (r: Route) => {
      probes++;
      return r.fulfill({ json: probes === 1 ? { inflight: true, turn_id: "t-2" } : { inflight: false } });
    });
    await page.route(`**/api/conversations/${conv}/stream**`, (r: Route) =>
      fulfillSse(r, [
        { id: 1, event: "turn.started", data: { turn_id: "t-2" } },
        { id: 2, event: "tool.call", data: { id: "call-new", name: "mcp_pages_deploy_page", input: '{"slug":"q4"}' } },
        { id: 3, event: "tool.approval_superseded", data: superseded },
        { id: 4, event: "tool.approval_required", data: { approval_id: "ap-new", tool: "mcp_pages_deploy_page", summary } },
        { id: 5, event: "text.delta", data: { text: "Approve the q4 deploy above." } },
        { id: 6, event: "turn.completed", data: { model: "test-model" } },
      ]),
    );
    await page.goto("/chat");
    const row = page.locator(`[data-conversation-id="${conv}"]`);
    await row.waitFor({ timeout: 15_000 });
    await row.click();

    await expect(page.getByText("Approve the q4 deploy above.")).toBeVisible({ timeout: 15_000 });
    const cards = page.locator('[data-approval-id="ap-new"]');
    await expect(cards).toHaveCount(1);
    await expect(cards.getByRole("button", { name: "Approve & run" })).toHaveCount(1);
    await expect(page.getByText("Superseded by a newer call.")).toHaveCount(0);
  });
}

// A record's row is inserted pending, then marked running, then announced
// (RecordAction). A reload in between reads it as a pending card. The replay's
// announcement finishes that copy into the record, and the record then says
// the call ran: no "Approve & run" is left on a call that already ran.
test("a record read before its row was finished becomes the record, and says the call ran", async ({ page }) => {
  const conv = "conv-race";
  const running = "Running without asking: this tool is declared notify-mode in the client bundle.";
  const ran = "Ran without asking: this tool is declared notify-mode in the client bundle.";
  await mockChatBoot(page, { conversations: [{ id: conv, title: "Race" }] });
  await page.route(new RegExp(`/api/conversations/${conv}(?:\\?|$)`), (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { id: conv, title: "Race", persona: "default", model: "test-model", pinned: false },
        history: [
          { id: 1, role: "user", type: "text", content: { text: "hello" } },
          { id: 2, role: "assistant", type: "text", content: { text: "Hi." } },
          { id: 3, role: "user", type: "text", content: { text: "deploy it" } },
        ],
        pending_approvals: [
          {
            approval_id: "ap-race",
            tool: "mcp_pages_deploy_page",
            tool_call_id: "call-deploy",
            summary: { tool: "mcp_pages_deploy_page", args: [{ key: "slug", value: "q4" }] },
          },
        ],
        resolved_approvals: [],
        pending_memory_proposals: [],
      },
    });
  });
  let probes = 0;
  await page.route(`**/api/conversations/${conv}/inflight`, (r: Route) => {
    probes++;
    return r.fulfill({ json: probes === 1 ? { inflight: true, turn_id: "t-1" } : { inflight: false } });
  });
  await page.route(`**/api/conversations/${conv}/stream**`, (r: Route) =>
    fulfillSse(r, [
      { id: 1, event: "turn.started", data: { turn_id: "t-1" } },
      { id: 2, event: "tool.call", data: { id: "call-deploy", name: "mcp_pages_deploy_page", input: '{"slug":"q4"}' } },
      {
        id: 3,
        event: "tool.action_recorded",
        data: {
          approval_id: "ap-race",
          tool: "mcp_pages_deploy_page",
          summary: { tool: "mcp_pages_deploy_page" },
          result_text: running,
          record_running: true,
        },
      },
      { id: 4, event: "tool.result", data: { id: "call-deploy", name: "mcp_pages_deploy_page", text: '{"ok":true}', is_err: false } },
      { id: 5, event: "tool.action_record_ran", data: { approval_id: "ap-race", tool: "mcp_pages_deploy_page", result_text: ran } },
      { id: 6, event: "text.delta", data: { text: "Deployed." } },
      { id: 7, event: "turn.completed", data: { model: "test-model" } },
    ]),
  );
  await page.goto("/chat");
  const row = page.locator(`[data-conversation-id="${conv}"]`);
  await row.waitFor({ timeout: 15_000 });
  await row.click();

  await expect(page.getByText("Deployed.")).toBeVisible({ timeout: 15_000 });
  const cards = page.locator('[data-approval-id="ap-race"]');
  await expect(cards).toHaveCount(1);
  await expect(cards).toHaveAttribute("data-record-outcome", "ran");
  await expect(cards.getByRole("button", { name: "Approve & run" })).toHaveCount(0);
});
