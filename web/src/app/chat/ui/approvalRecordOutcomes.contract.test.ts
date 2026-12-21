import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { hydrateResolvedApproval } from "./history";

// The approval record contract, consumer side (docs/TESTING-STRATEGY.md,
// "Contracts"). testdata/contracts/approval-record-outcomes.json is how the
// Go reload reads each row a record ends as (internal/httpapi
// TestApprovalRecordOutcomesContract): its status, result text, `recorded`
// and outcome flags. Each is hydrated here with the flags, and the declined
// rows also without them, so the web's text fallback (shared/lib/notRun.ts)
// cannot drift from the Go text.

type Entry = {
  name: string;
  status: string;
  result_text: string;
  recorded: boolean;
  flags: { is_err?: boolean; not_run?: boolean; execution_unknown?: boolean; record_running?: boolean };
};

// __dirname, not import.meta.url: under the jsdom environment the latter is
// rewritten to an http URL.
const ENTRIES: Entry[] = JSON.parse(
  readFileSync(path.resolve(__dirname, "../../../../../testdata/contracts/approval-record-outcomes.json"), "utf8"),
);

function hydrate(e: Entry, withFlags: boolean) {
  return hydrateResolvedApproval({
    approval_id: "ap-1",
    tool: "mcp_pages_deploy_page",
    summary: {},
    status: e.status as "approved" | "rejected",
    result_text: e.result_text,
    recorded: e.recorded,
    ...(withFlags ? e.flags : {}),
  });
}

describe("the rows a record ends as, read back", () => {
  it("covers a declined record that was not run, and a record whose call is still running", () => {
    expect(ENTRIES.some((e) => e.status === "rejected" && e.flags.not_run === true)).toBe(true);
    expect(ENTRIES.some((e) => e.recorded && e.flags.record_running === true)).toBe(true);
  });

  it.each(ENTRIES.map((e) => [e.name, e] as const))("%s reads as the server flags it", (_, e) => {
    const a = hydrate(e, true);
    const want =
      e.status !== "approved"
        ? e.status
        : e.flags.is_err === true
          ? "failed"
          : e.flags.is_err === false
            ? "approved"
            : "execution_unknown";
    expect(a.status).toBe(want);
    expect(a.recorded).toBe(e.recorded);
    expect(a.notRun ?? false).toBe(e.flags.not_run === true);
    // A record whose call is still running is no success: its outcome is not
    // recorded yet, and it says it is running.
    expect(a.recordRunning ?? false).toBe(e.flags.record_running === true);
  });

  it.each(ENTRIES.filter((e) => e.flags.record_running).map((e) => [e.name, e] as const))(
    "%s never reads as a success, with the flag or without it",
    (_, e) => {
      expect(hydrate(e, true).status).toBe("execution_unknown");
      expect(hydrate(e, false).status).toBe("execution_unknown");
      expect(hydrate(e, false).recordRunning).toBeUndefined();
    },
  );

  it.each(ENTRIES.filter((e) => e.status === "rejected" && e.flags.not_run).map((e) => [e.name, e] as const))(
    "%s reads as not run from its flag, whatever its text",
    (_, e) => {
      expect(hydrate({ ...e, result_text: "A text a newer server wrote." }, true).notRun).toBe(true);
    },
  );

  it.each(ENTRIES.filter((e) => e.status === "rejected").map((e) => [e.name, e] as const))(
    "%s reads the same from its text alone, without the flag",
    (_, e) => {
      expect(hydrate(e, false).notRun ?? false).toBe(e.flags.not_run === true);
    },
  );
});
