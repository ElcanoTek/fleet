import { describe, expect, it, vi } from "vitest";
import { createCoalescer } from "./coalesce";

function gate() {
  let open!: () => void;
  const promise = new Promise<void>((r) => {
    open = r;
  });
  return { promise, open };
}

describe("createCoalescer", () => {
  it("turns every ask made during a read into one read after it, with the newest function", async () => {
    const refresh = createCoalescer();
    const first = gate();
    const a = vi.fn(() => first.promise);
    const b = vi.fn(async () => {});
    const c = vi.fn(async () => {});
    const pa = refresh(a);
    const pb = refresh(b);
    const pc = refresh(c);
    expect(a).toHaveBeenCalledTimes(1);
    expect(c).not.toHaveBeenCalled();
    first.open();
    await Promise.all([pa, pb, pc]);
    expect(b).not.toHaveBeenCalled();
    expect(c).toHaveBeenCalledTimes(1);
    await refresh(b);
    expect(b).toHaveBeenCalledTimes(1);
  });

  it("still runs the queued read when the one before it failed", async () => {
    const refresh = createCoalescer();
    const failing = refresh(() => Promise.reject(new Error("offline")));
    const next = vi.fn(async () => {});
    const queued = refresh(next);
    await expect(failing).rejects.toThrow("offline");
    await queued;
    expect(next).toHaveBeenCalledTimes(1);
  });
});
