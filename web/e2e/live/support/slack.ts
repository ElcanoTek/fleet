import { createHmac } from "node:crypto";
import { expect, type APIRequestContext, type Page } from "@playwright/test";

// The Slack side of a spec: what the stand-in received (outside.mjs), and the
// requests Slack would send for a person, signed as Slack signs them.

const OUTSIDE = `http://127.0.0.1:${process.env.E2E_OUTSIDE_PORT ?? "18095"}`;
// scripts/e2e-boot-server.sh gives fleet the same one.
const SECRET = "e2e-slack-signing-secret";
const TEAM = "T0E2ETEAM";

export type SlackMessage = {
  channel: string;
  member: string;
  ts: string;
  app_id: string;
  text: string;
  blocks: Array<Record<string, unknown>>;
  updates: number;
};
type Button = { action_id: string; value: string; url?: string; text: { text: string } };

export async function slackMessages(request: APIRequestContext): Promise<SlackMessage[]> {
  return ((await (await request.get(`${OUTSIDE}/control/slack`)).json()) as { messages: SlackMessage[] }).messages;
}

export async function sentMail(request: APIRequestContext): Promise<Array<Record<string, unknown>>> {
  return (await (await request.get(`${OUTSIDE}/control/mail`)).json()) as Array<Record<string, unknown>>;
}

export function buttons(m: SlackMessage): Button[] {
  return m.blocks.filter((b) => b.type === "actions").flatMap((b) => b.elements as Button[]);
}

/** Every text on the message, in order. */
export function words(m: SlackMessage): string {
  const out: string[] = [];
  const walk = (v: unknown) => {
    if (Array.isArray(v)) return v.forEach(walk);
    if (v && typeof v === "object") {
      const o = v as Record<string, unknown>;
      if (typeof o.text === "string") out.push(o.text);
      Object.values(o).forEach((c) => typeof c === "object" && walk(c));
    }
  };
  walk(m.blocks);
  return out.join("\n");
}

/** The newest message, once there is one more than before. */
export async function nextMessage(request: APIRequestContext, before: number): Promise<SlackMessage> {
  await expect.poll(async () => (await slackMessages(request)).length, { timeout: 30_000 }).toBe(before + 1);
  return (await slackMessages(request))[before];
}

/** The message as it is now, once it says `text`. */
export async function messageSaying(request: APIRequestContext, ts: string, text: string): Promise<SlackMessage> {
  const now = async () => (await slackMessages(request)).find((m) => m.ts === ts)!;
  await expect.poll(async () => words(await now()), { timeout: 60_000 }).toContain(text);
  return now();
}

async function slackPost(page: Page, path: string, form: Record<string, string>, secret = SECRET): Promise<number> {
  const body = new URLSearchParams(form).toString();
  const ts = String(Math.floor(Date.now() / 1000));
  const res = await fetch(new URL(`/webhooks/slack/${path}`, page.url()), {
    method: "POST",
    headers: {
      "Content-Type": "application/x-www-form-urlencoded",
      "X-Slack-Request-Timestamp": ts,
      "X-Slack-Signature": `v0=${createHmac("sha256", secret).update(`v0:${ts}:${body}`).digest("hex")}`,
    },
    body,
  });
  lastReply = await res.text();
  return res.status;
}
let lastReply = "";

/** Types `/fleet <text>` as `user`; answers what only they see. */
export async function slackCommand(page: Page, user: string, text: string): Promise<string> {
  const status = await slackPost(page, "commands", {
    team_id: TEAM, user_id: user, user_name: "avery", command: "/fleet", text, api_app_id: "A0E2EAPP",
  });
  expect(status).toBe(200);
  return (JSON.parse(lastReply) as { text: string }).text;
}

/** Presses a button of a message as `user`; answers the HTTP status. */
export function slackPress(
  page: Page, m: SlackMessage, action: "approve" | "reject", opts: { user?: string; secret?: string } = {},
): Promise<number> {
  const user = opts.user ?? m.member;
  return slackPost(page, "interactions", {
    payload: JSON.stringify({
      type: "block_actions", team: { id: TEAM, domain: "acme" }, user: { id: user, username: "avery", team_id: TEAM },
      api_app_id: m.app_id, container: { type: "message", message_ts: m.ts, channel_id: m.channel, is_ephemeral: false },
      channel: { id: m.channel, name: "directmessage" },
      actions: [{ type: "button", action_id: `fleet_${action}`, value: buttons(m)[0].value, action_ts: "1.1" }],
    }),
  }, opts.secret);
}
