import { test, expect } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot, fulfillSse } from "./_mocks";
import { DEFAULT_MODEL, DEFAULT_MODEL_LABEL } from "../../src/app/lib/modelAliases";

const DEFAULT_SHORT_LABEL = DEFAULT_MODEL_LABEL.slice(DEFAULT_MODEL_LABEL.indexOf(": ") + 2);
const DEFAULT_SHORT_LABEL_RE = DEFAULT_SHORT_LABEL.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

test("native-only chat repairs an unavailable default and retries with the newly selected model", async ({ page, context }) => {
  await loginViaCookie(context);
  await mockChatBoot(page);
  await page.route("**/api/llm-provider-models", (route) => route.fulfill({ json: {
    routing_known: true,
    providers: [{ name: "bundle-openai", type: "openai", models: ["gpt-4o", "gpt-4o-mini"], catch_all: false }],
    models: ["gpt-4o", "gpt-4o-mini"].map((model) => ({ id: `bundle-openai/${model}`, name: `Workspace ${model}` })),
  } }));
  const publicModels = { models: [
    { slug: "google/gemini-3.8-flash", name: "Unavailable Gemini" },
    { slug: "openai/gpt-4o", name: "Unavailable OpenRouter GPT" },
  ] };
  await page.route("**/api/model-catalog", (route) => route.fulfill({ json: publicModels }));
  await page.route("**/api/model-rankings", (route) => route.fulfill({ json: publicModels }));
  await page.route("**/api/model-check**", (route) => route.fulfill({ json: { allowed: true } }));
  await page.route("**/api/conversations/*/truncate?*", (route) => route.fulfill({ json: {} }));
  const sent: string[] = [];
  await page.route("**/api/chat", (route) => {
    sent.push(route.request().postDataJSON().model);
    return fulfillSse(route, [
      { event: "conversation", data: { id: "native-chat", title: "Native chat", model: sent.at(-1), persona: "default" } },
      ...(sent.length === 1
        ? [{ event: "turn.error", data: { message: "Test provider temporarily unavailable" } }]
        : [{ event: "text.delta", data: { text: "Retried through the selected workspace provider." } },
           { event: "turn.completed", data: { model: sent.at(-1) } }]),
    ]);
  });

  await page.goto("/chat");
  await expect(page.getByRole("alert").filter({ hasText: "not available through this workspace" })).toBeVisible();
  await page.getByRole("button", { name: "Choose a model", exact: true }).click();
  const list = page.locator("#composer-model-listbox");
  await expect(list.getByRole("option")).toHaveCount(2);
  await expect(list).not.toContainText("Unavailable");
  await list.getByRole("option", { name: "Workspace gpt-4o workspace", exact: true }).click();
  const composer = page.getByRole("textbox").first();
  await composer.fill("Create a test deal");
  await composer.press("Enter");
  await expect(page.getByText("Test provider temporarily unavailable")).toBeVisible();
  await page.locator("button[aria-haspopup='listbox']").first().click();
  await list.getByRole("option", { name: /Workspace gpt-4o-mini/ }).click();
  await page.getByRole("button", { name: "Retry", exact: true }).click();
  await expect(page.getByText("Retried through the selected workspace provider.")).toBeVisible();
  expect(sent).toEqual(["bundle-openai/gpt-4o", "bundle-openai/gpt-4o-mini"]);
});

test("a shadowed OpenRouter catch-all stays browsable and sends an explicit route", async ({ page, context }) => {
  await loginViaCookie(context);
  await mockChatBoot(page);
  await page.route("**/api/llm-provider-models", (route) => route.fulfill({ json: {
    routing_known: true,
    providers: [
      { name: "native", type: "openai", models: [], catch_all: true },
      { name: "router", type: "openrouter", models: [], catch_all: true },
    ],
    models: [],
  } }));
  await page.route("**/api/model-catalog", (route) => route.fulfill({ json: {
    models: [{ slug: DEFAULT_MODEL, name: DEFAULT_SHORT_LABEL, context_length: 100000,
      price_prompt: 0.000003, price_completion: 0.000015 }],
  } }));
  let sent = "";
  await page.route("**/api/chat", (route) => {
    sent = route.request().postDataJSON().model;
    return fulfillSse(route, [
      { event: "conversation", data: { id: "router-chat", model: sent, persona: "default" } },
      { event: "text.delta", data: { text: "Explicit OpenRouter route selected." } },
      { event: "turn.completed", data: { model: sent, prompt_tokens: 10000, prompt_tokens_last_step: 10000 } },
    ]);
  });
  await page.goto("/chat");
  await page.getByRole("button", { name: "Choose a model", exact: true }).click();
  const list = page.locator("#composer-model-listbox");
  await list.getByRole("option", { name: new RegExp(`router:.*${DEFAULT_SHORT_LABEL_RE}`) }).click();
  const composer = page.getByRole("textbox").first();
  await composer.fill("Check the model route");
  await composer.press("Enter");
  await expect(page.getByText("Explicit OpenRouter route selected.")).toBeVisible();
  expect(sent).toBe(`router/${DEFAULT_MODEL}`);
  await expect(page.getByTestId("composer-model-label-full")).toHaveText(`router: ${DEFAULT_SHORT_LABEL}`);
  await expect(page.locator("button[aria-haspopup='listbox']").first().locator(".model-cost")).toHaveAttribute("data-cost-tier", "3");
  await page.getByTestId("composer-more-button").click();
  await expect(page.getByRole("menuitem", { name: "Summarize earlier messages (10% full)" })).toBeVisible();
});
