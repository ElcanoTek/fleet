import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import ProvidersAdminPage, { type LLMProvider } from "./page";
import { jsonResponse, textResponse } from "@/test/fetch";

// Settings → Admin → Providers — the admin surface for admin-managed LLM
// providers. The load-bearing assertions: rows render with an honest
// type/models/disabled sub line (never a key value), the add form validates
// before any network call, a create POSTs the write-only key exactly once,
// the connection test renders its key-free result, and Remove requires the
// inline two-click confirmation before the DELETE fires.

vi.mock("@/app/lib/navigation", () => ({
  useRouter: () => ({ replace: vi.fn() }),
}));

// Admin gate: visibility-only; force "admin" so the page renders. (The real
// hook probes an admin endpoint; authorization stays server-side regardless.)
vi.mock("../../useIsAdmin", () => ({
  useIsAdmin: () => "admin",
}));

const ROW: LLMProvider = {
  id: "p1",
  name: "anthropic-direct",
  type: "anthropic",
  base_url: "",
  models: ["claude-opus-4-8"],
  enabled: true,
  has_api_key: true,
  context_window_tokens: 200000,
  region: "",
  created_at: 1,
  updated_at: 1,
};

function mockFetch(providers: LLMProvider[]) {
  return vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
    if (!init || init.method === undefined || init.method === "GET") {
      return jsonResponse({ providers });
    }
    return textResponse("{}");
  });
}

afterEach(() => {
  cleanup();
});

