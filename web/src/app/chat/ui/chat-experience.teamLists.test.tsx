import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { ChatExperience } from "./chat-experience";
import { clearChatSession } from "./chatSessionStore";
import { _resetMeForTests } from "@/app/shared/lib/account";

// `?scope=team` answers 400 to a caller without a team. The rail asked it on
// every refresh, seven and more times a minute, and got the same 400 each
// time. `?scope=shared` (Multiplayer) needs no team and keeps loading.

const TEAM = "/api/conversations?scope=team";
const SHARED = "/api/conversations?scope=shared";

function mockBackend(team: string | null) {
  const state = { team, holdShared: null as Promise<void> | null, holdMe: null as Promise<void> | null, holdTeam: null as Promise<void> | null, holdSession: null as Promise<void> | null };
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input);
    if (url === "/api/me") {
      if (state.holdMe) await state.holdMe;
      return state.team === null
        ? json({}, 500)
        : json({ email: "me@example.com", role: "member", team_id: state.team, admin: false });
    }
    if (url === "/api/session" && state.holdSession) {
      await state.holdSession;
      return json({ email: "me@example.com" });
    }
    if (url === TEAM && state.holdTeam) await state.holdTeam;
    if (url === TEAM) return state.team ? json({ conversations: [] }) : new Response("no team\n", { status: 400 });
    if (url === SHARED) {
      if (state.holdShared) await state.holdShared;
      return json({ conversations: [] });
    }
    if (url === "/api/conversations" || url === "/api/conversations?archived=true") return json({ conversations: [] });
    if (url === "/api/personas") return json({ personas: ["assistant"], default: "assistant" });
    return json({}, 404);
  });
  vi.stubGlobal("fetch", fetchMock);
  return { state, calls: (path: string) => fetchMock.mock.calls.filter(([u]) => String(u) === path).length };
}

const settle = () =>
  act(async () => {
    await new Promise((r) => setTimeout(r, 50));
  });
const focus = async () => {
  _resetMeForTests(); // past fetchMe's short cache
  act(() => void window.dispatchEvent(new Event("focus")));
  await settle();
};

beforeEach(() => {
  _resetMeForTests();
  clearChatSession();
  window.history.replaceState(null, "", "/chat");
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: false,
    media: query,
    addEventListener: () => {},
    removeEventListener: () => {},
    addListener: () => {},
    removeListener: () => {},
  }));
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  clearChatSession();
  vi.unstubAllGlobals();
});

describe("the rail's shared and team lists", () => {
  it("never asks for a team list without a team, and still loads the shared one", async () => {
    const { calls } = mockBackend("");
    render(<ChatExperience />);
    await waitFor(() => expect(calls(SHARED)).toBeGreaterThan(0));
    await settle();
    await focus();
    await focus();
    expect(calls(TEAM)).toBe(0);
  });

  it("asks once, and no more, when only the list's 400 says there is no team", async () => {
    const { calls } = mockBackend(null);
    const first = render(<ChatExperience />);
    await waitFor(() => expect(calls(TEAM)).toBe(1));
    await settle();
    await focus();
    expect(calls(TEAM)).toBe(1);
    first.unmount();
  });

  it("reads the team list after joining a team, and stops after leaving it", async () => {
    const { state, calls } = mockBackend("");
    render(<ChatExperience />);
    await waitFor(() => expect(calls(SHARED)).toBeGreaterThan(0));
    await settle();
    state.team = "Elcano";
    await focus();
    await waitFor(() => expect(calls(TEAM)).toBeGreaterThan(0));
    state.team = "";
    const before = calls(TEAM);
    await focus();
    await focus();
    expect(calls(TEAM)).toBe(before);
  });

  describe("while /api/me is stalled", () => {
    const tick = (ms: number) =>
      act(async () => {
        await vi.advanceTimersByTimeAsync(ms);
      });

    it("asks the team list after a short wait, and later refreshes are not stuck", async () => {
      vi.useFakeTimers();
      const { state, calls } = mockBackend("Elcano");
      state.holdMe = new Promise(() => {});
      let answerSession!: () => void;
      state.holdSession = new Promise((r) => {
        answerSession = r;
      });
      render(<ChatExperience />);
      await tick(4_000);
      expect(calls(SHARED)).toBeGreaterThan(0); // never waits for the account
      expect(calls(TEAM)).toBe(0);
      await tick(2_000);
      expect(calls(TEAM)).toBe(1);
      // The session email arriving refreshes the lists, the account read
      // still out: the list's answer settled the matter, so no second wait.
      answerSession();
      await tick(100);
      expect(calls(TEAM)).toBeGreaterThan(1);
    });

    it("reads the list again when the account answers while it is out", async () => {
      vi.useFakeTimers();
      const { state, calls } = mockBackend("Elcano");
      let answerMe!: () => void;
      let answerTeam!: () => void;
      state.holdMe = new Promise((r) => {
        answerMe = r;
      });
      state.holdTeam = new Promise((r) => {
        answerTeam = r;
      });
      render(<ChatExperience />);
      await tick(6_000);
      expect(calls(TEAM)).toBe(1);
      answerMe();
      await tick(100);
      state.holdTeam = null;
      answerTeam();
      await tick(100);
      expect(calls(TEAM)).toBe(2);
    });

    it("stops asking once the list itself says there is no team", async () => {
      vi.useFakeTimers();
      const { state, calls } = mockBackend("");
      state.holdMe = new Promise(() => {});
      render(<ChatExperience />);
      await tick(6_000);
      expect(calls(TEAM)).toBe(1);
      act(() => void window.dispatchEvent(new Event("focus")));
      await tick(20_000);
      expect(calls(TEAM)).toBe(1);
    });
  });

  it("coalesces refreshes that overlap", async () => {
    const { state, calls } = mockBackend("Elcano");
    let open!: () => void;
    state.holdShared = new Promise((r) => {
      open = r;
    });
    render(<ChatExperience />);
    await waitFor(() => expect(calls(SHARED)).toBe(1));
    await settle();
    expect(calls(SHARED)).toBe(1); // the mount's other refreshes wait for it
    state.holdShared = null;
    open();
    await settle();
    expect(calls(SHARED)).toBeLessThanOrEqual(2);
  });
});
