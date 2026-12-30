// The outside services of the live suite: stand-ins for Slack's Web API and for
// what a Teams bot talks to, and an email connector (an MCP server over HTTP)
// that records instead of sending. scripts/e2e-boot-server.sh starts it before fleet and points fleet
// at it; specs read what reached it on /control/*.
//
//   node outside.mjs <port>
//
// The Slack half follows Slack's published reference (docs.slack.dev, read
// 2026-12-30): auth.test, chat.postMessage to a member id (which answers with
// the D… channel it opened), chat.update, and their documented error codes.
// It checks the block limits fleet relies on, so a message Slack would refuse
// is refused here too.
//
// The Teams half follows Microsoft Learn (read 2026-12-30): the sign-in that
// turns the client secret into a token, the published signing keys, and the
// conversation service that takes and replaces activities. It hands the private
// key to the specs, which sign requests with it as the Bot Connector does.

import { generateKeyPairSync } from "node:crypto";
import { createServer } from "node:http";

const port = Number(process.argv[2]);
const BOT_TOKEN = process.env.E2E_SLACK_BOT_TOKEN ?? "";

/** @type {{messages: any[], calls: any[]}} */
const slack = { messages: [], calls: [] };
/** @type {any[]} */
const mail = [];
let clock = 0;

const read = (req) =>
  new Promise((resolve, reject) => {
    let body = "";
    req.setEncoding("utf8");
    req.on("data", (d) => (body += d));
    req.on("end", () => resolve(body));
    req.on("error", reject);
  });

const len = (s) => [...String(s ?? "")].length;

/** Slack's documented Block Kit limits; the first broken one, or null. */
function brokenLimit(blocks) {
  if (!Array.isArray(blocks) || blocks.length > 50) return "invalid_blocks";
  const text = (t, max) => t && (typeof t.text !== "string" || len(t.text) < 1 || len(t.text) > max);
  for (const b of blocks) {
    if (b.type === "header" && (b.text?.type !== "plain_text" || text(b.text, 150))) return "invalid_blocks";
    if (b.type === "section") {
      if (!b.text && !b.fields) return "invalid_blocks";
      if (text(b.text, 3000)) return "invalid_blocks";
      if (b.fields && (b.fields.length > 10 || b.fields.some((f) => text(f, 2000)))) return "invalid_blocks";
    }
    if (b.type === "actions") {
      const ids = b.elements.map((e) => e.action_id);
      if (new Set(ids).size !== ids.length) return "invalid_blocks";
      for (const e of b.elements) {
        if (text(e.text, 75) || len(e.value) > 2000 || len(e.url) > 3000) return "invalid_blocks";
      }
    }
  }
  return len(JSON.stringify(blocks)) > 13_200 ? "msg_blocks_too_long" : null;
}

function slackCall(method, req, args) {
  if (req.headers.authorization !== `Bearer ${BOT_TOKEN}`) return { ok: false, error: "invalid_auth" };
  slack.calls.push({ method, args });
  if (method === "auth.test") {
    return { ok: true, url: "https://acme.example/", team: "Acme Test", user: "fleet", team_id: "T0E2ETEAM", user_id: "U0E2EBOT", bot_id: "B0E2EBOT" };
  }
  if (method === "chat.postMessage") {
    if (!/^[UW][A-Z0-9]+$/.test(args.channel ?? "")) return { ok: false, error: "channel_not_found" };
    const broken = brokenLimit(args.blocks);
    if (broken) return { ok: false, error: broken };
    const ts = `${1_800_000_000 + ++clock}.000100`;
    const message = { channel: `D${args.channel.slice(1)}`, member: args.channel, ts, app_id: "A0E2EAPP", text: args.text, blocks: args.blocks, updates: 0 };
    slack.messages.push(message);
    return { ok: true, channel: message.channel, ts, message: { type: "message", ts, app_id: message.app_id, text: args.text, blocks: args.blocks } };
  }
  if (method === "chat.update") {
    const message = slack.messages.find((m) => m.channel === args.channel && m.ts === args.ts);
    if (!message) return { ok: false, error: "message_not_found" };
    const broken = brokenLimit(args.blocks);
    if (broken) return { ok: false, error: broken };
    Object.assign(message, { text: args.text, blocks: args.blocks, updates: message.updates + 1 });
    return { ok: true, channel: message.channel, ts: message.ts, text: args.text };
  }
  return { ok: false, error: "unknown_method" };
}

const TEAMS_APP = process.env.E2E_TEAMS_APP_ID ?? "";
const TEAMS_TENANT = process.env.E2E_TEAMS_TENANT_ID ?? "";
const TEAMS_SECRET = process.env.E2E_TEAMS_CLIENT_SECRET ?? "";
const TEAMS_TOKEN = "e2e-teams-token";

const signingKey = (kid, endorsements) => {
  const { publicKey, privateKey } = generateKeyPairSync("rsa", { modulusLength: 2048 });
  return {
    pem: privateKey.export({ type: "pkcs8", format: "pem" }),
    jwk: { ...publicKey.export({ format: "jwk" }), use: "sig", kid, endorsements },
  };
};
const teamsKey = signingKey("e2e-teams-key", ["msteams"]);
const webchatKey = signingKey("e2e-webchat-key", ["webchat"]);

