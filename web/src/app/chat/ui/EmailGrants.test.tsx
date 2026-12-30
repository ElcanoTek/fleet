import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { readFileSync } from "node:fs";
import path from "node:path";
import { useState } from "react";
import { ApprovalCard } from "./ApprovalCards";
import { emailGrantChoices, parseEmailGrantOffer, parseUsedEmailGrants, plainAddress, resetEmailGrants } from "./emailGrant";
import { AllEmailGrants, ChatEmailGrants } from "./EmailGrants";
import { parseEmailEditable, setEmailDraft } from "./emailEdit";
import { FleetNotices } from "./FleetNotices";
import type { Approval } from "./history";
import { isPublicMailDomain } from "./publicMailDomains";

// "Don't ask again" for an email's recipients (docs/EMAIL-GRANTS.md). The card
// must ask for exactly what it showed, never for more, and say a choice was
// taken only when the server says so.

const offer = { owner: "me@example.com", addresses: ["ann@client.example", "bo@gmail.com"], domains: ["client.example"], replyTo: [] };
const editable = parseEmailEditable(
  { fields: ["to", "cc", "subject"], to: ["ann@client.example"], cc: ["bo@gmail.com"], subject: "Numbers", body_format: "plain" },
  { args: { content: "Hi" }, complete: true },
);

function card(over: Partial<Approval> = {}): Approval {
  return {
    id: "ap_1",
    tool: "mcp_ses_send_email",
    status: "pending",
    summary: { to: "ann@client.example", cc: ["bo@gmail.com"], subject: "Numbers", content: "Hi" },
    emailEditable: editable,
    emailGrantOffer: offer,
    ...over,
  } as Approval;
}

// Settles as the chat does: the answer is laid over the card.
function Harness({ first, onResolved }: { first: Approval; onResolved: (next: Partial<Approval>) => void }) {
  const [approval, setApproval] = useState(first);
  return (
    <ApprovalCard
      approval={approval}
      conversationId="conv_1"
      onResolved={(next) => {
        onResolved(next);
        setApproval((a) => ({ ...a, ...next }));
      }}
    />
  );
}

function renderCard(over: Partial<Approval> = {}) {
  const onResolved = vi.fn();
  return { ...render(<Harness first={card(over)} onResolved={onResolved} />), onResolved };
}

type Call = { url: string; method: string; body?: Record<string, unknown> };

// One server: the list, removing from it, and the approve request.
function server({ grants = [] as Record<string, unknown>[], approve = {} as Record<string, unknown>, remove = 204 } = {}) {
  const calls: Call[] = [];
  let held = grants;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      calls.push({ url, method, body: init?.body ? JSON.parse(String(init.body)) : undefined });
      if (method === "DELETE") {
        if (remove === 204) held = held.filter((g) => !url.endsWith(String(g.id)));
        return new Response(null, { status: remove });
      }
      if (url === "/api/email-grants") return Response.json({ grants: held });
      return Response.json({ status: "approved", is_err: false, result_text: "sent", ...approve });
    }),
  );
  return calls;
}

const listed = (over: Record<string, unknown> = {}) => ({
  id: "g1",
  kind: "address",
  value: "ann@client.example",
  conversation_id: "conv_1",
  conversation_title: "Client numbers",
  ...over,
});

const tick = () => fireEvent.click(screen.getByTestId("email-grant-on"));

beforeEach(() => resetEmailGrants());
afterEach(() => {
  cleanup();
  setEmailDraft("ap_1", undefined);
  vi.unstubAllGlobals();
});

