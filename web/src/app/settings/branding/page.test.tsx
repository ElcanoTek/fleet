// Settings → Branding against a stubbed API: what it renders, what Save, Reset
// and a logo upload send, and that a Fleet without demo mode has no such page.

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { __resetClientConfigCacheForTests } from "@/app/lib/useClientConfig";
import BrandingPage from "./page";
import { buttonColors, contrastRatio, PRESETS } from "./palette";

const EMPTY = {
  app_name: "", login_title: "", login_tagline: "", spinner_style: "",
  primary_color: "", accent_color: "", light_bg: "", dark_bg: "",
};
const DEFAULTS = { ...EMPTY, app_name: "Fleet", login_title: "Welcome." };

let state: Record<string, unknown>;
let calls: { method: string; url: string; body: unknown }[];
let status: number;

const reply = (body: unknown, code = 200) =>
  new Response(typeof body === "string" ? body : JSON.stringify(body), { status: code });

beforeEach(() => {
  state = { enabled: true, overrides: EMPTY, defaults: DEFAULTS, has_logo: false, logo_url: "", revision: 0 };
  calls = [];
  status = 200;
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    if (url === "/api/client-config") {
      return reply({ demo_mode: true, branding: { app_name: "Fleet", theme_revision: state.revision } });
    }
    calls.push({ method, url, body: init?.body });
    if (status !== 200) return reply("the logo must be a PNG, JPEG, WebP or SVG image", status);
    const revision = (state.revision as number) + 1;
    if (method === "PUT") state = { ...state, revision, overrides: { ...EMPTY, ...JSON.parse(String(init?.body)) } };
    if (method === "POST") state = { ...state, revision, has_logo: true, logo_url: `/api/brand/logo?v=${revision}` };
    if (method === "DELETE" && url.endsWith("/logo")) state = { ...state, revision, has_logo: false, logo_url: "" };
    else if (method === "DELETE") state = { ...state, revision, has_logo: false, logo_url: "", overrides: EMPTY };
    return reply(state);
  }));
});

afterEach(() => {
  cleanup();
  document.head.querySelectorAll("link").forEach((l) => l.remove());
  vi.unstubAllGlobals();
  __resetClientConfigCacheForTests();
});

const mutations = () => calls.filter((c) => c.method !== "GET");
const pickLogo = (file: File) => fireEvent.change(screen.getByLabelText("Logo file"), { target: { files: [file] } });

