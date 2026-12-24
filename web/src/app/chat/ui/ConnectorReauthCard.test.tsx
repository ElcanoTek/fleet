import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ConnectorReauthCard, parseConnectorReauth } from "./ConnectorReauthCard";
import type { Message } from "./history";
import { dismissConnectorReauth, keepLiveNotes, placeConnectorReauth } from "./transcriptCards";

const PATH = "/settings/connections?reconnect=c-1";
const event = { id: "r1", connector: "Microsoft 365", can_reconnect: true, shared: false, reconnect_path: PATH };

describe("parseConnectorReauth", () => {
  it("reads the server's card", () => {
    expect(parseConnectorReauth(event)).toEqual({ id: "r1", connector: "Microsoft 365", shared: false, reconnectPath: PATH });
  });

  it.each([
    "https://evil.example/settings/connections?reconnect=c-1",
    "//evil.example/settings/connections?reconnect=c-1",
    "javascript:alert(1)",
    "/settings/connections?reconnect=c-1&next=https://evil.example",
    "/api/logout",
    42,
  ])("offers no button for the destination %s", (reconnect_path) => {
    expect(parseConnectorReauth({ ...event, reconnect_path })?.reconnectPath).toBeUndefined();
  });

  it("offers no button to someone who cannot reconnect, whatever the path", () => {
    expect(parseConnectorReauth({ ...event, can_reconnect: false })?.reconnectPath).toBeUndefined();
  });

  it("ignores a frame without a card", () => {
    expect(parseConnectorReauth({})).toBeNull();
    expect(parseConnectorReauth({ id: "r1" })).toBeNull();
  });
});

describe("ConnectorReauthCard", () => {
  it("takes the owner to the connection and can be dismissed", async () => {
    const onDismiss = vi.fn();
    render(<ConnectorReauthCard card={{ id: "r1", connector: "Microsoft 365", reconnectPath: PATH }} onDismiss={onDismiss} />);
    expect(screen.getByRole("alert")).toHaveTextContent("Microsoft 365 needs you to sign in again");
    const link = screen.getByRole("link", { name: "Reconnect Microsoft 365" });
    expect(link).toHaveAttribute("href", PATH);
    expect(link).toHaveAttribute("target", "_blank");
    await userEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    expect(onDismiss).toHaveBeenCalledOnce();
  });

  it("sends someone it was shared with to the owner", () => {
    render(<ConnectorReauthCard card={{ id: "r1", connector: "Microsoft 365", shared: true }} onDismiss={() => {}} />);
    expect(screen.getByRole("alert")).toHaveTextContent("The shared Microsoft 365 connection needs its owner to sign in again");
    expect(screen.queryByRole("link")).toBeNull();
  });
});

describe("the card in the transcript", () => {
  const reply = (id: number, extra: Partial<Message> = {}): Message => ({ id, role: "assistant", content: "", ...extra }) as Message;
  const card = { id: "r1", connector: "Microsoft 365", reconnectPath: PATH };

  it("stays dismissed when the stream replays its event", () => {
    const shown = placeConnectorReauth([reply(1)], 1, card);
    expect(shown[0].connectorReauths).toEqual([card]);
    const dismissed = dismissConnectorReauth(shown, "r1");
    const replayed = placeConnectorReauth(dismissed, 1, card);
    expect(replayed[0].connectorReauths).toEqual([{ ...card, dismissed: true }]);
  });

  it("survives a reload of the history, beside a saved memory", () => {
    const memory = { id: "m1", content: "likes tea" };
    const before = [reply(1, { dbId: 7, connectorReauths: [card], autoSavedMemories: [memory] })];
    const [out] = keepLiveNotes(before, [reply(9, { dbId: 7 })]);
    expect(out.connectorReauths).toEqual([card]);
    expect(out.autoSavedMemories).toEqual([memory]);
  });
});