describe("what a card may offer", () => {
  const draft = (to: string) => ({ values: { to, cc: "" }, base: { fields: { to: "ann@client.example", cc: "bo@gmail.com" } } }) as never;

  it("starts from the exact addresses, and never widens a public mail provider", () => {
    expect(emailGrantChoices(offer, undefined)).toEqual({
      exact: { addresses: ["ann@client.example", "bo@gmail.com"], domains: [] },
      domains: { addresses: ["bo@gmail.com"], domains: ["client.example"] },
    });
    expect(emailGrantChoices({ ...offer, addresses: ["bo@gmail.com"] }, undefined)).toEqual({
      exact: { addresses: ["bo@gmail.com"], domains: [] },
    });
  });

  it("uses the recipients as edited, and offers nothing for one it cannot read", () => {
    expect(emailGrantChoices(offer, draft("Dee@New.Example, me@example.com"))?.exact).toEqual({ addresses: ["dee@new.example"], domains: [] });
    for (const to of ["Dee <dee@new.example>", "dee", "dee@xn--clent-6ve.example.", "dеe@new.example", "me@example.com"]) {
      expect(emailGrantChoices(offer, draft(to)), to).toBeNull();
    }
  });

  // The Go rule (emailgrant.Canonical) is tested on the same file.
  it("reads an address as the server does", () => {
    const cases = JSON.parse(readFileSync(path.join(process.cwd(), "../internal/emailgrant/testdata/addresses.json"), "utf8")) as {
      text: string;
      address: string;
    }[];
    expect(cases.length).toBeGreaterThan(40);
    for (const c of cases) expect(plainAddress(c.text) ?? "", JSON.stringify(c.text)).toBe(c.address);
  });

  it("offers no whole domain that belongs to a provider or to many owners", () => {
    for (const d of ["yahoo.co.id", "hotmail.co.jp", "gmx.us", "yandex.ua", "docomo.ne.jp", "vip.qq.com", "co.uk", "com.br"]) {
      expect(isPublicMailDomain(d), d).toBe(true);
    }
    for (const d of ["client.example", "client.co.uk", "yahoo.client.com", "livenation.com"]) expect(isPublicMailDomain(d), d).toBe(false);
    // The server knows more shared endings than this list does.
    const shared = { ...offer, addresses: ["ann@shared.example"], domains: [] };
    expect(emailGrantChoices(shared, undefined)).toEqual({ exact: { addresses: ["ann@shared.example"], domains: [] } });
  });

  it("offers only what covers the reply address too", () => {
    const away = { ...offer, addresses: ["ann@client.example"], replyTo: ["desk@client.example"] };
    expect(emailGrantChoices(away, undefined)).toEqual({ domains: { addresses: [], domains: ["client.example"] } });
    expect(emailGrantChoices({ ...away, replyTo: ["desk@else.example"] }, undefined)).toBeNull();
  });

  it("reads nothing from a malformed frame", () => {
    expect(parseEmailGrantOffer({ owner: "me@example.com", addresses: ["a", 1], domains: [], reply_to: [] })).toBeUndefined();
    expect(parseEmailGrantOffer({ addresses: [], domains: [], reply_to: [] })).toBeUndefined();
    expect(parseEmailGrantOffer({ owner: "me@example.com", addresses: [], reply_to: [] })).toBeUndefined();
    expect(parseUsedEmailGrants([{ id: "g1", kind: "everyone", value: "x" }])).toBeUndefined();
  });
});

describe("the card", () => {
  it("sends no choice unless the box is ticked", async () => {
    const calls = server();
    const { onResolved } = renderCard();
    expect(screen.queryByTestId("email-grant-exact")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(onResolved).toHaveBeenCalled());
    expect(calls[0].body).not.toHaveProperty("email_grant");
    expect(screen.queryByTestId("email-grant-given")).toBeNull();
  });

  it("asks for the exact addresses by default, and for this email only", async () => {
    const calls = server({ approve: { email_grant_given: true } });
    renderCard();
    // "Every email in this chat" is another choice: the two never go together.
    fireEvent.click(screen.getByTestId("approval-apply-all"));
    expect(screen.queryByTestId("email-grant")).toBeNull();
    fireEvent.click(screen.getByTestId("approval-apply-all"));
    tick();
    expect(screen.queryByTestId("approval-apply-all")).toBeNull();
    expect(screen.getByTestId("email-grant-exact").getAttribute("aria-checked")).toBe("true");
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    expect(await screen.findByTestId("email-grant-given")).toBeTruthy();
    expect(calls[0].body).toMatchObject({
      approved: true,
      scope: "once",
      email_grant: { addresses: ["ann@client.example", "bo@gmail.com"], domains: [] },
    });
  });

  it("asks for the domain only when that is chosen", async () => {
    const calls = server({ approve: { email_grant_given: true } });
    renderCard();
    tick();
    fireEvent.click(screen.getByTestId("email-grant-domains"));
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByTestId("email-grant-given");
    expect(calls[0].body?.email_grant).toEqual({ addresses: ["bo@gmail.com"], domains: ["client.example"] });
  });

  // A choice given with Private changed would be about emails the assistant
  // does not write, so the card would ask again next time.
  it.each([false, true])("withholds the choice while Private is changed (staged %s), and says why", async (staged) => {
    const calls = server();
    const { onResolved } = renderCard({ privateOption: true, summary: { ...card().summary, private: staged } });
    tick();
    expect(screen.queryByTestId("email-grant-not-private")).toBeNull();
    fireEvent.click(screen.getByTestId("approval-private"));
    expect(screen.queryByTestId("email-grant")).toBeNull();
    expect(screen.getByTestId("email-grant-not-private").textContent).toContain("You changed Private");
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(onResolved).toHaveBeenCalled());
    expect(calls[0].body).toMatchObject({ private: !staged });
    expect(calls[0].body).not.toHaveProperty("email_grant");
  });

  it("lays the options out right to left in Arabic", async () => {
    window.history.replaceState({}, "", "/chat?lang=ar");
    vi.resetModules();
    try {
      const { renderToStaticMarkup } = await import("react-dom/server");
      const { createElement } = await import("react");
      const { EmailGrantPicker } = await import("./EmailGrants");
      const choices = { exact: { addresses: ["ann@client.example"], domains: [] } };
      expect(renderToStaticMarkup(createElement(EmailGrantPicker, { choices, pick: "exact", onPick: () => {} }))).toMatch(/role="radiogroup"[^>]*dir="rtl"/);
    } finally {
      window.history.replaceState({}, "", "/");
      vi.resetModules();
    }
  });

  it("declines without the choice, and claims nothing the server did not confirm", async () => {
    let calls = server();
    const { onResolved, unmount } = renderCard();
    tick();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(onResolved).toHaveBeenCalled());
    expect(calls[0].body).toMatchObject({ approved: false });
    expect(calls[0].body).not.toHaveProperty("email_grant");
    unmount();

    calls = server({ approve: {} });
    const second = renderCard();
    tick();
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(second.onResolved).toHaveBeenCalled());
    expect(calls[0].body).toHaveProperty("email_grant");
    expect(screen.queryByTestId("email-grant-given")).toBeNull();
  });

  it("offers nothing without an offer, and says why a covered email asks", () => {
    server();
    renderCard({ emailGrantOffer: undefined, emailGrantHeld: true });
    expect(screen.queryByTestId("email-grant")).toBeNull();
    expect(screen.getByTestId("email-grant-held").textContent).toContain("20 emails already went without asking");
  });
});

