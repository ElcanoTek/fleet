// The outside services of the live suite: a stand-in for Slack's Web API and
// an email connector (an MCP server over HTTP) that records instead of
// sending. scripts/e2e-boot-server.sh starts it before fleet and points fleet
// at it; specs read what reached it on /control/*.
//
//   node outside.mjs <port>
//
// The Slack half follows Slack's published reference (docs.slack.dev, read
// 2026-12-30): auth.test, chat.postMessage to a member id (which answers with
// the D… channel it opened), chat.update, and their documented error codes.
// It checks the block limits fleet relies on, so a message Slack would refuse
// is refused here too.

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
    if (pathname === "/control/mail") return json(200, mail);
    if (pathname.startsWith("/slack/api/")) return json(200, slackCall(pathname.slice("/slack/api/".length), req, JSON.parse(body || "{}")));
    if (pathname === "/mail/mcp") {
      if (req.method !== "POST") return json(405, { error: "POST only" });
      const rpc = JSON.parse(body);
      if (rpc.id === undefined) return json(202);
      const result = mcpCall(rpc);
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
