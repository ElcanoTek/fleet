import { generateKeyPairSync, sign } from "node:crypto";
import { expect, type APIRequestContext, type Page } from "@playwright/test";

// The Teams side of a spec: what the stand-in received (outside.mjs), and the
// activities Teams would send for a person, with a token signed as the Bot
// Connector signs it.

const OUTSIDE = `http://127.0.0.1:${process.env.E2E_OUTSIDE_PORT ?? "18095"}`;
const SERVICE = `${OUTSIDE}/teams/service/`;
// scripts/e2e-boot-server.sh gives fleet the same two.
const APP = "e2e00000-0000-4000-8000-00000000000a";
const TENANT = "e2e00000-0000-4000-8000-00000000000b";
export const OTHER_ID = "e2e00000-0000-4000-8000-00000000000c";

type CardAction = { type: string; title: string; verb?: string; url?: string; data?: { id: string; lang: string } };
type Activity = { type: string; summary?: string; text?: string; attachments?: Array<{ contentType: string; content: { body: Array<Record<string, unknown>> } }> };
export type TeamsMessage = { conversation: string; id: string; activity: Activity; updates: number };
type Control = { messages: TeamsMessage[]; privateKey: string; webchatKey: string };

const control = async (request: APIRequestContext) => (await (await request.get(`${OUTSIDE}/control/teams`)).json()) as Control;

/** The cards sent so far; plain answers to messages are left out. */
export async function cards(request: APIRequestContext): Promise<TeamsMessage[]> {
  return (await control(request)).messages.filter((m) => m.activity.attachments?.length);
}

export function cardButtons(m: TeamsMessage): CardAction[] {
  return m.activity.attachments![0].content.body.filter((e) => e.type === "ActionSet").flatMap((e) => e.actions as CardAction[]);
}

/** Every text on the card, one line each, without the marks that only guide line breaks. */
export function cardWords(m: TeamsMessage): string {
  const out: string[] = [];
  const walk = (v: unknown) => {
    if (Array.isArray(v)) return v.forEach(walk);
    if (v && typeof v === "object") {
      const o = v as Record<string, unknown>;
      if (o.type === "TextRun") out.push(String(o.text));
      Object.values(o).forEach((c) => typeof c === "object" && walk(c));
    }
  };
  walk(m.activity.attachments![0].content.body);
  return out.join("\n").replaceAll("\u200b", "").replaceAll("\u00a0", " ");
}

export async function nextCard(request: APIRequestContext, before: number): Promise<TeamsMessage> {
  await expect.poll(async () => (await cards(request)).length, { timeout: 30_000 }).toBe(before + 1);
  return (await cards(request))[before];
}

export const cardNow = async (request: APIRequestContext, id: string) => (await cards(request)).find((m) => m.id === id)!;

/** The card as it is now, once it says `text`. */
export async function cardSaying(request: APIRequestContext, id: string, text: string): Promise<TeamsMessage> {
  await expect.poll(async () => cardWords(await cardNow(request, id)), { timeout: 60_000 }).toContain(text);
  return cardNow(request, id);
}

const chatOf = (member: string) => `a:${member}`;

/** What is wrong with a request; nothing by default. */
export type Fault = {
  key?: "another" | "webchat";
  claims?: Record<string, unknown>;
  tenant?: string;
};

async function deliver(page: Page, member: string, activity: Record<string, unknown>, fault: Fault = {}): Promise<Response> {
  const { privateKey, webchatKey } = await control(page.request);
  const now = Math.floor(Date.now() / 1000);
  const part = (v: unknown) => Buffer.from(JSON.stringify(v)).toString("base64url");
  const body = [
    part({ typ: "JWT", alg: "RS256", kid: fault.key === "webchat" ? "e2e-webchat-key" : "e2e-teams-key" }),
    part({ iss: "https://api.botframework.com", aud: APP, nbf: now - 60, exp: now + 3600, serviceurl: SERVICE, ...fault.claims }),
  ].join(".");
  const key = fault.key === "webchat" ? webchatKey
    : fault.key === "another" ? generateKeyPairSync("rsa", { modulusLength: 2048 }).privateKey
      : privateKey;
  const tenant = fault.tenant ?? TENANT;
  return fetch(new URL("/webhooks/teams/messages", page.url()), {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${body}.${sign("RSA-SHA256", Buffer.from(body), key).toString("base64url")}` },
    body: JSON.stringify({
      id: String(Date.now()), timestamp: new Date().toISOString(), channelId: "msteams", serviceUrl: SERVICE,
      from: { id: `29:${member}`, name: "Avery", aadObjectId: member }, recipient: { id: `28:${APP}`, name: "Fleet" },
      conversation: { conversationType: "personal", tenantId: tenant, id: chatOf(member) },
      channelData: { tenant: { id: tenant } }, ...activity,
    }),
  });
}

/** Sends the bot a message as `member`; answers what it replies. */
export async function teamsSay(page: Page, member: string, text: string): Promise<string> {
  const replies = async () =>
    (await control(page.request)).messages.filter((m) => m.conversation === chatOf(member) && m.activity.text !== undefined);
  const before = (await replies()).length;
  expect((await deliver(page, member, { type: "message", text })).status).toBe(200);
  await expect.poll(async () => (await replies()).length).toBe(before + 1);
  return (await replies())[before].activity.text!;
}

/** Presses a button of a card as `member`; answers the HTTP status and what Teams would show. */
export async function teamsPress(
  page: Page, m: TeamsMessage, action: "approve" | "reject", opts: { member?: string; fault?: Fault } = {},
): Promise<{ status: number; said: unknown }> {
  const button = cardButtons(m).find((b) => b.verb === `fleet_${action}`)!;
  const res = await deliver(page, opts.member ?? m.conversation.slice("a:".length), {
    type: "invoke", name: "adaptiveCard/action", replyToId: m.id,
    value: { action: { type: "Action.Execute", verb: button.verb, data: button.data }, trigger: "manual" },
  }, opts.fault);
  const text = await res.text();
  return { status: res.status, said: res.ok ? (JSON.parse(text) as { value: unknown }).value : text.trim() };
}