describe("Settings → Branding", () => {
  it("previews a draft, saves it and repaints the open page", async () => {
    const theme = document.createElement("link");
    theme.rel = "stylesheet";
    theme.setAttribute("href", "/api/theme");
    document.head.append(theme);
    render(<BrandingPage />);

    const save = await screen.findByRole("button", { name: "Save branding" });
    expect(save).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Crimson" }));
    fireEvent.click(screen.getByRole("button", { name: "Orbit" }));
    fireEvent.change(screen.getByLabelText("App name"), { target: { value: "Globex" } });

    const preview = within(screen.getByTestId("branding-preview"));
    expect(preview.getByText("Globex")).toBeInTheDocument();
    expect(preview.getByText("Sample button")).toHaveStyle({ color: "#ffffff" });
    expect(preview.getByRole("img", { name: "Loading" }).querySelector("[id$='-orbit']")).not.toBeNull();
    expect(mutations()).toEqual([]);

    fireEvent.click(save);
    expect(await screen.findByText(/Branding saved/)).toBeInTheDocument();
    expect(JSON.parse(String(mutations()[0].body))).toEqual({
      ...EMPTY, app_name: "Globex", spinner_style: "orbit", primary_color: "#dc2626", accent_color: "#f43f5e",
    });
    expect(save).toBeDisabled();
    expect(theme.getAttribute("href")).toBe("/api/theme?v=1");
  });

  it("uploads a logo at once and keeps the unsaved draft", async () => {
    render(<BrandingPage />);
    fireEvent.change(await screen.findByLabelText("App name"), { target: { value: "Globex" } });
    pickLogo(new File(["<svg/>"], "logo.svg", { type: "image/svg+xml" }));
    expect(await screen.findByText("Logo updated.")).toBeInTheDocument();
    expect(mutations()[0]).toMatchObject({ method: "POST", url: "/api/demo-branding/logo" });
    expect((mutations()[0].body as FormData).get("file")).toBeInstanceOf(File);
    expect(screen.getByLabelText("App name")).toHaveValue("Globex");
    expect(screen.getByTestId("branding-preview").querySelector("img")).toHaveAttribute("src", "/api/brand/logo?v=1");

    fireEvent.click(screen.getByRole("button", { name: "Remove logo" }));
    expect(await screen.findByText("Logo removed.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Remove logo" })).toBeNull();
  });

  it("accepts a dropped file, and refuses one over 1 MB without sending it", async () => {
    render(<BrandingPage />);
    const drop = await screen.findByTestId("logo-drop");
    fireEvent.drop(drop, { dataTransfer: { files: [new File([new Uint8Array((1 << 20) + 1)], "big.png")] } });
    expect(screen.getByRole("alert")).toHaveTextContent("the logo is larger than 1 MB");
    expect(mutations()).toEqual([]);
    fireEvent.drop(drop, { dataTransfer: { files: [new File(["x"], "ok.png")] } });
    expect(await screen.findByText("Logo updated.")).toBeInTheDocument();
  });

  it("shows why the server refused a logo", async () => {
    render(<BrandingPage />);
    await screen.findByTestId("logo-drop");
    status = 400;
    pickLogo(new File(["x"], "a.txt"));
    expect(await screen.findByRole("alert")).toHaveTextContent("the logo must be a PNG, JPEG, WebP or SVG image");
  });

  it("will not save a half-typed color, and clears one back to the default", async () => {
    render(<BrandingPage />);
    const field = await screen.findByLabelText("Primary color");
    fireEvent.change(field, { target: { value: "#12" } });
    expect(field).toHaveAttribute("aria-invalid", "true");
    const save = screen.getByRole("button", { name: "Save branding" });
    expect(save).toBeDisabled();
    expect(save).toHaveAccessibleDescription("To continue, fix: Primary color");
    fireEvent.click(screen.getByRole("button", { name: "Clear: Primary color" }));
    expect(field).toHaveValue("");
    expect(screen.queryByText(/To continue/)).toBeNull();
    expect(save).not.toHaveAttribute("aria-describedby");
  });

  it("holds the draft's controls while a save is in flight, and loses no edit made during it", async () => {
    render(<BrandingPage />);
    const name = await screen.findByLabelText("App name");
    fireEvent.change(name, { target: { value: "Globex" } });
    const answer = fetch;
    let release = () => {};
    const held = new Promise<void>((resolve) => { release = resolve; });
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (init?.method === "PUT") await held;
      return answer(url, init);
    }));
    fireEvent.click(screen.getByRole("button", { name: "Save branding" }));
    for (const control of [name, screen.getByLabelText("Primary color"), screen.getByRole("button", { name: "Ring" })]) {
      expect(control).toBeDisabled();
    }
    // An edit that gets through all the same is kept as a draft.
    fireEvent.change(name, { target: { value: "Globex Inc" } });
    release();
    await screen.findByText(/Branding saved/);
    await waitFor(() => expect(name).toBeEnabled());
    expect(JSON.parse(String(mutations()[0].body)).app_name).toBe("Globex");
    expect(name).toHaveValue("Globex Inc");
    expect(screen.getByRole("button", { name: "Save branding" })).toBeEnabled();
  });

  it("asks before resetting, then drops the draft too", async () => {
    render(<BrandingPage />);
    fireEvent.change(await screen.findByLabelText("App name"), { target: { value: "Globex" } });
    fireEvent.click(screen.getByRole("button", { name: "Reset to default" }));
    expect(mutations()).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Confirm reset" }));
    expect(await screen.findByText("Branding is back to the default.")).toBeInTheDocument();
    expect(mutations()).toMatchObject([{ method: "DELETE", url: "/api/demo-branding" }]);
    expect(screen.getByLabelText("App name")).toHaveValue("");
  });

  it("is the not-found page where demo mode is off", async () => {
    status = 404;
    render(<BrandingPage />);
    await waitFor(() => expect(screen.queryByText("Loading…")).toBeNull());
    expect(screen.queryByText("Branding")).toBeNull();
    expect(screen.queryByRole("button", { name: "Save branding" })).toBeNull();
  });
});

describe("buttonColors", () => {
  it("keeps the label readable on every preset and on extreme colors", () => {
    for (const primary of [...PRESETS.map((p) => p.primary), "#ffffff", "#000000", "#facc15", "#22d3ee", "#808080"]) {
      const { fill, text } = buttonColors(primary);
      expect(contrastRatio(fill, text), primary).toBeGreaterThanOrEqual(4.5);
    }
    expect(buttonColors("#facc15")).toEqual({ fill: "#facc15", text: "#111827" });
  });
});
