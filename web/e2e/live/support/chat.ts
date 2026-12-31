import { expect, type Page } from "@playwright/test";

// Talking to the chat page as a person who waits for the answer does.

export const conversation = (page: Page) => page.getByRole("region", { name: "Conversation" });

/** Shown while the tab takes a turn to be running. */
export const stopButton = (page: Page) => page.getByRole("button", { name: "Stop generating" });

/**
 * Waits until the tab knows that its turn is over, which is a moment after the
 * reply's text is complete. What is typed before that goes to the turn that is
 * ending (it is queued, and given back if the queue cannot be reached), and a
 * card still moves as the finished reply gains its action row, so a press lands
 * beside the button.
 */
export async function turnOver(page: Page) {
  await expect(stopButton(page)).toHaveCount(0, { timeout: 30_000 });
}

/** The same, for a turn this tab may not have heard of yet: the server is asked first. */
export async function idle(page: Page, id: string) {
  await expect
    .poll(async () => ((await (await page.request.get(`/api/conversations/${id}/inflight`)).json()) as { inflight: boolean }).inflight, { timeout: 60_000 })
    .toBe(false);
  await turnOver(page);
}

/** Types and sends at once, whatever is running. For a spec about just that. */
export async function sendNow(page: Page, text: string) {
  const composer = page.getByPlaceholder(/message .* ai/i);
  await composer.fill(text);
  await composer.press("Enter");
}

/** Sends a message once the turn before it is over. */
export async function send(page: Page, text: string) {
  await turnOver(page);
  await sendNow(page, text);
}