describe("ProvidersAdminPage", () => {
  it("lists providers with an honest sub line and no key material", async () => {
    const disabledCatchAll: LLMProvider = {
      id: "p2",
      name: "local-ollama",
      type: "ollama",
      base_url: "http://localhost:11434/v1",
      models: [],
      enabled: false,
      has_api_key: false,
      context_window_tokens: 65536,
      region: "",
      created_at: 1,
      updated_at: 1,
    };
    vi.stubGlobal("fetch", mockFetch([ROW, disabledCatchAll]));
    render(<ProvidersAdminPage />);
    expect(await screen.findByText("anthropic-direct")).toBeInTheDocument();
    expect(screen.getByText("Anthropic · 1 model · 200,000-token context")).toBeInTheDocument();
    expect(
      screen.getByText("Ollama (local) · catch-all (any model) · 65,536-token context · disabled"),
    ).toBeInTheDocument();
    // Keyless is only flagged for types that need a key (ollama doesn't).
    expect(screen.queryByText("No key")).toBeNull();
  });

  it("flags a keyed provider with no stored key", async () => {
    vi.stubGlobal("fetch", mockFetch([{ ...ROW, has_api_key: false }]));
    render(<ProvidersAdminPage />);
    expect(await screen.findByText("No key")).toBeInTheDocument();
  });

  it("flags a row with no declared context window, but never an OpenRouter row", async () => {
    const openrouter: LLMProvider = {
      ...ROW,
      id: "p5",
      name: "openrouter",
      type: "openrouter",
      models: [],
      context_window_tokens: 0,
    };
    vi.stubGlobal("fetch", mockFetch([{ ...ROW, context_window_tokens: 0 }, openrouter]));
    render(<ProvidersAdminPage />);
    expect(await screen.findByText("Anthropic · 1 model")).toBeInTheDocument();
    expect(screen.getAllByText("No context window")).toHaveLength(1);
  });

  it("requires a context window before enabling a non-OpenRouter provider, then sends it", async () => {
    const fetchMock = mockFetch([]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Add provider" }));
    // OpenRouter (the default type) takes its limits from its catalog: no field.
    expect(document.getElementById("providerContextWindow")).toBeNull();
    expect(screen.queryByLabelText(/Context window/)).toBeNull();
    fireEvent.change(screen.getByPlaceholderText("my-provider"), {
      target: { value: "anthropic-direct" },
    });
    fireEvent.change(screen.getByLabelText("Type"), { target: { value: "anthropic" } });
    fireEvent.change(screen.getByPlaceholderText("sk-…"), { target: { value: "sk-ant-x" } });
    fireEvent.change(screen.getByPlaceholderText(/claude-sonnet-4-5/), {
      target: { value: "claude-opus-4-8" },
    });
    const posts = () =>
      fetchMock.mock.calls.filter(([, init]) => init && (init as RequestInit).method === "POST");
    fireEvent.click(screen.getByRole("button", { name: "Create provider" }));
    expect(await screen.findByText(/Anthropic needs its context window/)).toBeInTheDocument();
    expect(posts()).toHaveLength(0);

    const windowInput = screen.getByPlaceholderText("e.g. 200000");
    expect(windowInput).toHaveAttribute("id", "providerContextWindow");
    // Each refusal replaces the previous message, so every step is observed.
    const refuse = async (value: string, message: RegExp) => {
      fireEvent.change(windowInput, { target: { value } });
      fireEvent.click(screen.getByRole("button", { name: "Create provider" }));
      expect(await screen.findByText(message)).toBeInTheDocument();
      expect(posts()).toHaveLength(0);
    };
    await refuse("0", /must be a positive whole number of tokens/);
    await refuse("3000000000", /must be at most/);
    await refuse("200k", /must be a positive whole number of tokens/);

    // Small windows are allowed but warned about, in two tiers, and the
    // warning is announced and tied to the field.
    fireEvent.change(windowInput, { target: { value: "4096" } });
    expect(screen.getByTestId("provider-small-window")).toHaveTextContent(/usually cannot fit/);
    expect(screen.getByRole("status")).toBe(screen.getByTestId("provider-small-window"));
    expect(windowInput).toHaveAttribute("aria-describedby", "providerContextWindowWarning");
    fireEvent.change(windowInput, { target: { value: "40000" } });
    expect(screen.getByTestId("provider-small-window")).toHaveTextContent(/little room is left/);

    fireEvent.change(windowInput, { target: { value: "200000" } });
    fireEvent.click(screen.getByRole("button", { name: "Create provider" }));
    await waitFor(() => expect(posts()).toHaveLength(1));
    const body = JSON.parse(String((posts()[0][1] as RequestInit).body));
    expect(body).toMatchObject({ name: "anthropic-direct", type: "anthropic", context_window_tokens: 200000 });
  });

  it("keeps the declared context window through Disable, Enable and Edit", async () => {
    const puts = (fetchMock: ReturnType<typeof mockFetch>) =>
      fetchMock.mock.calls
        .filter(([, init]) => init && (init as RequestInit).method === "PUT")
        .map(([, init]) => JSON.parse(String((init as RequestInit).body)));

    let fetchMock = mockFetch([ROW]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Disable" }));
    await waitFor(() => expect(puts(fetchMock)).toHaveLength(1));
    expect(puts(fetchMock)[0]).toMatchObject({ enabled: false, context_window_tokens: 200000 });
    cleanup();

    fetchMock = mockFetch([{ ...ROW, enabled: false }]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Enable" }));
    await waitFor(() => expect(puts(fetchMock)).toHaveLength(1));
    expect(puts(fetchMock)[0]).toMatchObject({ enabled: true, context_window_tokens: 200000 });
    cleanup();

    fetchMock = mockFetch([ROW]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
    expect(document.getElementById("providerContextWindow")).toHaveValue("200000");
    fireEvent.change(screen.getByPlaceholderText(/claude-sonnet-4-5/), {
      target: { value: "claude-opus-4-8\nclaude-sonnet-4-6" },
    });
    fireEvent.click(screen.getByTestId("provider-save"));
    await waitFor(() => expect(puts(fetchMock)).toHaveLength(1));
    expect(puts(fetchMock)[0]).toMatchObject({
      models: ["claude-opus-4-8", "claude-sonnet-4-6"],
      context_window_tokens: 200000,
    });
  });

  it("opens the edit form on the field instead of enabling a row with no context window", async () => {
    const fetchMock = mockFetch([{ ...ROW, enabled: false, context_window_tokens: 0 }]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Enable" }));
    expect(await screen.findByText(/Set anthropic-direct's context window/)).toBeInTheDocument();
    const input = document.getElementById("providerContextWindow");
    expect(input).toHaveValue("");
    expect(document.activeElement).toBe(input);
    expect(screen.getByLabelText("Enabled")).toBeChecked();
    expect(fetchMock.mock.calls.filter(([, init]) => init && (init as RequestInit).method === "PUT")).toHaveLength(0);
  });

  it("will not save an enabled pre-082 row from Edit until it has a window", async () => {
    const fetchMock = mockFetch([{ ...ROW, context_window_tokens: 0 }]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
    fireEvent.click(screen.getByTestId("provider-save"));
    expect(await screen.findByText(/Anthropic needs its context window/)).toBeInTheDocument();
    expect(fetchMock.mock.calls.filter(([, init]) => init && (init as RequestInit).method === "PUT")).toHaveLength(0);
  });

  it("clears a new row's window on a type change and hides it for OpenRouter", async () => {
    const fetchMock = mockFetch([]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Add provider" }));
    fireEvent.change(screen.getByLabelText("Type"), { target: { value: "anthropic" } });
    fireEvent.change(document.getElementById("providerContextWindow")!, { target: { value: "200000" } });
    fireEvent.change(screen.getByLabelText("Type"), { target: { value: "ollama" } });
    expect(document.getElementById("providerContextWindow")).toHaveValue("");
    expect(screen.getByPlaceholderText("the server's num_ctx, e.g. 65536")).toBeInTheDocument();
    fireEvent.change(document.getElementById("providerContextWindow")!, { target: { value: "65536" } });
    fireEvent.change(screen.getByLabelText("Type"), { target: { value: "openrouter" } });
    expect(document.getElementById("providerContextWindow")).toBeNull();
    fireEvent.change(screen.getByPlaceholderText("my-provider"), { target: { value: "or-team" } });
    fireEvent.change(screen.getByPlaceholderText("sk-…"), { target: { value: "sk-or-x" } });
    fireEvent.change(screen.getByPlaceholderText(/claude-sonnet-4-5/), { target: { value: "x/y" } });
    fireEvent.click(screen.getByRole("button", { name: "Create provider" }));
    await waitFor(() => {
      const post = fetchMock.mock.calls.find(([, init]) => init && (init as RequestInit).method === "POST");
      expect(post).toBeTruthy();
      expect(JSON.parse(String((post![1] as RequestInit).body))).toMatchObject({
        type: "openrouter",
        context_window_tokens: 0,
      });
    });
  });

  it("validates the draft before any mutation request", async () => {
    const fetchMock = mockFetch([]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Add provider" }));
    fireEvent.change(screen.getByPlaceholderText("my-provider"), {
      target: { value: "Bad/Name" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Create provider" }));
    expect(await screen.findByText(/lowercase slug/)).toBeInTheDocument();
    // Only the initial GET fired — no POST for an invalid draft.
    expect(fetchMock.mock.calls.filter(([, init]) => init && (init as RequestInit).method === "POST")).toHaveLength(0);
  });

  it("labels the OpenAI-compatible and Vercel types and flags a keyless Vercel row", async () => {
    const compat: LLMProvider = {
      ...ROW,
      id: "p3",
      name: "vllm",
      type: "openaicompat",
      base_url: "http://gpu-box:8000/v1",
      models: [],
      has_api_key: false,
      context_window_tokens: 131072,
    };
    const gateway: LLMProvider = {
      ...ROW,
      id: "p4",
      name: "gateway",
      type: "vercel",
      models: ["anthropic/claude-opus-4.8"],
      has_api_key: false,
    };
    vi.stubGlobal("fetch", mockFetch([compat, gateway]));
    render(<ProvidersAdminPage />);
    expect(
      await screen.findByText("OpenAI-compatible · catch-all (any model) · 131,072-token context"),
    ).toBeInTheDocument();
    expect(screen.getByText("Vercel AI Gateway · 1 model · 200,000-token context")).toBeInTheDocument();
    // The key is optional for openaicompat, required for vercel: one badge.
    expect(screen.getAllByText("No key")).toHaveLength(1);
  });

  it("asks for a Base URL before creating an OpenAI-compatible provider, then sends no key", async () => {
    const fetchMock = mockFetch([]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Add provider" }));
    fireEvent.change(screen.getByPlaceholderText("my-provider"), {
      target: { value: "vllm" },
    });
    fireEvent.change(screen.getByLabelText("Type"), { target: { value: "openaicompat" } });
    expect(screen.getByLabelText("Base URL")).toBeInTheDocument();
    expect(screen.getByLabelText("API key (optional)")).toBeInTheDocument();
    fireEvent.change(screen.getByPlaceholderText(/claude-sonnet-4-5/), {
      target: { value: "qwen3-coder" },
    });
    const posts = () =>
      fetchMock.mock.calls.filter(([, init]) => init && (init as RequestInit).method === "POST");
    fireEvent.click(screen.getByRole("button", { name: "Create provider" }));
    expect(await screen.findByText("OpenAI-compatible needs a Base URL.")).toBeInTheDocument();
    expect(posts()).toHaveLength(0);

    fireEvent.change(screen.getByLabelText("Base URL"), {
      target: { value: "http://gpu-box:8000/v1" },
    });
    fireEvent.change(screen.getByPlaceholderText("the server's limit, e.g. 131072"), {
      target: { value: "131072" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Create provider" }));
    await waitFor(() => expect(posts()).toHaveLength(1));
    const body = JSON.parse(String((posts()[0][1] as RequestInit).body));
    expect(body).toMatchObject({
      name: "vllm",
      type: "openaicompat",
      base_url: "http://gpu-box:8000/v1",
      models: ["qwen3-coder"],
      context_window_tokens: 131072,
      api_key: "",
    });
  });

  it("asks an Azure provider for its endpoint, key and window, then sends all three", async () => {
    const fetchMock = mockFetch([]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Add provider" }));
    fireEvent.change(screen.getByPlaceholderText("my-provider"), { target: { value: "azure-east" } });
    fireEvent.change(screen.getByLabelText("Type"), { target: { value: "azure" } });
    expect(screen.getByText(/list your deployment names as the models/)).toBeInTheDocument();
    expect(screen.getByPlaceholderText("https://your-resource.openai.azure.com")).toBeInTheDocument();
    fireEvent.change(screen.getByPlaceholderText(/claude-sonnet-4-5/), { target: { value: "gpt-5-prod" } });
    const posts = () =>
      fetchMock.mock.calls.filter(([, init]) => init && (init as RequestInit).method === "POST");
    const save = () => fireEvent.click(screen.getByRole("button", { name: "Create provider" }));

    save();
    expect(await screen.findByText("Azure OpenAI needs a Base URL.")).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Base URL"), {
      target: { value: "https://contoso.openai.azure.com" },
    });
    save();
    expect(await screen.findByText("Azure OpenAI needs an API key.")).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("API key"), { target: { value: "az-secret" } });
    save();
    expect(await screen.findByText(/Azure OpenAI needs its context window/)).toBeInTheDocument();
    expect(posts()).toHaveLength(0);

    fireEvent.change(screen.getByPlaceholderText("e.g. 128000"), { target: { value: "400000" } });
    save();
    await waitFor(() => expect(posts()).toHaveLength(1));
    expect(JSON.parse(String((posts()[0][1] as RequestInit).body))).toMatchObject({
      name: "azure-east",
      type: "azure",
      base_url: "https://contoso.openai.azure.com",
      api_key: "az-secret",
      models: ["gpt-5-prod"],
      context_window_tokens: 400000,
    });
  });

  it("asks a Google Gemini provider for its key and window; its Base URL is optional", async () => {
    const fetchMock = mockFetch([]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Add provider" }));
    fireEvent.change(screen.getByPlaceholderText("my-provider"), { target: { value: "gemini" } });
    fireEvent.change(screen.getByLabelText("Type"), { target: { value: "google" } });
    expect(screen.getByText(/Don't name it google/)).toBeInTheDocument();
    expect(screen.getByLabelText("Base URL (optional)")).toBeInTheDocument();
    fireEvent.change(screen.getByPlaceholderText(/claude-sonnet-4-5/), { target: { value: "gemini-2.5-pro" } });
    const posts = () =>
      fetchMock.mock.calls.filter(([, init]) => init && (init as RequestInit).method === "POST");
    const save = () => fireEvent.click(screen.getByRole("button", { name: "Create provider" }));

    save();
    expect(await screen.findByText("Google Gemini needs an API key.")).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("API key"), { target: { value: "gemini-secret" } });
    save();
    expect(await screen.findByText(/Google Gemini needs its context window/)).toBeInTheDocument();
    expect(posts()).toHaveLength(0);

    fireEvent.change(screen.getByPlaceholderText("e.g. 1048576"), { target: { value: "1048576" } });
    save();
    await waitFor(() => expect(posts()).toHaveLength(1));
    expect(JSON.parse(String((posts()[0][1] as RequestInit).body))).toMatchObject({
      name: "gemini",
      type: "google",
      base_url: "",
      api_key: "gemini-secret",
      models: ["gemini-2.5-pro"],
      context_window_tokens: 1048576,
    });
  });

  it("asks an Amazon Bedrock provider for a Region name and an origin-only Base URL, then sends the Region", async () => {
    const fetchMock = mockFetch([]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Add provider" }));
    fireEvent.change(screen.getByPlaceholderText("my-provider"), { target: { value: "aws" } });
    const regionLabel = "Region (the AWS Region the key was made in)";
    expect(screen.queryByLabelText(regionLabel)).toBeNull();
    fireEvent.change(screen.getByLabelText("Type"), { target: { value: "bedrock" } });
    expect(screen.getByText(/Claude models on Amazon Bedrock/)).toBeInTheDocument();
    fireEvent.change(screen.getByPlaceholderText(/claude-sonnet-4-5/), {
      target: { value: "us.anthropic.claude-sonnet-4-5-20250929-v1:0" },
    });
    fireEvent.change(screen.getByLabelText("API key"), { target: { value: "bedrock-secret" } });
    fireEvent.change(screen.getByPlaceholderText("e.g. 200000"), { target: { value: "200000" } });
    const posts = () =>
      fetchMock.mock.calls.filter(([, init]) => init && (init as RequestInit).method === "POST");
    const save = () => fireEvent.click(screen.getByRole("button", { name: "Create provider" }));

    fireEvent.change(screen.getByLabelText(regionLabel), { target: { value: "eu-west-1.example.com" } });
    save();
    expect(await screen.findByText("Region must be an AWS Region name, such as us-east-1.")).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText(regionLabel), { target: { value: "cn-north-1" } });
    save();
    expect(await screen.findByText(/A China or ISO Region's endpoints are not under amazonaws.com/)).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText(regionLabel), { target: { value: " eu-west-1 " } });
    for (const base of ["https://gateway.example.com/bedrock", "https://gateway.example.com?", "https://u:p@gateway.example.com"]) {
      fireEvent.change(screen.getByLabelText("Base URL (optional)"), { target: { value: base } });
      save();
      expect(await screen.findByText(/A Bedrock Base URL is an endpoint's origin with no path/)).toBeInTheDocument();
    }
    expect(posts()).toHaveLength(0);

    fireEvent.change(screen.getByLabelText("Base URL (optional)"), { target: { value: "" } });
    save();
    await waitFor(() => expect(posts()).toHaveLength(1));
    expect(JSON.parse(String((posts()[0][1] as RequestInit).body))).toMatchObject({
      name: "aws",
      type: "bedrock",
      base_url: "",
      api_key: "bedrock-secret",
      region: "eu-west-1",
      models: ["us.anthropic.claude-sonnet-4-5-20250929-v1:0"],
      context_window_tokens: 200000,
    });
  });

  it("sends no region for a type without one, even after one was typed for Bedrock", async () => {
    const fetchMock = mockFetch([]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Add provider" }));
    fireEvent.change(screen.getByPlaceholderText("my-provider"), { target: { value: "gemini" } });
    fireEvent.change(screen.getByLabelText("Type"), { target: { value: "bedrock" } });
    fireEvent.change(screen.getByLabelText("Region (the AWS Region the key was made in)"), {
      target: { value: "eu-west-1" },
    });
    fireEvent.change(screen.getByLabelText("Type"), { target: { value: "google" } });
    expect(screen.queryByLabelText("Region (the AWS Region the key was made in)")).toBeNull();
    fireEvent.change(screen.getByPlaceholderText(/claude-sonnet-4-5/), { target: { value: "gemini-2.5-pro" } });
    fireEvent.change(screen.getByLabelText("API key"), { target: { value: "gemini-secret" } });
    fireEvent.change(screen.getByPlaceholderText("e.g. 1048576"), { target: { value: "1048576" } });
    fireEvent.click(screen.getByRole("button", { name: "Create provider" }));
    const posts = () =>
      fetchMock.mock.calls.filter(([, init]) => init && (init as RequestInit).method === "POST");
    await waitFor(() => expect(posts()).toHaveLength(1));
    expect(JSON.parse(String((posts()[0][1] as RequestInit).body))).toMatchObject({ type: "google", region: "" });
  });

  it("shows a Bedrock row's Region, us-east-1 when it names none, and none behind a Base URL", async () => {
    const bedrock: LLMProvider = { ...ROW, id: "b1", name: "aws", type: "bedrock", region: "eu-west-1" };
    const bedrockDefault: LLMProvider = { ...ROW, id: "b2", name: "aws-default", type: "bedrock", models: [] };
    const bedrockProxy: LLMProvider = {
      ...ROW,
      id: "b3",
      name: "aws-proxy",
      type: "bedrock",
      base_url: "https://bedrock-proxy.example.com",
      region: "eu-west-1",
      enabled: false,
    };
    vi.stubGlobal("fetch", mockFetch([bedrock, bedrockDefault, bedrockProxy]));
    render(<ProvidersAdminPage />);
    expect(
      await screen.findByText("Amazon Bedrock · eu-west-1 · 1 model · 200,000-token context"),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Amazon Bedrock · us-east-1 · catch-all (any model) · 200,000-token context"),
    ).toBeInTheDocument();
    expect(screen.getByText("Amazon Bedrock · 1 model · 200,000-token context · disabled")).toBeInTheDocument();
  });

  it("lets an optional-key row drop its stored key, and only such a row", async () => {
    const compat: LLMProvider = {
      ...ROW,
      id: "p3",
      name: "vllm",
      type: "openaicompat",
      base_url: "http://gpu-box:8000/v1",
      models: ["qwen3-coder"],
      has_api_key: true,
      context_window_tokens: 131072,
    };
    const gateway: LLMProvider = { ...ROW, id: "p4", name: "gateway", type: "vercel", has_api_key: true };
    const fetchMock = mockFetch([compat, gateway]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    const puts = () =>
      fetchMock.mock.calls
        .filter(([, init]) => init && (init as RequestInit).method === "PUT")
        .map(([url, init]) => [url, JSON.parse(String((init as RequestInit).body))]);

    // A keyed type (vercel) has no way to drop its key: it cannot run without one.
    const edits = await screen.findAllByRole("button", { name: "Edit" });
    fireEvent.click(edits[1]);
    expect(document.getElementById("providerClearKey")).toBeNull();

    // Saving an edit leaves the stored key alone unless asked…
    fireEvent.click(screen.getAllByRole("button", { name: "Edit" })[0]);
    fireEvent.click(screen.getByTestId("provider-save"));
    await waitFor(() => expect(puts()).toHaveLength(1));
    expect(puts()[0][1]).not.toHaveProperty("api_key");

    // …and the checkbox sends "" to clear it, with the key field locked.
    fireEvent.click(screen.getAllByRole("button", { name: "Edit" })[0]);
    fireEvent.click(screen.getByLabelText(/Remove the stored key/));
    expect(document.getElementById("providerApiKey")).toBeDisabled();
    fireEvent.click(screen.getByTestId("provider-save"));
    await waitFor(() => expect(puts()).toHaveLength(2));
    expect(puts()[1]).toEqual(["/api/admin/llm-providers/p3", expect.objectContaining({ api_key: "" })]);
  });

  it("creates a provider, sending the key write-only", async () => {
    const fetchMock = mockFetch([]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Add provider" }));
    // Draft-form fields are explicitly label-associated (htmlFor + id).
    expect(screen.getByLabelText("Type")).toHaveAttribute("id", "providerType");
    expect(screen.getByLabelText("Enabled")).toHaveAttribute(
      "id",
      "providerEnabled",
    );
    fireEvent.change(screen.getByPlaceholderText("my-provider"), {
      target: { value: "openrouter-team" },
    });
    fireEvent.change(screen.getByPlaceholderText("sk-…"), {
      target: { value: "sk-or-secret" },
    });
    fireEvent.change(screen.getByPlaceholderText(/claude-sonnet-4-5/), {
      target: { value: "gpt-5.2\n\ngpt-5.2\n" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Create provider" }));
    await waitFor(() => {
      const post = fetchMock.mock.calls.find(
        ([, init]) => init && (init as RequestInit).method === "POST",
      );
      expect(post).toBeTruthy();
      const body = JSON.parse(String((post![1] as RequestInit).body));
      // Key is write-only outbound; models are trimmed of blank lines.
      expect(body).toMatchObject({
        name: "openrouter-team",
        type: "openrouter",
        api_key: "sk-or-secret",
        context_window_tokens: 0,
      });
      expect(body.models).toEqual(["gpt-5.2", "gpt-5.2"]);
    });
  });

  it("runs the connection test and renders the key-free result line", async () => {
    const fetchMock = vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
      if (String(url).endsWith("/test") && init?.method === "POST") {
        return jsonResponse({
            ok: true,
            detail: "connected — 12 models served",
            served_model_count: 12,
            latency_ms: 245,
          });
      }
      return jsonResponse({ providers: [ROW] });
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Test" }));
    const result = await screen.findByTestId(`probe-result-${ROW.id}`);
    expect(result.textContent).toContain("connected — 12 models served");
    expect(result.textContent).toContain("245ms");
  });

  it("requires an inline second click for an enabled catch-all (empty models)", async () => {
    const fetchMock = mockFetch([]);
    vi.stubGlobal("fetch", fetchMock);
    // No native dialog is involved: a window.confirm call would be a regression.
    const confirmSpy = vi.fn().mockReturnValue(true);
    vi.stubGlobal("confirm", confirmSpy);
    render(<ProvidersAdminPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Add provider" }));
    fireEvent.change(screen.getByPlaceholderText("my-provider"), {
      target: { value: "fallback" },
    });
    fireEvent.change(screen.getByPlaceholderText("sk-…"), {
      target: { value: "sk-or-x" },
    });
    const posts = () =>
      fetchMock.mock.calls.filter(([, init]) => init && (init as RequestInit).method === "POST");
    const save = screen.getByTestId("provider-save");
    // First click arms: the warning shows inline, nothing is sent.
    fireEvent.click(save);
    expect(confirmSpy).not.toHaveBeenCalled();
    expect(save).toHaveTextContent("Confirm catch-all");
    expect(screen.getByTestId("provider-catch-all-warning")).toHaveTextContent(/CATCH-ALL/);
    expect(posts()).toHaveLength(0);
    // Escape disarms without submitting, and is used doing so (fireEvent
    // returns false), so a layer beside the page stays for the next one.
    expect(fireEvent.keyDown(save, { key: "Escape" })).toBe(false);
    expect(save).toHaveTextContent("Create provider");
    expect(posts()).toHaveLength(0);
    // Disarmed, there is nothing for it to close.
    expect(fireEvent.keyDown(save, { key: "Escape" })).toBe(true);
    // Arm again and confirm → the POST fires.
    fireEvent.click(save);
    fireEvent.click(save);
    await waitFor(() => expect(posts()).toHaveLength(1));
    expect(confirmSpy).not.toHaveBeenCalled();
  });

  it("replaces the loading line with the error and a working Retry when the load fails", async () => {
    let calls = 0;
    const fetchMock = vi.fn().mockImplementation(async () => {
      calls += 1;
      if (calls === 1) throw new TypeError("Failed to fetch");
      return jsonResponse({ providers: [ROW] });
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    expect(await screen.findByText("Failed to fetch")).toBeInTheDocument();
    // The list never arrived, so "Loading…" would be a lie under the banner.
    expect(screen.queryByText("Loading…")).toBeNull();
    fireEvent.click(screen.getByTestId("providers-retry"));
    expect(await screen.findByText("anthropic-direct")).toBeInTheDocument();
    expect(screen.queryByText("Failed to fetch")).toBeNull();
    expect(screen.queryByTestId("providers-retry")).toBeNull();
  });

  it("removes a provider only after the inline confirm's second click", async () => {
    const fetchMock = mockFetch([ROW]);
    vi.stubGlobal("fetch", fetchMock);
    render(<ProvidersAdminPage />);
    const remove = await screen.findByRole("button", { name: "Remove" });
    // First click arms the button; nothing is deleted yet.
    fireEvent.click(remove);
    expect(remove).toHaveTextContent("Confirm remove");
    expect(fetchMock.mock.calls.filter(([, i]) => i && (i as RequestInit).method === "DELETE")).toHaveLength(0);
    // Second click fires the DELETE (the stored key goes with the row).
    fireEvent.click(remove);
    await waitFor(() => {
      const del = fetchMock.mock.calls.find(([, i]) => i && (i as RequestInit).method === "DELETE");
      expect(del?.[0]).toBe("/api/admin/llm-providers/p1");
    });
  });
});

// FU-67 (QA #2102): the connection test's result line was the server's
// English detail, shown as sent in every language. A probe that read the
// catalog is worded from its counts, each agreeing with its own number; any
// other detail is a known server message, translated, or a library's error
// that stays as sent inside it.
for (const [language, lines] of [
  [
    "es",
    [
      "conectado: sirve 1 modelo",
      "conectado: sirve 12 modelos",
      "conectado: sirve 1 modelo, pero el punto de conexión no informa de 1 modelo de la lista",
      "conectado: sirve 1 modelo, pero el punto de conexión no informa de 2 modelos de la lista",
      "conectado: sirve 12 modelos, pero el punto de conexión no informa de 1 modelo de la lista",
      "conectado: sirve 12 modelos, pero el punto de conexión no informa de 2 modelos de la lista",
      "conectado: clave aceptada",
      "no se puede acceder al punto de conexión: dial tcp: connection refused",
    ],
  ],
  [
    "pt",
    [
      "conectado — disponibiliza 1 modelo",
      "conectado — disponibiliza 12 modelos",
      "conectado — disponibiliza 1 modelo, mas o endpoint não indica 1 modelo da lista",
      "conectado — disponibiliza 1 modelo, mas o endpoint não indica 2 modelos da lista",
      "conectado — disponibiliza 12 modelos, mas o endpoint não indica 1 modelo da lista",
      "conectado — disponibiliza 12 modelos, mas o endpoint não indica 2 modelos da lista",
      "conectado — chave aceita",
      "não é possível acessar o endpoint: dial tcp: connection refused",
    ],
  ],
] as const) {
  it(`${language}: the connection test's result reads in the interface language, at 1 model and more`, async () => {
    window.history.replaceState(null, "", `/?lang=${language}`);
    vi.resetModules();
    const probes = [
      { ok: true, detail: "connected — 1 model served", served_model_count: 1 },
      { ok: true, detail: "connected — 12 models served", served_model_count: 12 },
      { ok: true, detail: "connected — 1 model served, but 1 listed model not reported by the endpoint", served_model_count: 1, missing_models: ["a"] },
      { ok: true, detail: "connected — 1 model served, but 2 listed models not reported by the endpoint", served_model_count: 1, missing_models: ["a", "b"] },
      { ok: true, detail: "connected — 12 models served, but 1 listed model not reported by the endpoint", served_model_count: 12, missing_models: ["a"] },
      { ok: true, detail: "connected — 12 models served, but 2 listed models not reported by the endpoint", served_model_count: 12, missing_models: ["a", "b"] },
      { ok: true, detail: "connected — key accepted" },
      { ok: false, detail: "endpoint unreachable: dial tcp: connection refused" },
    ];
    try {
      const { default: Localized } = await import("./page");
      for (const [i, probe] of probes.entries()) {
        vi.stubGlobal("fetch", vi.fn().mockImplementation(async (url: string, init?: RequestInit) =>
          String(url).endsWith("/test") && init?.method === "POST"
            ? jsonResponse({ ...probe, latency_ms: 5 })
            : jsonResponse({ providers: [ROW] }),
        ));
        render(<Localized />);
        fireEvent.click(await screen.findByRole("button", { name: language === "es" ? "Probar" : "Testar" }));
        const result = await screen.findByTestId(`probe-result-${ROW.id}`);
        expect(result.textContent).toContain(lines[i]);
        expect(result.textContent).not.toContain(probe.detail);
        cleanup();
      }
    } finally {
      cleanup();
      window.history.replaceState(null, "", "/");
      vi.resetModules();
    }
  });
}
