import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import {
  READY_REPLIES_POLL_MS,
  _resetReadyRepliesForTests,
  markReplySeen,
  noteReplyShown,
  readyReplies,
  refreshReadyReplies,
  useReadyReplies,
  useSeeOpenReply,
} from "./readyReplies";

let lastIds: Record<string, number> = {};
let server: Record<string, number>;
let seen: unknown[];
let status: number;
let seenStatus: number;
let reads: number;
// Set to hold the next read's answer back, as it was when it left.
let hold: Promise<void> | null;
let visibility: DocumentVisibilityState;

beforeEach(() => {
  server = {};
  lastIds = {};
  seen = [];
  status = 200;
  seenStatus = 200;
  reads = 0;
  hold = null;
  visibility = "visible";
  vi.spyOn(document, "visibilityState", "get").mockImplementation(() => visibility);
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      if (url === "/api/ready-replies/seen") {
        seen.push(JSON.parse(String(init?.body)));
        return new Response("{}", { status: seenStatus });
      }
      reads++;
      const body = JSON.stringify({
        ready: Object.fromEntries(Object.entries(server).map(([id, at]) => [id, { finished_at: at, last_message_id: lastIds[id] ?? at / 10 }])),
      });
      const wait = hold;
      hold = null;
      await wait;
      return new Response(body, { status });
    }),
  );
});

afterEach(() => {
  cleanup();
  _resetReadyRepliesForTests();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const marks = () => Object.fromEntries([...readyReplies()].map(([id, r]) => [id, r.at]));

function Row({ id }: { id: string }) {
  return <p>{useReadyReplies().has(id) ? "ready" : "plain"}</p>;
}
function Open({ id }: { id: string | null }) {
  useSeeOpenReply(id);
  return null;
}

describe("readyReplies", () => {
  it("polls while something shows it, and stops with the last", async () => {
    vi.useFakeTimers();
    const view = render(<><Row id="a" /><Row id="b" /></>);
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(reads).toBe(1);
    server = { a: 100 };
    await act(() => vi.advanceTimersByTimeAsync(READY_REPLIES_POLL_MS));
    expect(reads).toBe(2);
    expect(screen.getAllByText("ready")).toHaveLength(1);
    view.unmount();
    await vi.advanceTimersByTimeAsync(READY_REPLIES_POLL_MS * 3);
    expect(reads).toBe(2);
  });

  it("a refresh during a read reads again after it", async () => {
    let release = () => {};
    hold = new Promise((r) => (release = r));
    const first = refreshReadyReplies();
    server = { a: 100 }; // the reply ended after that read left
    void refreshReadyReplies();
    release();
    await first;
    expect(marks()).toEqual({ a: 100 });
    expect(reads).toBe(2);
  });

  it("seeing a chat clears it here and on the server, up to that reply", async () => {
    server = { a: 100, b: 200 };
    await refreshReadyReplies();
    markReplySeen("a");
    markReplySeen("never-marked");
    expect(marks()).toEqual({ b: 200 });
    expect(seen).toEqual([{ conversation_id: "a", through: 100 }]);
    // An answer from before the server took it changes nothing.
    await refreshReadyReplies();
    expect(marks()).toEqual({ b: 200 });
    // The next reply does.
    server = { a: 300, b: 200 };
    await refreshReadyReplies();
    expect(marks()).toEqual({ a: 300, b: 200 });
  });

  it("a seen the server did not take brings the mark back", async () => {
    server = { a: 100 };
    await refreshReadyReplies();
    seenStatus = 500;
    markReplySeen("a");
    await waitFor(async () => {
      await refreshReadyReplies();
      expect(marks()).toEqual({ a: 100 });
    });
  });

  it("a failed read keeps the marks; an older server turns them off for good", async () => {
    server = { a: 100 };
    await refreshReadyReplies();
    status = 500;
    await refreshReadyReplies();
    expect(marks()).toEqual({ a: 100 });
    status = 404;
    await refreshReadyReplies();
    expect(marks()).toEqual({});
    const before = reads;
    await refreshReadyReplies();
    expect(reads).toBe(before);
  });
});

// The reply that finished at N has last row N / 10 (the mock above).
describe("useSeeOpenReply", () => {
  it("clears the open chat, and only that one, once its transcript shows the reply", async () => {
    server = { a: 100, b: 200 };
    noteReplyShown("a", 9); // the copy the page kept, from before that reply
    noteReplyShown("b", 20);
    render(<Open id="a" />);
    await act(() => refreshReadyReplies());
    expect(marks()).toEqual({ a: 100, b: 200 });
    act(() => noteReplyShown("a", 10));
    expect(marks()).toEqual({ b: 200 });
    // An older read landing late does not take the transcript back.
    noteReplyShown("a", 3);
    server = { a: 100, b: 200 };
    await act(() => refreshReadyReplies());
    expect(marks()).toEqual({ b: 200 });
  });

  it("takes the row the server names once the reply was deleted elsewhere", async () => {
    server = { a: 100 };
    noteReplyShown("a", 8);
    render(<Open id="a" />);
    await act(() => refreshReadyReplies());
    expect(marks()).toEqual({ a: 100 });
    lastIds = { a: 8 }; // same finish time, the newest row left
    await act(() => refreshReadyReplies());
    expect(marks()).toEqual({});
  });

  it("leaves it while something covers the chat", async () => {
    server = { a: 100 };
    noteReplyShown("a", 10);
    const view = render(<Open id={null} />);
    await waitFor(() => expect(marks()).toEqual({ a: 100 }));
    view.rerender(<Open id="a" />);
    expect(marks()).toEqual({});
  });

  it("leaves it while the tab is hidden, and clears it on return", async () => {
    visibility = "hidden";
    server = { a: 100 };
    noteReplyShown("a", 10);
    render(<Open id="a" />);
    await act(() => refreshReadyReplies());
    expect(marks()).toEqual({ a: 100 });
    visibility = "visible";
    act(() => void document.dispatchEvent(new Event("visibilitychange")));
    expect(marks()).toEqual({});
  });
});
