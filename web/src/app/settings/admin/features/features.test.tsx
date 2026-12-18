import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import FeaturesAdminPage from "./page";
import { jsonResponse, textResponse } from "@/test/fetch";

// Settings → Admin → Features — the admin Features page. Load-bearing
// assertions: settings render grouped with provenance badges, a toggle PUTs
// and re-renders from the response, an enum change PUTs the picked option, an
// overridden row resets via DELETE, unknown server keys still render (never
// vanish), a server-side rejection surfaces as a row error, the filter hides
// empty groups, and the guardrail probe reports honestly.

vi.mock("@/app/lib/navigation", () => ({
  useRouter: () => ({ replace: vi.fn() }),
}));

// Admin gate: visibility-only; force "admin" so the page renders. (The real
// hook probes an admin endpoint; authorization stays server-side regardless.)
vi.mock("../../useIsAdmin", () => ({
  useIsAdmin: () => "admin",
}));

type Resolved = {
  key: string;
  kind: "bool" | "int" | "float" | "enum" | "url" | "model";
  enum?: string[];
  min?: number;
  max?: number;
  min_zero_ok?: boolean;
  env_var: string;
  value: string;
  source: "admin" | "default";
  default: string;
  updated_by?: string;
  stale?: boolean;
};

const PII: Resolved = {
  key: "pii_redaction_mode",
  kind: "enum",
  enum: ["off", "observe", "redact", "block"],
  env_var: "FLEET_PII_REDACTION_ENABLED / FLEET_PII_REDACTION_MODE",
  value: "off",
  source: "default",
  default: "off",
};

const AUTOINDEX: Resolved = {
  key: "memory_autoindex_enabled",
  kind: "bool",
  env_var: "FLEET_MEMORY_AUTOINDEX_ENABLED",
  value: "false",
  source: "default",
  default: "false",
};

const THRESHOLD: Resolved = {
  key: "tool_disclosure_threshold",
  kind: "int",
  min: 1,
  max: 100000,
  env_var: "FLEET_TOOL_DISCLOSURE_THRESHOLD",
  value: "128",
  source: "default",
  default: "128",
};

const COST_CEILING: Resolved = {
  key: "max_cost_usd",
  kind: "float",
  min: 1,
  max: 100000,
  min_zero_ok: true,
  env_var: "FLEET_MAX_COST_USD",
  value: "50",
  source: "default",
  default: "50",
};

const DEFAULT_TIER: Resolved = {
  key: "default_model",
  kind: "model",
  env_var: "FLEET_DEFAULT_MODEL",
  value: "google/gemini-3.8-flash",
  source: "default",
  default: "google/gemini-3.8-flash",
};

function mockFetch(
  settings: Resolved[],
  onWrite?: (url: string, init: RequestInit) => { status: number; body: unknown } | undefined,
) {
  return vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
    if (!init || init.method === undefined || init.method === "GET") {
      return jsonResponse({ settings });
    }
    const custom = onWrite?.(url, init);
    if (custom) {
      return jsonResponse(custom.body, custom.status);
    }
    return textResponse("{}");
  });
}

afterEach(() => {
  cleanup();
});

