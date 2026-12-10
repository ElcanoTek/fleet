import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import PromptsPage from "./page";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("Settings → Prompts page", () => {
  it("lists workspace and deployment prompts, creates a new prompt, and deletes owned prompts", async () => {
    const prompts = [
      {
        id: "p-1",
        name: "Daily Pacing Check",
        description: "Checks deal pacing against target",
        content: "Check deal pacing for all live campaigns.",
        visibility: "workspace",
        read_only: false,
        owned_by_caller: true,
      },
      {
        id: "git-1",
        name: "Weekly Revenue Audit",
        description: "Bundled deployment audit prompt",
        content: "name: Weekly Revenue Audit\nfields:\n  - {key: partner, label: Partner, type: text, required: true}\npromptTemplate: |-\n  Audit revenue for {partner}.",
        source: "git",
        visibility: "workspace",
        read_only: true,
        owned_by_caller: false,
        path: "prompts/audit.yaml",
        fields: [{ key: "partner", label: "Partner", type: "text", required: true }],
        prompt_template: "Audit revenue for {partner}.",
      },
    ];

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        if (url === "/api/orchestrator/prompts" && method === "GET") {
          return new Response(JSON.stringify(prompts), { status: 200 });
        }
        if (url === "/api/orchestrator/prompts" && method === "POST") {
          const body = JSON.parse(String(init?.body));
          const created = {
            id: "p-2",
            name: body.name,
            description: body.description,
            content: body.content,
            visibility: body.visibility,
            read_only: false,
            owned_by_caller: true,
          };
          prompts.unshift(created);
          return new Response(JSON.stringify(created), { status: 201 });
        }
        if (url === "/api/orchestrator/prompts/p-1" && method === "DELETE") {
          const idx = prompts.findIndex((p) => p.id === "p-1");
          if (idx >= 0) prompts.splice(idx, 1);
          return new Response(null, { status: 204 });
        }
        return new Response("not found", { status: 404 });
      }),
    );

    render(<PromptsPage />);

    expect(await screen.findByText("Daily Pacing Check")).toBeInTheDocument();
    expect(await screen.findByText("Weekly Revenue Audit")).toBeInTheDocument();

    // Cloning a workspace/deployment prompt from the Deployment filter reveals the editor and defaults to private visibility
    fireEvent.click(screen.getByRole("button", { name: "Deployment" }));
    fireEvent.click(screen.getByRole("button", { name: "Clone & customize" }));
    const shareCheckbox = screen.getByRole("checkbox", {
      name: /Share with this workspace/,
    }) as HTMLInputElement;
    expect(shareCheckbox.checked).toBe(false);
    fireEvent.click(screen.getByTestId("new-prompt-toggle"));

    // Clicking "Open in chat" on a form prompt opens the form instead of navigating with raw YAML
    const openButtons = screen.getAllByRole("button", { name: "Open in chat" });
    fireEvent.click(openButtons[1]);
    expect(await screen.findByLabelText(/^Partner/)).toBeInTheDocument();

    // Open New prompt form and create one
    fireEvent.click(screen.getByTestId("new-prompt-toggle"));
    fireEvent.change(screen.getByLabelText("Prompt name"), {
      target: { value: "Margin Alert" },
    });
    fireEvent.change(screen.getByLabelText("Prompt text"), {
      target: { value: "Check margin below 20%." },
    });
    fireEvent.click(screen.getByRole("button", { name: "Create prompt" }));

    expect(await screen.findByText("Margin Alert")).toBeInTheDocument();

    // Delete Daily Pacing Check via two-click InlineConfirmButton
    const deleteButtons = screen.getAllByRole("button", { name: "Delete" });
    fireEvent.click(deleteButtons[1]);
    fireEvent.click(screen.getByRole("button", { name: "Confirm delete" }));
    await waitFor(() =>
      expect(screen.queryByText("Daily Pacing Check")).toBeNull(),
    );
  });

  // #2105 QA: one prompt is open at a time, and the filter hides a whole
  // panel, so a form prompt's half-filled fields were lost to a look at
  // another prompt.
  it("keeps what was typed into a form prompt while another prompt or filter is shown", async () => {
    const prompts = [
      {
        id: "p-1",
        name: "Daily Pacing Check",
        content: "Check deal pacing for all live campaigns.",
        visibility: "workspace",
        read_only: false,
        owned_by_caller: true,
      },
      {
        id: "git-1",
        name: "Weekly Revenue Audit",
        content: "Audit revenue.",
        source: "git",
        visibility: "workspace",
        read_only: true,
        owned_by_caller: false,
        path: "prompts/audit.yaml",
        fields: [{ key: "partner", label: "Partner", type: "text", required: true }],
        prompt_template: "Audit revenue for {partner}.",
      },
    ];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) =>
        String(input) === "/api/orchestrator/prompts"
          ? new Response(JSON.stringify(prompts), { status: 200 })
          : new Response("not found", { status: 404 }),
      ),
    );
    const view = (testId: string) =>
      fireEvent.click(within(screen.getByTestId(testId)).getByRole("button", { name: /^(View|Hide)$/ }));
    const partner = () => screen.getByLabelText(/^Partner/) as HTMLInputElement;

    const { unmount } = render(<PromptsPage />);
    await screen.findByText("Weekly Revenue Audit");
    view("settings-deployment-prompt-row");
    fireEvent.change(partner(), { target: { value: "Acme" } });

    // Another prompt opens in its place, then this one again.
    view("settings-prompt-row");
    expect(screen.queryByLabelText(/^Partner/)).toBeNull();
    view("settings-deployment-prompt-row");
    expect(partner().value).toBe("Acme");

    // A filter that hides the deployment panel, and back.
    fireEvent.click(screen.getByRole("button", { name: "Yours" }));
    expect(screen.queryByLabelText(/^Partner/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "All" }));
    expect(partner().value).toBe("Acme");

    // Leaving the page forgets it.
    unmount();
    render(<PromptsPage />);
    await screen.findByText("Weekly Revenue Audit");
    view("settings-deployment-prompt-row");
    expect(partner().value).toBe("");
  });

  it("hides prompt creation and mutation controls for read-only viewer accounts", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url === "/api/me") {
          return new Response(JSON.stringify({ role: "viewer" }), { status: 200 });
        }
        if (url === "/api/orchestrator/me") {
          return new Response(JSON.stringify({ error: "not_a_member" }), { status: 403 });
        }
        if (url === "/api/orchestrator/prompts") {
          return new Response(
            JSON.stringify([
              {
                id: "git-1",
                name: "Weekly Revenue Audit",
                description: "Bundled deployment audit prompt",
                content: "Run the weekly revenue audit.",
                source: "git",
                visibility: "workspace",
                read_only: true,
                owned_by_caller: false,
              },
            ]),
            { status: 200 },
          );
        }
        return new Response("not found", { status: 404 });
      }),
    );

    render(<PromptsPage />);
    expect(await screen.findByText("Weekly Revenue Audit")).toBeInTheDocument();
    await waitFor(() => {
      expect(screen.queryByTestId("new-prompt-toggle")).toBeNull();
      expect(screen.queryByRole("button", { name: "Clone & customize" })).toBeNull();
    });
    expect(screen.getByRole("button", { name: "Open in chat" })).toBeInTheDocument();
  });
});