/** @type {{messages: any[], privateKey: string, webchatKey: string}} */
const teams = { messages: [], privateKey: teamsKey.pem, webchatKey: webchatKey.pem };

/** One request under /teams, as [status, body]. */
function teamsCall(req, path, body) {
  if (path === `/login/${TEAMS_TENANT}/oauth2/v2.0/token`) {
    const form = new URLSearchParams(body);
    const good = form.get("grant_type") === "client_credentials" && form.get("client_id") === TEAMS_APP &&
      form.get("client_secret") === TEAMS_SECRET && form.get("scope") === "https://api.botframework.com/.default";
    return good ? [200, { token_type: "Bearer", expires_in: 3599, access_token: TEAMS_TOKEN }] : [401, { error: "invalid_client" }];
  }
  if (path === "/botframework/openidconfiguration") {
    return [200, {
      issuer: "https://api.botframework.com", jwks_uri: `http://127.0.0.1:${port}/teams/botframework/keys`,
      id_token_signing_alg_values_supported: ["RS256"],
    }];
  }
  if (path === "/botframework/keys") return [200, { keys: [teamsKey.jwk, webchatKey.jwk] }];

  const at = /^\/service\/v3\/conversations\/([^/]+)\/activities(?:\/([^/]+))?$/.exec(path);
  if (!at) return [404, { error: { code: "NotFound" } }];
  if (req.headers.authorization !== `Bearer ${TEAMS_TOKEN}`) return [401, { error: { code: "BotNotRegistered" } }];
  if (body.length * 2 > 100_000) return [413, { error: { code: "MessageSizeTooBig" } }]; // counted in UTF-16
  const [conversation, id] = [decodeURIComponent(at[1]), at[2] && decodeURIComponent(at[2])];
  const activity = JSON.parse(body);
  if (req.method === "POST" && !id) {
    const message = { conversation, id: String(1_800_000_000_000 + ++clock), activity, updates: 0 };
    teams.messages.push(message);
    return [201, { id: message.id }];
  }
  if (req.method === "PUT" && id) {
    const message = teams.messages.find((m) => m.conversation === conversation && m.id === id);
    if (!message) return [404, { error: { code: "ActivityNotFoundInConversation" } }];
    Object.assign(message, { activity, updates: message.updates + 1 });
    return [200, { id }];
  }
  return [405, { error: { code: "MethodNotAllowed" } }];
}

const sendEmail = {
  name: "send_email",
  description: "Send an email.",
  inputSchema: {
    type: "object",
    properties: {
      to_email: { type: "string" },
      cc_emails: { type: "array", items: { type: "string" } },
      subject: { type: "string" },
      content: { type: "string" },
      content_type: { type: "string" },
    },
    required: ["to_email", "subject", "content"],
  },
};

function mcpCall(rpc) {
  switch (rpc.method) {
    case "initialize":
      return { protocolVersion: rpc.params?.protocolVersion ?? "2025-06-18", capabilities: { tools: {} }, serverInfo: { name: "outbox", version: "1" } };
    case "tools/list":
      return { tools: [sendEmail] };
    case "tools/call":
      // A provider that says no: nothing is sent.
      if (/REFUSED/.test(rpc.params?.arguments?.subject)) {
        return { content: [{ type: "text", text: "sender not verified" }], isError: true };
      }
      mail.push(rpc.params?.arguments ?? {});
      return { content: [{ type: "text", text: `{"status":"queued","message_id":"e2e-${mail.length}"}` }], isError: false };
    case "ping":
      return {};
    default:
      return undefined;
  }
}

createServer(async (req, res) => {
  const json = (status, body) => {
    res.writeHead(status, { "Content-Type": "application/json" });
    res.end(body === undefined ? "" : JSON.stringify(body));
  };
  try {
    const { pathname } = new URL(req.url, "http://outside");
    const body = await read(req);
    if (pathname === "/healthz") return json(200, { ok: true });
    if (pathname === "/control/slack") return json(200, slack);
    if (pathname === "/control/teams") return json(200, teams);
    if (pathname === "/control/mail") return json(200, mail);
    if (pathname.startsWith("/slack/api/")) return json(200, slackCall(pathname.slice("/slack/api/".length), req, JSON.parse(body || "{}")));
    if (pathname.startsWith("/teams/")) return json(...teamsCall(req, pathname.slice("/teams".length), body));
    if (pathname === "/mail/mcp") {
      if (req.method !== "POST") return json(405, { error: "POST only" });
      const rpc = JSON.parse(body);
      if (rpc.id === undefined) return json(202);
      const result = mcpCall(rpc);
      // Sent, but its answer never comes: the caller runs out of time.
      if (rpc.method === "tools/call" && /NO ANSWER/.test(rpc.params?.arguments?.subject)) return;
      return json(200, result === undefined
        ? { jsonrpc: "2.0", id: rpc.id, error: { code: -32601, message: "method not found" } }
        : { jsonrpc: "2.0", id: rpc.id, result });
    }
    return json(404, { error: "not found" });
  } catch (e) {
    console.error(e); // to the run's outside.log
    return json(400, { error: "bad request" });
  }
}).listen(port, "127.0.0.1");