describe("FeaturesAdminPage", () => {
  it("renders settings grouped with provenance and env-var attribution", async () => {
    vi.stubGlobal(
      "fetch",
      mockFetch([PII, { ...AUTOINDEX, value: "true", source: "admin", updated_by: "boss@x.com" }]),
    );
    render(<FeaturesAdminPage />);
    expect(await screen.findByText("PII redaction")).toBeInTheDocument();
    expect(screen.getByText("Privacy & data protection")).toBeInTheDocument();
    expect(screen.getByText("Memory auto-index")).toBeInTheDocument();
    // Provenance: one overridden row (with reset + attribution), one default.
    expect(screen.getByText("Overridden")).toBeInTheDocument();
    expect(screen.getByText("Server default")).toBeInTheDocument();
    expect(screen.getByText(/set by boss@x.com/)).toBeInTheDocument();
    expect(screen.getByText("FLEET_MEMORY_AUTOINDEX_ENABLED")).toBeInTheDocument();
    expect(screen.getByTestId("reset-memory_autoindex_enabled")).toBeInTheDocument();
  });

  it("toggling a bool PUTs the flipped value and re-renders from the response", async () => {
    const fetchMock = mockFetch([AUTOINDEX], (url, init) => {
      if (init.method === "PUT" && url.includes("memory_autoindex_enabled")) {
        return {
          status: 200,
          body: { ...AUTOINDEX, value: "true", source: "admin", updated_by: "boss@x.com" },
        };
      }
      return undefined;
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<FeaturesAdminPage />);
    const toggle = await screen.findByTestId("toggle-memory_autoindex_enabled");
    expect(toggle).toHaveAttribute("aria-checked", "false");
    fireEvent.click(toggle);
    await waitFor(() => expect(toggle).toHaveAttribute("aria-checked", "true"));
    const put = fetchMock.mock.calls.find(([, init]) => init?.method === "PUT");
    expect(put?.[0]).toBe("/api/admin/settings/memory_autoindex_enabled");
    expect(JSON.parse(String(put?.[1]?.body))).toEqual({ value: "true" });
    expect(screen.getByText("Overridden")).toBeInTheDocument();
  });

  it("picking an enum option PUTs it and shows the option help", async () => {
    const fetchMock = mockFetch([PII], (url, init) => {
      if (init.method === "PUT" && url.includes("pii_redaction_mode")) {
        return { status: 200, body: { ...PII, value: "redact", source: "admin" } };
      }
      return undefined;
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<FeaturesAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Redact" }));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Redact" })).toHaveAttribute(
        "aria-pressed",
        "true",
      ),
    );
    const put = fetchMock.mock.calls.find(([, init]) => init?.method === "PUT");
    expect(JSON.parse(String(put?.[1]?.body))).toEqual({ value: "redact" });
    expect(screen.getByText(/\[PII:kind\] marker/)).toBeInTheDocument();
  });

  it("saving an int only on explicit Save, and reset DELETEs", async () => {
    const customized: Resolved = { ...THRESHOLD, value: "40", source: "admin" };
    const fetchMock = mockFetch([customized], (url, init) => {
      if (init.method === "DELETE" && url.includes("tool_disclosure_threshold")) {
        return { status: 200, body: THRESHOLD };
      }
      if (init.method === "PUT") {
        return { status: 200, body: { ...customized, value: "64" } };
      }
      return undefined;
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<FeaturesAdminPage />);
    const input = await screen.findByTestId("input-tool_disclosure_threshold");
    // No Save button until the value is dirty; typing alone fires no write.
    expect(screen.queryByTestId("save-tool_disclosure_threshold")).toBeNull();
    fireEvent.change(input, { target: { value: "64" } });
    expect(fetchMock.mock.calls.filter(([, i]) => i?.method === "PUT")).toHaveLength(0);
    fireEvent.click(screen.getByTestId("save-tool_disclosure_threshold"));
    await waitFor(() => expect(input).toHaveValue(64));

    // Reset reverts to the default-sourced row from the DELETE response.
    fireEvent.click(screen.getByTestId("reset-tool_disclosure_threshold"));
    await waitFor(() => expect(screen.getByText("Server default")).toBeInTheDocument());
    const del = fetchMock.mock.calls.find(([, i]) => i?.method === "DELETE");
    expect(del?.[0]).toBe("/api/admin/settings/tool_disclosure_threshold");
  });

  // The per-run cost ceiling is a decimal: the field accepts cents, saves only
  // on explicit Save, and Reset reverts to the env-derived default.
  it("saves a decimal cost ceiling only on explicit Save", async () => {
    const fetchMock = mockFetch([COST_CEILING], (url, init) => {
      if (init.method === "PUT" && url.includes("max_cost_usd")) {
        return { status: 200, body: { ...COST_CEILING, value: "8.5", source: "admin" } };
      }
      return undefined;
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<FeaturesAdminPage />);
    const input = await screen.findByTestId("input-max_cost_usd");
    expect(input).toHaveAttribute("step", "0.01");
    expect(input).toHaveAttribute("inputmode", "decimal");
    expect(input).toHaveAttribute("min", "0");
    expect(screen.queryByTestId("save-max_cost_usd")).toBeNull();
    fireEvent.change(input, { target: { value: "8.5" } });
    expect(fetchMock.mock.calls.filter(([, i]) => i?.method === "PUT")).toHaveLength(0);
    fireEvent.click(screen.getByTestId("save-max_cost_usd"));
    await waitFor(() => expect(input).toHaveValue(8.5));
    const put = fetchMock.mock.calls.find(([, i]) => i?.method === "PUT");
    expect(put?.[0]).toBe("/api/admin/settings/max_cost_usd");
    expect(JSON.parse(String(put?.[1]?.body))).toEqual({ value: "8.5" });
  });

  // Model tiers (#1187): the row renders the combobox picker, saves only on
  // the explicit Save (a workspace-wide tier change must not fire per
  // keystroke), and any free-typed provider/model slug commits.
  it("saves a model tier via its picker only on explicit Save", async () => {
    const fetchMock = mockFetch([DEFAULT_TIER], (url, init) => {
      if (init.method === "PUT" && url.includes("default_model")) {
        return {
          status: 200,
          body: {
            ...DEFAULT_TIER,
            value: "acme/frontier-1",
            source: "admin",
            rollout: {
              dry_run: false,
              primary_model: "acme/frontier-1",
              task_model: "acme/frontier-1",
              lockdown_included: true,
              chats_matched: 10,
              chats_updated: 7,
              chats_notified: 5,
              tasks_scanned: 4,
              tasks_updated: 3,
              tasks_primary_updated: 3,
              tasks_fallback_updated: 0,
              tasks_recurring_updated: 2,
            },
          },
        };
      }
      return undefined;
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<FeaturesAdminPage />);

    expect(await screen.findByText("Model tiers")).toBeInTheDocument();
    const wrap = await screen.findByTestId("model-picker-default_model");
    const input = within(wrap).getByRole("combobox");
    expect(input).toHaveValue("google/gemini-3.8-flash");

    // No Save button until the value is dirty; typing alone fires no write.
    expect(screen.queryByTestId("save-default_model")).toBeNull();
    fireEvent.change(input, { target: { value: "acme/frontier-1" } });
    expect(fetchMock.mock.calls.filter(([, i]) => i?.method === "PUT")).toHaveLength(0);
    fireEvent.click(screen.getByTestId("save-default_model"));

    await waitFor(() => expect(input).toHaveValue("acme/frontier-1"));
    const put = fetchMock.mock.calls.find(([, init]) => init?.method === "PUT");
    expect(put?.[0]).toBe("/api/admin/settings/default_model");
    expect(JSON.parse(String(put?.[1]?.body))).toEqual({
      value: "acme/frontier-1",
      rollout: true,
      notify_chats: true,
    });
    const controls = screen.getByTestId("model-rollout-controls");
    expect(controls).toHaveTextContent("7 chats updated (5 notified)");
    expect(controls).toHaveTextContent("3 scheduled tasks updated (2 recurring)");
  });

  it("allows turning off rollout-on-save and supports Preview + one-click Sync", async () => {
    const fetchMock = mockFetch([DEFAULT_TIER], (url, init) => {
      if (init.method === "PUT" && url.includes("default_model")) {
        return {
          status: 200,
          body: { ...DEFAULT_TIER, value: "google/gemini-4-hydrogen", source: "admin" },
        };
      }
      if (init.method === "POST" && url === "/api/admin/models/rollout") {
        const parsed = JSON.parse(String(init.body)) as {
          sync_current?: boolean;
          notify_chats?: boolean;
          dry_run?: boolean;
        };
        return {
          status: 200,
          body: {
            dry_run: Boolean(parsed.dry_run),
            primary_model: "google/gemini-4-hydrogen",
            task_model: "google/gemini-4-hydrogen",
            fallback_model: "anthropic/claude-opus-5.5",
            lockdown_included: true,
            chats_matched: 12,
            chats_updated: 9,
            chats_notified: parsed.notify_chats ? 6 : 0,
            tasks_scanned: 5,
            tasks_updated: 4,
            tasks_primary_updated: 3,
            tasks_fallback_updated: 2,
            tasks_recurring_updated: 4,
          },
        };
      }
      return undefined;
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<FeaturesAdminPage />);

    const rolloutToggle = await screen.findByTestId("toggle-model-rollout-on-save");
    expect(rolloutToggle).toHaveAttribute("aria-checked", "true");
    fireEvent.click(rolloutToggle);
    expect(rolloutToggle).toHaveAttribute("aria-checked", "false");

    const wrap = screen.getByTestId("model-picker-default_model");
    const input = within(wrap).getByRole("combobox");
    fireEvent.change(input, { target: { value: "google/gemini-4-hydrogen" } });
    fireEvent.click(screen.getByTestId("save-default_model"));
    await waitFor(() => expect(input).toHaveValue("google/gemini-4-hydrogen"));
    const put = fetchMock.mock.calls.find(([, init]) => init?.method === "PUT");
    expect(JSON.parse(String(put?.[1]?.body))).toEqual({ value: "google/gemini-4-hydrogen" });

    // Preview dry-run counts without mutating anything.
    fireEvent.click(screen.getByTestId("model-rollout-preview"));
    const controls = screen.getByTestId("model-rollout-controls");
    await waitFor(() =>
      expect(controls).toHaveTextContent(
        "Preview: this would update 9 chats (6 active chats notified) · 4 scheduled tasks (4 recurring).",
      ),
    );

    // Toggle chat notifications off and trigger one-click sync.
    fireEvent.click(screen.getByTestId("toggle-model-rollout-notify"));
    fireEvent.click(screen.getByTestId("model-rollout-sync-now"));
    await waitFor(() =>
      expect(controls).toHaveTextContent("9 chats updated · 4 scheduled tasks updated (4 recurring)"),
    );
    const posts = fetchMock.mock.calls.filter(
      ([u, init]) => u === "/api/admin/models/rollout" && init?.method === "POST",
    );
    expect(posts).toHaveLength(2);
    expect(JSON.parse(String(posts[1]?.[1]?.body))).toEqual({
      sync_current: true,
      notify_chats: false,
      dry_run: false,
    });
  });

  // The task model's server default is usually empty, which means "follow
  // the default model". The row must say so rather than render a blank
  // default, and an empty value must not offer a Save.
  it("renders an unset task model as following the default model", async () => {
    const TASK_TIER: Resolved = {
      key: "task_model",
      kind: "model",
      env_var: "FLEET_TASK_MODEL",
      value: "",
      source: "default",
      default: "",
    };
    vi.stubGlobal("fetch", mockFetch([TASK_TIER]));
    render(<FeaturesAdminPage />);

    const row = await screen.findByTestId("setting-task_model");
    expect(within(row).getByText("Task model")).toBeInTheDocument();
    expect(within(row).getByText(/follows the default model when unset/)).toBeInTheDocument();
    const input = within(within(row).getByTestId("model-picker-task_model")).getByRole("combobox");
    expect(input).toHaveValue("");
    expect(input).toHaveAttribute("placeholder", "Follows the default model");
    expect(screen.queryByTestId("save-task_model")).toBeNull();
  });

  // The classifier model offers OpenRouter's live decision-model list (so a
  // newly released model is selectable without a fleet update) and still
  // takes a typed slug.
  it("lists live decision models for the frustration check and saves a typed slug", async () => {
    const MODEL_ROW: Resolved = {
      key: "escalation_classifier_model",
      kind: "model",
      env_var: "FLEET_ESCALATION_CLASSIFIER_MODEL",
      value: "~typesafe/jev-latest",
      source: "default",
      default: "~typesafe/jev-latest",
    };
    const fetchMock = vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
      if (url === "/api/admin/decision-models") {
        return jsonResponse({ models: [{ id: "liquid/d1", name: "Liquid: D1", input_per_million: 0.02 }] });
      }
      if (init?.method === "PUT") {
        return jsonResponse({ ...MODEL_ROW, value: "liquid/d1", source: "admin" });
      }
      return jsonResponse({ settings: [MODEL_ROW] });
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<FeaturesAdminPage />);

    expect(await screen.findByText("Fallback-model suggestions")).toBeInTheDocument();
    const list = await screen.findByTestId("decision-models-escalation_classifier_model");
    await waitFor(() => expect(within(list).getByText(/Liquid: D1/)).toBeInTheDocument());
    expect(list.querySelector('option[value="~typesafe/jev-latest"]')).not.toBeNull();

    const input = screen.getByTestId("input-escalation_classifier_model");
    expect(input).toHaveValue("~typesafe/jev-latest");
    fireEvent.change(input, { target: { value: "liquid/d1" } });
    fireEvent.click(screen.getByTestId("save-escalation_classifier_model"));
    await waitFor(() => {
      const put = fetchMock.mock.calls.find(([, i]) => i?.method === "PUT");
      expect(put?.[0]).toBe("/api/admin/settings/escalation_classifier_model");
      expect(JSON.parse(String(put?.[1]?.body))).toEqual({ value: "liquid/d1" });
    });
  });

  it("surfaces a server rejection as a row error and keeps the old value", async () => {
    const fetchMock = mockFetch([PII], (url, init) => {
      if (init.method === "PUT") {
        return { status: 400, body: "invalid setting value" };
      }
      return undefined;
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<FeaturesAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Block" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(/invalid setting value/);
    expect(screen.getByRole("button", { name: "Off" })).toHaveAttribute("aria-pressed", "true");
  });

  it("renders unknown server keys under Other so new settings never vanish", async () => {
    const unknown: Resolved = {
      key: "future_feature_enabled",
      kind: "bool",
      env_var: "FLEET_FUTURE_FEATURE_ENABLED",
      value: "false",
      source: "default",
      default: "false",
    };
    vi.stubGlobal("fetch", mockFetch([PII, unknown]));
    render(<FeaturesAdminPage />);
    expect(await screen.findByText("Other")).toBeInTheDocument();
    expect(screen.getByText("Future feature enabled")).toBeInTheDocument();
    expect(screen.getByTestId("toggle-future_feature_enabled")).toBeInTheDocument();
  });

  it("surfaces a stale (ignored) override with a warning note and a Reset", async () => {
    const staleRow: Resolved = {
      ...THRESHOLD,
      source: "default",
      stale: true,
      updated_by: "old-admin@x.com",
    };
    const fetchMock = mockFetch([staleRow], (url, init) => {
      if (init.method === "DELETE") {
        return { status: 200, body: THRESHOLD };
      }
      return undefined;
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<FeaturesAdminPage />);
    expect(
      await screen.findByText(/outside this setting.s current bounds/),
    ).toBeInTheDocument();
    expect(screen.getByText(/set by old-admin@x.com/)).toBeInTheDocument();
    // The ignored row is still resettable.
    fireEvent.click(screen.getByTestId("reset-tool_disclosure_threshold"));
    await waitFor(() =>
      expect(screen.queryByText(/outside this setting.s current bounds/)).toBeNull(),
    );
    expect(fetchMock.mock.calls.some(([, i]) => i?.method === "DELETE")).toBe(true);
  });

  it("filters settings live and hides groups with nothing visible", async () => {
    vi.stubGlobal("fetch", mockFetch([PII, AUTOINDEX, THRESHOLD]));
    render(<FeaturesAdminPage />);
    await screen.findByText("PII redaction");

    const filter = screen.getByLabelText("Filter settings");
    fireEvent.change(filter, { target: { value: "auto-index" } });
    expect(screen.getByText("Memory auto-index")).toBeInTheDocument();
    expect(screen.queryByText("PII redaction")).toBeNull();
    expect(screen.queryByText("Privacy & data protection")).toBeNull();

    // The guardrail action block keeps the Privacy group alive via its own
    // search text even when every setting row is filtered out.
    fireEvent.change(filter, { target: { value: "detector" } });
    expect(screen.getByText("Privacy & data protection")).toBeInTheDocument();
    expect(screen.getByTestId("guardrail-probe-run")).toBeInTheDocument();
    expect(screen.queryByText("PII redaction")).toBeNull();

    fireEvent.change(filter, { target: { value: "zzz-no-match" } });
    expect(screen.getByText(/No settings match/)).toBeInTheDocument();
  });

  it("saves a url setting via its Save button and runs the guardrail probe", async () => {
    const GUARDRAIL_URL: Resolved = {
      key: "guardrail_url",
      kind: "url",
      env_var: "FLEET_GUARDRAIL_URL",
      value: "",
      source: "default",
      default: "",
    };
    const fetchMock = mockFetch([PII, GUARDRAIL_URL], (url, init) => {
      if (init.method === "PUT" && url.includes("guardrail_url")) {
        return {
          status: 200,
          body: { ...GUARDRAIL_URL, value: "http://127.0.0.1:8790/v1/check", source: "admin" },
        };
      }
      if (init.method === "POST" && url.includes("guardrail/test")) {
        return {
          status: 200,
          body: {
            ok: true,
            mode: "observe",
            profile: "prompt-injection",
            flagged: true,
            score: 0.97,
            detail: "instruction override",
            latency_ms: 12,
          },
        };
      }
      return undefined;
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<FeaturesAdminPage />);

    const input = await screen.findByTestId("input-guardrail_url");
    fireEvent.change(input, { target: { value: "http://127.0.0.1:8790/v1/check" } });
    fireEvent.click(screen.getByTestId("save-guardrail_url"));
    await waitFor(() => expect(screen.getByText("Overridden")).toBeInTheDocument());
    const put = fetchMock.mock.calls.find(([, i]) => i?.method === "PUT");
    expect(JSON.parse(String(put?.[1]?.body))).toEqual({
      value: "http://127.0.0.1:8790/v1/check",
    });

    // Probe: reports profile + mode + verdict + detail.
    fireEvent.click(screen.getByTestId("guardrail-probe-run"));
    const probe = screen.getByTestId("guardrail-probe");
    await waitFor(() => expect(probe).toHaveTextContent(/prompt-injection \(Observe\)/));
    expect(probe).toHaveTextContent(/flagged/);
    expect(probe).toHaveTextContent(/instruction override/);
  });

  it("surfaces a probe failure (dead guardrail detector) honestly", async () => {
    const fetchMock = mockFetch([PII], (url, init) => {
      if (init.method === "POST" && url.includes("guardrail/test")) {
        return {
          status: 200,
          body: {
            ok: false,
            mode: "block",
            profile: "prompt-injection",
            flagged: false,
            detail: "detector unreachable: connection refused",
            latency_ms: 3,
          },
        };
      }
      return undefined;
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<FeaturesAdminPage />);
    fireEvent.click(await screen.findByTestId("guardrail-probe-run"));
    const probe = screen.getByTestId("guardrail-probe");
    await waitFor(() => expect(probe).toHaveTextContent(/unreachable/));
  });

  it("disables only the saving row while its write is in flight", async () => {
    let release: (() => void) | undefined;
    const gate = new Promise<void>((r) => {
      release = r;
    });
    const fetchMock = vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
      if (!init || init.method === undefined || init.method === "GET") {
        return jsonResponse({ settings: [AUTOINDEX, PII] });
      }
      // Hold the PUT open so the in-flight state is observable.
      await gate;
      return jsonResponse({ ...AUTOINDEX, value: "true", source: "admin" });
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<FeaturesAdminPage />);
    const toggle = await screen.findByTestId("toggle-memory_autoindex_enabled");
    fireEvent.click(toggle);
    await waitFor(() => expect(screen.getByTestId("toggle-memory_autoindex_enabled")).toBeDisabled());
    // The sibling row is untouched by the pending write.
    const pii = screen.getByTestId("setting-pii_redaction_mode");
    for (const b of within(pii).getAllByRole("button")) expect(b).not.toBeDisabled();
    release?.();
    await waitFor(() =>
      expect(screen.getByTestId("toggle-memory_autoindex_enabled")).not.toBeDisabled(),
    );
  });

  it("reports the admin-allowlist 403 instead of an empty panel", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation(async () => jsonResponse({}, 403)),
    );
    render(<FeaturesAdminPage />);
    expect(await screen.findByText(/not on the admin allowlist/)).toBeInTheDocument();
  });
});

describe("FeaturesAdminPage reload", () => {
  it("Retry after a failed load renders the fresh server list", async () => {
    let fail = true;
    const fetchMock = vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
      if (!init || init.method === undefined || init.method === "GET") {
        if (fail) return textResponse("", 502);
        return jsonResponse({ settings: [AUTOINDEX] });
      }
      return textResponse("{}");
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<FeaturesAdminPage />);
    const retry = await screen.findByRole("button", { name: "Retry" });
    fail = false;
    fireEvent.click(retry);
    // The refetched list is what renders — nothing local layered over it.
    const toggle = await screen.findByTestId("toggle-memory_autoindex_enabled");
    expect(toggle).toHaveAttribute("aria-checked", "false");
    expect(screen.getByText("Server default")).toBeInTheDocument();
  });
});

// FU-67 (QA #2102): a mode setting's options and the guardrail test's mode
// and detail were the server's English values in every language. They read
// in the interface language; a detail this build does not know, and a
// passing test's (the detector's own reason), stay as sent.
for (const [language, options, off, failed] of [
  ["es", ["Desactivado", "Observar", "Ocultar", "Bloquear"], "la protección está desactivada o no tiene un detector configurado", "el detector de protección respondió HTTP 503"],
  ["pt", ["Desativado", "Observar", "Ocultar", "Bloquear"], "a proteção está desativada ou não tem um detector configurado", "o detector de proteção respondeu HTTP 503"],
] as const) {
  it(`${language}: a mode's options, and the guardrail test's mode and detail, read in the interface language`, async () => {
    window.history.replaceState(null, "", `/?lang=${language}`);
    vi.resetModules();
    const answers = [
      { ok: false, mode: "off", profile: "", flagged: false, detail: "guardrail is off or has no configured detector", latency_ms: 0 },
      { ok: false, mode: "block", profile: "prompt-injection", flagged: false, detail: "guardrail detector returned HTTP 503", latency_ms: 3 },
      { ok: false, mode: "observe", profile: "prompt-injection", flagged: false, detail: "detector said: upstream overloaded", latency_ms: 3 },
      // A passing test's detail is the detector's verdict reason: its text,
      // shown as sent even when it reads like one of fleet's messages.
      { ok: true, mode: "observe", profile: "prompt-injection", flagged: true, detail: "guardrail detector returned HTTP 503", latency_ms: 3 },
    ];
    try {
      const { default: Localized } = await import("./page");
      vi.stubGlobal("fetch", mockFetch([PII], (url, init) =>
        init.method === "POST" && url.includes("guardrail/test") ? { status: 200, body: answers.shift() } : undefined,
      ));
      render(<Localized />);
      for (const name of options) expect(await screen.findByRole("button", { name })).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Redact" })).toBeNull();
      const probe = screen.getByTestId("guardrail-probe");
      fireEvent.click(screen.getByTestId("guardrail-probe-run"));
      await waitFor(() => expect(probe).toHaveTextContent(off));
      fireEvent.click(screen.getByTestId("guardrail-probe-run"));
      await waitFor(() => expect(probe).toHaveTextContent(`prompt-injection (${options[3]}) — ${failed}`));
      fireEvent.click(screen.getByTestId("guardrail-probe-run"));
      await waitFor(() => expect(probe).toHaveTextContent(`prompt-injection (${options[1]}) — detector said: upstream overloaded`));
      fireEvent.click(screen.getByTestId("guardrail-probe-run"));
      await waitFor(() => expect(probe).toHaveTextContent(/✓/));
      expect(probe).toHaveTextContent("— guardrail detector returned HTTP 503");
      expect(probe).not.toHaveTextContent(failed);
    } finally {
      cleanup();
      window.history.replaceState(null, "", "/");
      vi.resetModules();
    }
  });
}
