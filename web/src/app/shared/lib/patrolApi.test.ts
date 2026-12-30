import { afterEach, describe, expect, it, vi } from "vitest";
import {
  createSchedule,
  deleteSchedule,
  PatrolApiError,
  runScheduleNow,
  setScheduleAction,
  updateSchedule,
} from "./patrolApi";

const CONV = "11111111-1111-1111-1111-111111111111";

function stub(res: Response) {
  const fetchMock = vi.fn(async (_url: string, _init?: RequestInit) => res);
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

afterEach(() => vi.unstubAllGlobals());

describe("patrolApi", () => {
  it("creates a schedule with a JSON body and returns the reply", async () => {
    const fetchMock = stub(
      new Response(JSON.stringify({ schedules: [], auto_approve: true }), { status: 200 }),
    );
    const out = await createSchedule(CONV, { title: "t", prompt: "p", cron: "0 9 * * *" });
    expect(out).toEqual({ schedules: [], auto_approve: true });
    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toBe(`/api/conversations/${CONV}/schedules`);
    expect(init?.method).toBe("POST");
    expect(JSON.parse(String(init?.body))).toMatchObject({ title: "t", cron: "0 9 * * *" });
  });

  it("routes each action to its verb and path", async () => {
    const fetchMock = stub(new Response("{}", { status: 200 }));
    await runScheduleNow(CONV, "s1");
    await setScheduleAction(CONV, "s1", "pause");
    await deleteSchedule(CONV, "s1");
    expect(fetchMock.mock.calls.map(([u, i]) => [u, i?.method, i?.body])).toEqual([
      [`/api/conversations/${CONV}/schedules/s1/run-now`, "POST", undefined],
      [`/api/conversations/${CONV}/schedules/s1`, "PATCH", JSON.stringify({ action: "pause" })],
      [`/api/conversations/${CONV}/schedules/s1`, "DELETE", undefined],
    ]);
  });

  it("says whose budget refused Run now, and when it opens", async () => {
    stub(
      new Response(
        JSON.stringify({ code: "budget_reached", error: "server text", person: "a@x.com", opens_at: Date.UTC(2030, 0, 2, 12) / 1000 }),
        { status: 402 },
      ),
    );
    const err = await runScheduleNow(CONV, "s1").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(PatrolApiError);
    expect((err as PatrolApiError).status).toBe(402);
    expect((err as Error).message).toMatch(/^The budget of a@x\.com has reached its limit, so this did not run\..*2030/);
  });

  it("sends an edit as a PATCH carrying only the given fields", async () => {
    const fetchMock = stub(new Response("{}", { status: 200 }));
    await updateSchedule(CONV, "s1", { title: "Renamed", prompt: "Check margin." });
    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toBe(`/api/conversations/${CONV}/schedules/s1`);
    expect(init?.method).toBe("PATCH");
    expect(JSON.parse(String(init?.body))).toEqual({ title: "Renamed", prompt: "Check margin." });
  });

  it("throws a PatrolApiError with the server's reason and status", async () => {
    stub(new Response("queue full", { status: 409 }));
    const err = await runScheduleNow(CONV, "s1").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(PatrolApiError);
    expect((err as PatrolApiError).status).toBe(409);
    expect((err as PatrolApiError).message).toBe("queue full");
  });

  it("falls back to the caller's text when the body is empty", async () => {
    stub(new Response("", { status: 500 }));
    await expect(setScheduleAction(CONV, "s1", "resume")).rejects.toThrow("Couldn't resume patrol (500)");
  });

  it("never sends a request for an id the URL gate refuses", async () => {
    const fetchMock = stub(new Response("{}", { status: 200 }));
    const err = await deleteSchedule(CONV, "../x").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(PatrolApiError);
    expect((err as PatrolApiError).status).toBe(0);
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