describe("the receipt and the lists", () => {
  const receipt = { status: "approved", emailGrantOffer: undefined, emailGrants: [{ id: "g1", kind: "address", value: "ann@client.example" }] } as Partial<Approval>;

  it("removes the grant that let the email go, and says it is gone", async () => {
    const calls = server({ grants: [listed()] });
    renderCard(receipt);
    const box = screen.getByTestId("email-grant-receipt");
    expect(box.textContent).toContain("ann@client.example");
    fireEvent.click(within(box).getByRole("button", { name: "Remove ann@client.example" }));
    expect(await screen.findByTestId("email-grant-removed")).toBeTruthy();
    expect(calls.find((c) => c.method === "DELETE")?.url).toBe("/api/email-grants/g1");
  });

  it("reads the list once for receipts that appear together, and again after a removal", async () => {
    const calls = server({ grants: [listed()] });
    const reads = () => calls.filter((c) => c.url === "/api/email-grants").length;
    for (const id of ["ap_1", "ap_2", "ap_3"]) renderCard({ ...receipt, id });
    await waitFor(() => expect(reads()).toBe(1));
    fireEvent.click(screen.getAllByTestId("email-grant-remove")[0]);
    await waitFor(() => expect(screen.getAllByTestId("email-grant-removed")).toHaveLength(3));
    expect(reads()).toBe(2);
    renderCard({ ...receipt, id: "ap_4" });
    await waitFor(() => expect(reads()).toBe(3));
  });

  it("says why the choices are gone after an administrator's edit", () => {
    render(<FleetNotices notices={undefined} items={[{ kind: "email_grants_ended", text: "server text" }]} />);
    expect(screen.getByTestId("fleet-notices").textContent).toContain("An administrator changed the instructions of a patrol here");
  });

  it("keeps Remove when the server did not confirm it", async () => {
    server({ grants: [listed()], remove: 500 });
    renderCard(receipt);
    fireEvent.click(screen.getByTestId("email-grant-remove"));
    expect((await screen.findByRole("alert")).textContent).toContain("Couldn't remove it");
    expect(screen.queryByTestId("email-grant-removed")).toBeNull();
  });

  it("lists a chat's own beside its approval mode, and nothing when it has none", async () => {
    server({ grants: [listed(), listed({ id: "g2", kind: "domain", value: "other.example", conversation_id: "conv_2" })] });
    render(<ChatEmailGrants conversationId="conv_1" labelClass="" />);
    expect((await screen.findAllByTestId("email-grant-row")).map((r) => r.textContent)).toEqual(["ann@client.exampleRemove"]);
    fireEvent.click(screen.getByTestId("email-grant-remove"));
    await waitFor(() => expect(screen.queryByTestId("chat-email-grants")).toBeNull());
  });

  it("lists every chat's in Settings, naming the account when an address is there twice", async () => {
    server({
      grants: [
        listed({ mcp_server: "ses", mcp_account: "north" }),
        listed({ id: "g3", mcp_server: "ses", mcp_account: "south" }),
        listed({ id: "g2", kind: "domain", value: "other.example", conversation_id: "conv_2", conversation_title: "" }),
      ],
    });
    render(<AllEmailGrants />);
    const rows = await screen.findAllByTestId("email-grant-row");
    expect(rows[0].textContent).toContain("ses · north");
    expect(rows[1].textContent).toContain("ses · south");
    expect(rows[2].textContent).toContain("Anyone with an address at other.example");
    expect(screen.getByRole("link", { name: "Client numbers" }).getAttribute("href")).toBe("/chat?c=conv_1");
  });

  it("says it could not read the list rather than that it is empty", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("no", { status: 500 })));
    render(<AllEmailGrants />);
    expect(await screen.findByText("Couldn't load this list.")).toBeTruthy();
    expect(screen.queryByTestId("email-grants-none")).toBeNull();
  });
});
