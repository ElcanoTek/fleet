// createCoalescer — one background refresh of a list at a time.
//
// Several events ask for the same re-read at once (a turn that ends, a pin,
// the window coming back). While one read is out, any number of further asks
// become ONE more read after it: what changed since the first was sent is
// still picked up, and the server never answers the same question twice at
// the same moment. Each ask's promise settles with the read that covers it.

export type Coalescer = (run: () => Promise<void>) => Promise<void>;

export function createCoalescer(): Coalescer {
  let inFlight: Promise<void> | null = null;
  let queued: Promise<void> | null = null;
  // The queued read runs the newest ask's function, so it sees that ask's
  // values (the session email, say), not an older render's.
  let latest: () => Promise<void> = async () => {};

  const start = (run: () => Promise<void>): Promise<void> => {
    const p: Promise<void> = run().finally(() => {
      if (inFlight === p) inFlight = null;
    });
    inFlight = p;
    return p;
  };

  return (run) => {
    latest = run;
    if (queued) return queued;
    if (!inFlight) return start(run);
    const next = (): Promise<void> => {
      queued = null;
      return start(latest);
    };
    queued = inFlight.then(next, next);
    return queued;
  };
}
