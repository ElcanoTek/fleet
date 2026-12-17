import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useEffect, useRef, useState } from "react";
import { Composer } from "./Composer";

// Focus + Escape behavior of the composer's model picker.
//
// The search field used to be focused by `autoFocus`; the jsx-a11y pass moved
// that onto an effect keyed on the picker being open. Escape is still handled
// on the (now presentational) wrapper around the chip + popover, because it has
// to work from the trigger button AND from the search field. Both are behavior
// a linter change could silently take away, so both are asserted here.

const MODELS = [
  { slug: "vendor/one", name: "Model One" },
  { slug: "vendor/two", name: "Model Two" },
];

// A minimal host that owns the state Composer normally gets from
// ChatExperience — enough for the model picker to open, focus and close.
// `overrides` lets a test hand in a tools roster and spy handlers.
function Host({
  overrides,
}: {
  overrides?: Partial<Parameters<typeof Composer>[0]>;
}) {
  const [prompt, setPrompt] = useState("");
  const [modelPickerOpen, setModelPickerOpen] = useState(false);
  const [modelSearchQuery, setModelSearchQuery] = useState("");
  const [selectedModel, setSelectedModel] = useState("vendor/one");
  const [personaPickerOpen, setPersonaPickerOpen] = useState(false);
  const [mcpPickerOpen, setMcpPickerOpen] = useState(false);
  const promptRef = useRef<HTMLTextAreaElement | null>(null);
  const modelPickerRef = useRef<HTMLDivElement | null>(null);
  const modelInputRef = useRef<HTMLInputElement | null>(null);
  const personaPickerRef = useRef<HTMLDivElement | null>(null);
  const mcpPickerRef = useRef<HTMLDivElement | null>(null);
  // Mirrors ChatExperience's outside-click close for the tools popover
  // (same ref check), so a test can prove a control INSIDE the popover keeps
  // it open and a mousedown outside closes it.
  useEffect(() => {
    const onPointerDown = (event: MouseEvent) => {
      const target = event.target;
      if (!(target instanceof Node)) return;
      if (mcpPickerRef.current?.contains(target)) return;
      if (target instanceof Element && target.closest("[data-seat-menu]")) return;
      setMcpPickerOpen(false);
    };
    window.addEventListener("mousedown", onPointerDown);
    return () => window.removeEventListener("mousedown", onPointerDown);
  }, []);
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const dragCounterRef = useRef(0);
  const activeConversationIdRef = useRef<string | null>(null);
  const abortControllersRef = useRef<Map<string, AbortController>>(new Map());
  const noop = () => {};
  const props = {
    prompt,
    setPrompt,
    promptPlaceholder: "Ask anything",
    promptRef,
    submitPrompt: noop,
    sealed: false,
    isStreaming: false,
    isUploadingAttachments: false,
    isDraggingOver: false,
    setIsDraggingOver: noop,
    dragCounterRef,
    fileInputRef,
    addAttachmentFiles: noop,
    pendingAttachments: [],
    attachmentError: null,
    removePendingAttachment: noop,
    uploadSizeWarning: null,
    spreadsheetNudge: { show: false },
    setSpreadsheetNudgeDismissed: noop,
    personas: ["default"],
    selectedPersona: "default",
    setSelectedPersona: noop,
    personaPickerOpen,
    setPersonaPickerOpen,
    personaPickerRef,
    selectedModel,
    setSelectedModel,
    selectedModelLabel: "Model One",
    selectedModelPrices: null,
    modelError: null,
    modelCatalog: {
      modelPickerOpen,
      setModelPickerOpen,
      modelSearchQuery,
      setModelSearchQuery,
      filteredRankedModels: MODELS,
      isLoadingRankedModels: false,
      isLoadingCatalog: false,
      loadRankedModels: noop,
      loadCatalogModels: noop,
    },
    modelPickerRef,
    modelInputRef,
    skills: [],
    mcpServers: [],
    mcpPickerOpen,
    setMcpPickerOpen,
    mcpPickerRef,
    isLoadingMcpServers: false,
    loadMcpServerCatalog: noop,
    toggleMcpServer: noop,
    setMcpServersEnabled: noop,
    mcpCategories: [],
    appName: "Elcano",
    isAdmin: false,
    setMcpServerAccount: noop,
    activeConversationId: null,
    messages: [],
    contextUsage: null,
    isSummarizing: false,
    compactToastVisible: false,
    setConfirmSummarize: noop,
    activeConversationIdRef,
    abortControllersRef,
    isPendingKey: () => false,
  } as unknown as Parameters<typeof Composer>[0];
  return (
    <>
      <Composer {...props} {...overrides} />
      {/* Mirrors the host's selectedModel so a test can assert what the
          picker committed (or, on a dismiss, left alone). */}
      <span data-testid="host-selected-model">{selectedModel}</span>
    </>
  );
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Composer — model picker focus and Escape", () => {
  it("focuses the search field when the picker opens, and Escape closes it back to the chip", async () => {
    render(<Host />);
    const chip = screen.getByRole("button", { name: /Model One/ });
    expect(screen.queryByRole("combobox", { name: "Model" })).not.toBeInTheDocument();

    fireEvent.click(chip);
    const search = await screen.findByRole("combobox", { name: "Model" });
    // Was autoFocus; now an effect keyed on the picker being open. Same result.
    await waitFor(() => expect(search).toHaveFocus());

    // Escape is delegated to the presentational wrapper so it works from the
    // search field as well as from the chip itself.
    fireEvent.keyDown(search, { key: "Escape" });
    await waitFor(() =>
      expect(screen.queryByRole("combobox", { name: "Model" })).not.toBeInTheDocument(),
    );
    expect(chip).toHaveFocus();
  });
});

// Multi-login seats in the tools popover (#988): a server with labeled seats
// gets a compact Account menu in its row. Choosing from it must reach
// setMcpServerAccount and must NOT flip the row, while the row itself still
// toggles. The default seat reads as the connection's named default, or the
// deployment's name when it has none.
describe("Composer — tools popover seat menu", () => {
  const SEATED = [
    {
      name: "gamma",
      display_name: "Gamma",
      description: "Decks and docs.",
      tools: ["create_deck"],
      tool_count: 1,
      enabled: true,
      accounts: ["personal", "work"],
      default_account: "work",
      remote: true,
    },
    {
      name: "ix",
      display_name: "Index Exchange",
      description: "PMP deals.",
      tools: ["ix_get_deal"],
      tool_count: 1,
      enabled: false,
      accounts: ["OMG_USD", "OMG_GBP"],
    },
    {
      name: "solo",
      description: "No seats.",
      tools: [],
      tool_count: 2,
      enabled: false,
    },
  ];

  it("choosing a seat calls setMcpServerAccount without toggling the row", async () => {
    const toggleMcpServer = vi.fn();
    const setMcpServerAccount = vi.fn();
    render(<Host overrides={{ mcpServers: SEATED, toggleMcpServer, setMcpServerAccount }} />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    // Only servers with seats get a menu.
    expect(screen.queryByTestId("mcp-seat-solo")).not.toBeInTheDocument();
    const trigger = await screen.findByTestId("mcp-seat-gamma");
    expect(trigger).toHaveTextContent("work");

    fireEvent.click(trigger);
    const list = screen.getByRole("listbox", { name: "Account for Gamma" });
    // The named default is listed once, first, marked Default.
    expect(Array.from(list.querySelectorAll('[role="option"]')).map((o) => o.textContent)).toEqual([
      "workDefault",
      "personal",
    ]);
    expect(toggleMcpServer).not.toHaveBeenCalled();
    fireEvent.mouseDown(screen.getByRole("option", { name: /personal/ }));
    fireEvent.click(screen.getByRole("option", { name: /personal/ }));
    // A hosted connection runs as one account per chat: picking replaces.
    expect(setMcpServerAccount).toHaveBeenCalledWith(null, "gamma", ["personal"]);
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(toggleMcpServer).not.toHaveBeenCalled();
    // The popover is still open.
    expect(screen.getByTestId("chat-tools-popover")).toBeInTheDocument();

    // The row's switch is still the toggle it always was.
    fireEvent.click(screen.getByRole("switch", { name: "Gamma" }));
    expect(toggleMcpServer).toHaveBeenCalledWith(null, "gamma");
  });

  // A row the pointer is on is already in view. Scrolling it would move the
  // list under the mouse, and a scroll outside an open account menu closes
  // that menu, so a click on a row's account pill opened the menu and lost it
  // at once. Only the keyboard's highlight is brought into view.
  it("does not scroll a row the pointer makes active, and does for the arrow keys", async () => {
    const proto = Element.prototype as { scrollIntoView?: () => void };
    const had = Object.prototype.hasOwnProperty.call(proto, "scrollIntoView");
    const original = proto.scrollIntoView;
    const scrolled = vi.fn();
    proto.scrollIntoView = scrolled;
    try {
      render(<Host overrides={{ mcpServers: SEATED }} />);
      fireEvent.click(screen.getByRole("button", { name: "Tools" }));
      const row = await screen.findByTestId("chat-tools-row-ix");
      fireEvent.mouseEnter(row);
      // The highlight took, with no scroll.
      await waitFor(() => expect(row.className).toContain("bg-[var(--color-selected-bg)]"));
      expect(scrolled).not.toHaveBeenCalled();

      fireEvent.keyDown(screen.getByRole("textbox", { name: "Search tools" }), { key: "ArrowDown" });
      await waitFor(() => expect(scrolled).toHaveBeenCalledWith({ block: "nearest" }));
    } finally {
      if (had) proto.scrollIntoView = original;
      else delete proto.scrollIntoView;
    }
  });

  it("labels a bundled connector's default seat with the deployment name", async () => {
    render(<Host overrides={{ mcpServers: SEATED }} />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    const trigger = await screen.findByTestId("mcp-seat-ix");
    expect(trigger).toHaveTextContent("Elcano");
    fireEvent.click(trigger);
    expect(
      Array.from(screen.getByRole("listbox").querySelectorAll('[role="option"]')).map((o) => o.textContent),
    ).toEqual(["ElcanoDefault", "OMG_USD", "OMG_GBP"]);
  });

  // The menu opens as a plain switch list: one click on an account switches
  // to it and closes the menu, for a bundled connector as for a hosted one.
  it("a bundled connector's menu switches account with one click", async () => {
    const setMcpServerAccount = vi.fn();
    const toggleMcpServer = vi.fn();
    render(<Host overrides={{ mcpServers: SEATED, toggleMcpServer, setMcpServerAccount }} />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    fireEvent.click(await screen.findByTestId("mcp-seat-ix"));
    const list = screen.getByRole("listbox", { name: "Account for Index Exchange" });
    expect(list).not.toHaveAttribute("aria-multiselectable");
    fireEvent.click(screen.getByRole("option", { name: /OMG_GBP/ }));
    expect(setMcpServerAccount).toHaveBeenCalledWith(null, "ix", ["OMG_GBP"]);
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(toggleMcpServer).not.toHaveBeenCalled();
    // Clicking the account already in use changes nothing.
    fireEvent.click(screen.getByTestId("mcp-seat-ix"));
    fireEvent.click(screen.getByRole("option", { name: /Elcano/ }));
    expect(setMcpServerAccount).toHaveBeenCalledTimes(1);
  });

  // "Use several accounts" turns the list into a checklist that stays open
  // (docs/MULTI-ACCOUNT-CHATS.md). A hosted connection has no such switch.
  it("Use several accounts turns the list into a checklist", async () => {
    const setMcpServerAccount = vi.fn();
    const toggleMcpServer = vi.fn();
    render(<Host overrides={{ mcpServers: SEATED, toggleMcpServer, setMcpServerAccount }} />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    fireEvent.click(await screen.findByTestId("mcp-seat-gamma"));
    expect(screen.queryByRole("switch", { name: "Use several accounts" })).not.toBeInTheDocument();
    fireEvent.keyDown(screen.getByRole("listbox"), { key: "Escape" });

    fireEvent.click(screen.getByTestId("mcp-seat-ix"));
    const several = screen.getByRole("switch", { name: "Use several accounts" });
    expect(several).not.toBeChecked();
    fireEvent.click(several);
    expect(several).toBeChecked();
    const list = screen.getByRole("listbox", { name: "Accounts for Index Exchange" });
    expect(list).toHaveAttribute("aria-multiselectable", "true");

    // The only ticked account cannot be unticked: the switch turns it off.
    const house = screen.getByRole("option", { name: /Elcano/ });
    expect(house).toHaveAttribute("aria-selected", "true");
    expect(house).toHaveAttribute("aria-disabled", "true");
    fireEvent.click(house);
    expect(setMcpServerAccount).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("option", { name: /OMG_GBP/ }));
    expect(setMcpServerAccount).toHaveBeenCalledWith(null, "ix", ["", "OMG_GBP"]);
    expect(screen.getByRole("listbox")).toBeInTheDocument();
    expect(toggleMcpServer).not.toHaveBeenCalled();

    // Closing without ticking a second account forgets the mode: the next
    // opening is a switch list again.
    fireEvent.keyDown(screen.getByRole("listbox"), { key: "Escape" });
    fireEvent.click(screen.getByTestId("mcp-seat-ix"));
    expect(screen.getByRole("switch", { name: "Use several accounts" })).not.toBeChecked();
    expect(screen.getByRole("listbox", { name: "Account for Index Exchange" })).toBeInTheDocument();
  });

  // The mode belongs to one opening of the menu, however that opening ends,
  // and the list does not change kind while it is open.
  it("the several-accounts mode lasts for one opening of the menu", async () => {
    const Stateful = () => {
      const [rows, setRows] = useState(SEATED);
      return (
        <Host
          overrides={{
            mcpServers: rows,
            setMcpServerAccount: (_conv: string | null, name: string, accounts: string[]) =>
              setRows((prev) =>
                prev.map((row) =>
                  row.name === name
                    ? {
                        ...row,
                        account: accounts[0] ?? "",
                        selected_accounts: accounts.length > 1 ? accounts : undefined,
                      }
                    : row,
                ),
              ),
          }}
        />
      );
    };
    render(<Stateful />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    const several = () => screen.getByRole("switch", { name: "Use several accounts" });

    // Dismissed by a click outside: the next opening is the plain list.
    fireEvent.click(await screen.findByTestId("mcp-seat-ix"));
    fireEvent.click(several());
    expect(several()).toBeChecked();
    fireEvent.mouseDown(screen.getByRole("textbox", { name: "Search tools" }));
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    fireEvent.click(screen.getByTestId("mcp-seat-ix"));
    expect(several()).not.toBeChecked();

    // Two accounts, then back to one: still the checklist while the menu is
    // open (and the switch can be turned off again)…
    fireEvent.click(several());
    fireEvent.click(screen.getByRole("option", { name: /OMG_GBP/ }));
    expect(screen.getByTestId("mcp-seat-ix")).toHaveTextContent("Elcano +1");
    fireEvent.click(screen.getByRole("option", { name: /Elcano/ }));
    expect(screen.getByTestId("mcp-seat-ix")).toHaveTextContent("OMG_GBP");
    expect(screen.getByRole("listbox", { name: "Accounts for Index Exchange" })).toBeInTheDocument();
    expect(several()).toBeChecked();
    // …and the plain list on the next opening.
    fireEvent.keyDown(screen.getByRole("listbox"), { key: "Escape" });
    fireEvent.click(screen.getByTestId("mcp-seat-ix"));
    expect(several()).not.toBeChecked();
    expect(screen.getByRole("listbox", { name: "Account for Index Exchange" })).toBeInTheDocument();
  });

  it("the keyboard reaches the several-accounts switch from the list and back", async () => {
    render(<Host overrides={{ mcpServers: SEATED }} />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    fireEvent.click(await screen.findByTestId("mcp-seat-ix"));
    const list = screen.getByRole("listbox");
    fireEvent.keyDown(list, { key: "End" });
    fireEvent.keyDown(list, { key: "ArrowDown" });
    const several = screen.getByRole("switch", { name: "Use several accounts" });
    expect(several).toHaveFocus();
    fireEvent.keyDown(several, { key: "ArrowUp" });
    expect(list).toHaveFocus();
    // Escape on the switch closes the menu and nothing else.
    fireEvent.keyDown(list, { key: "End" });
    fireEvent.keyDown(list, { key: "ArrowDown" });
    fireEvent.keyDown(screen.getByRole("switch", { name: "Use several accounts" }), { key: "Escape" });
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(screen.getByTestId("chat-tools-popover")).toBeInTheDocument();
  });

  it("the pill reads the first account and how many more, and unticking removes one", async () => {
    const setMcpServerAccount = vi.fn();
    const rows = SEATED.map((row) =>
      row.name === "ix" ? { ...row, account: "", selected_accounts: ["", "OMG_USD", "OMG_GBP"] } : row,
    );
    render(<Host overrides={{ mcpServers: rows, setMcpServerAccount }} />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    const trigger = await screen.findByTestId("mcp-seat-ix");
    expect(trigger).toHaveTextContent("Elcano +2");
    expect(trigger).toHaveAccessibleName("Accounts for Index Exchange: Elcano, OMG_USD, OMG_GBP");
    fireEvent.click(trigger);
    // A chat that already runs several accounts opens as the checklist.
    const several = screen.getByRole("switch", { name: "Use several accounts" });
    expect(several).toBeChecked();
    expect(several).not.toHaveAttribute("aria-disabled");
    expect(
      screen.getAllByRole("option").filter((o) => o.getAttribute("aria-selected") === "true"),
    ).toHaveLength(3);
    fireEvent.click(screen.getByRole("option", { name: /Elcano/ }));
    expect(setMcpServerAccount).toHaveBeenCalledWith(null, "ix", ["OMG_USD", "OMG_GBP"]);
    // The switch is never locked: turning it off goes back to one account,
    // the first, which is the one the pill names.
    fireEvent.click(several);
    expect(setMcpServerAccount).toHaveBeenLastCalledWith(null, "ix", [""]);
  });

  // The server stores the user's default by name when a list holds it. The
  // menu lists that account once, as its default row, which must read as
  // ticked and untick the name.
  it("a default account chosen by name is the default row", async () => {
    const setMcpServerAccount = vi.fn();
    const rows = SEATED.map((row) =>
      row.name === "ix"
        ? { ...row, default_account: "OMG_USD", account: "OMG_USD", selected_accounts: ["OMG_USD", "OMG_GBP"] }
        : row,
    );
    render(<Host overrides={{ mcpServers: rows, setMcpServerAccount }} />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    const trigger = await screen.findByTestId("mcp-seat-ix");
    expect(trigger).toHaveTextContent("OMG_USD +1");
    fireEvent.click(trigger);
    const options = screen.getAllByRole("option");
    expect(options.map((o) => [o.textContent, o.getAttribute("aria-selected")])).toEqual([
      ["OMG_USDDefault", "true"],
      ["OMG_GBP", "true"],
    ]);
    fireEvent.click(options[0]);
    expect(setMcpServerAccount).toHaveBeenCalledWith(null, "ix", ["OMG_GBP"]);
  });

  it("stops offering accounts at the cap", async () => {
    const setMcpServerAccount = vi.fn();
    const accounts = ["a", "b", "c", "d", "e", "f", "g"];
    const rows = SEATED.map((row) =>
      row.name === "ix"
        ? { ...row, accounts, account: "a", selected_accounts: accounts.slice(0, 6) }
        : row,
    );
    render(<Host overrides={{ mcpServers: rows, setMcpServerAccount }} />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    fireEvent.click(await screen.findByTestId("mcp-seat-ix"));
    const seventh = screen.getByRole("option", { name: "g" });
    expect(seventh).toHaveAttribute("aria-disabled", "true");
    fireEvent.click(seventh);
    expect(setMcpServerAccount).not.toHaveBeenCalled();
    expect(screen.getByText("Up to 6 accounts at once.")).toBeInTheDocument();
  });

  it("Escape in the seat menu closes only the menu", async () => {
    render(<Host overrides={{ mcpServers: SEATED }} />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    fireEvent.click(await screen.findByTestId("mcp-seat-ix"));
    const list = screen.getByRole("listbox");
    fireEvent.keyDown(list, { key: "Escape" });
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(screen.getByTestId("chat-tools-popover")).toBeInTheDocument();
  });
});

// "All on" / "All off" in the tools popover: scoped to the toggleable rows
// shown, never touching always-on rows, and never offered when there is
// nothing to flip. The visible text IS the accessible name (WCAG 2.5.3): no
// aria-label restates it.
describe("Composer — all connectors on / off", () => {
  const ROWS = [
    {
      name: "email",
      display_name: "Email",
      description: "",
      tools: [],
      tool_count: 3,
      enabled: true,
      always_on: true,
    },
    { name: "gamma", description: "", tools: [], tool_count: 2, enabled: true },
    { name: "xandr", description: "", tools: [], tool_count: 5, enabled: false },
  ];
  const allOn = () => screen.getByRole("button", { name: "All on" });
  const allOff = () => screen.getByRole("button", { name: "All off" });

  it("offers both actions, shows the on count, and sends the toggleable rows", () => {
    const setMcpServersEnabled = vi.fn();
    render(<Host overrides={{ mcpServers: ROWS, setMcpServersEnabled }} />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    // Always-on counts as on.
    expect(screen.getByTestId("chat-mcp-all-actions")).toHaveTextContent("2 on");
    expect(allOn()).not.toHaveAttribute("aria-disabled");
    expect(allOff()).not.toHaveAttribute("aria-disabled");
    fireEvent.click(allOn());
    expect(setMcpServersEnabled).toHaveBeenCalledWith(null, expect.arrayContaining(["gamma", "xandr"]), true);
    fireEvent.click(allOff());
    expect(setMcpServersEnabled).toHaveBeenLastCalledWith(null, expect.arrayContaining(["gamma", "xandr"]), false);
    expect(setMcpServersEnabled.mock.calls[0][1]).toHaveLength(2);
    expect(setMcpServersEnabled).toHaveBeenCalledTimes(2);
  });

  it("marks the action that would change nothing aria-disabled and ignores its click", () => {
    const setMcpServersEnabled = vi.fn();
    const everyOn = ROWS.map((r) => (r.always_on ? r : { ...r, enabled: true }));
    const { unmount } = render(<Host overrides={{ mcpServers: everyOn, setMcpServersEnabled }} />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    expect(allOn()).toHaveAttribute("aria-disabled", "true");
    expect(allOff()).not.toHaveAttribute("aria-disabled");
    fireEvent.click(allOn());
    expect(setMcpServersEnabled).not.toHaveBeenCalled();
    unmount();

    const everyOff = ROWS.map((r) => (r.always_on ? r : { ...r, enabled: false }));
    render(<Host overrides={{ mcpServers: everyOff, setMcpServersEnabled }} />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    expect(allOn()).not.toHaveAttribute("aria-disabled");
    expect(allOff()).toHaveAttribute("aria-disabled", "true");
    fireEvent.click(allOff());
    expect(setMcpServersEnabled).not.toHaveBeenCalled();
  });

  it("keeps a no-op action focusable so Escape still closes the popover and returns focus", () => {
    const everyOn = ROWS.map((r) => (r.always_on ? r : { ...r, enabled: true }));
    render(<Host overrides={{ mcpServers: everyOn }} />);
    const trigger = screen.getByRole("button", { name: "Tools" });
    fireEvent.click(trigger);
    const button = allOn();
    expect(button).toHaveAttribute("aria-disabled", "true");
    button.focus();
    expect(document.activeElement).toBe(button);
    fireEvent.keyDown(button, { key: "Escape" });
    expect(screen.queryByTestId("chat-tools-popover")).not.toBeInTheDocument();
    expect(document.activeElement).toBe(trigger);
  });

  it("stays open on a mousedown inside the bar and closes on one outside", () => {
    render(<Host overrides={{ mcpServers: ROWS }} />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    fireEvent.mouseDown(allOff());
    expect(screen.getByTestId("chat-tools-popover")).toBeInTheDocument();
    fireEvent.mouseDown(document.body);
    expect(screen.queryByTestId("chat-tools-popover")).not.toBeInTheDocument();
  });

  it("is not offered when every row is always-on", () => {
    render(<Host overrides={{ mcpServers: ROWS.filter((r) => r.always_on) }} />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    expect(screen.getByTestId("chat-mcp-always-on-email")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "All on" })).not.toBeInTheDocument();
  });
});

// The redesigned popover: search pinned and focused, the "On" section first,
// static category headings, ranked search, dimmed needs-setup rows, and
// Escape that clears before it closes.
describe("Composer — tools popover search and grouping", () => {
  const CATS = [
    { id: "ssps", name: "SSPs" },
    { id: "deal-management", name: "Deal Management" },
    { id: "misc", name: "Misc Tools" },
  ];
  const ROWS = [
    {
      name: "ix",
      display_name: "Index Exchange",
      description: "Create and edit PMP deals.",
      tools: ["ix_get_deal", "ix_clone_deal"],
      tool_count: 2,
      enabled: true,
      category: "ssps",
    },
    {
      name: "magnite",
      display_name: "Magnite",
      description: "Streaming and DV+ deals.",
      tools: ["mg_get_deal"],
      tool_count: 1,
      enabled: false,
      category: "ssps",
    },
    {
      name: "dealsheet",
      display_name: "Deal Sheet",
      description: "Branded XLSX deal sheets.",
      tools: [],
      tool_count: 12,
      enabled: true,
      always_on: true,
      category: "deal-management",
    },
    {
      name: "bq",
      display_name: "BigQuery Reporting",
      description: "Query the reporting warehouse.",
      tools: ["bq_query"],
      tool_count: 1,
      enabled: false,
      category: "misc",
      status: "needs_setup" as const,
    },
  ];

  const open = (overrides = {}) => {
    render(<Host overrides={{ mcpServers: ROWS, mcpCategories: CATS, ...overrides }} />);
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    return screen.getByRole("textbox", { name: "Search tools" });
  };
  const groups = () => screen.getAllByRole("group").map((g) => g.getAttribute("aria-label"));

  it("focuses search, pins the On section, then static headings, hiding needs-setup", async () => {
    const search = open();
    await waitFor(() => expect(search).toHaveFocus());
    expect(groups()).toEqual(["On", "SSPs"]);
    expect(screen.getByTestId("chat-tools-row-ix")).toBeInTheDocument();
    expect(screen.queryByTestId("chat-tools-row-bq")).not.toBeInTheDocument();
  });

  it("the badge counts always-on and holds while open", () => {
    const toggleMcpServer = vi.fn();
    render(<Host overrides={{ mcpServers: ROWS, mcpCategories: CATS, toggleMcpServer }} />);
    expect(screen.getByTestId("chat-tools-badge")).toHaveTextContent("2");
    expect(screen.getByRole("button", { name: "Tools" })).toHaveAttribute("data-tip-top", "Tools, 2 on");
    // Open, the tooltip would sit over the menu (and stick after a tap).
    fireEvent.click(screen.getByRole("button", { name: "Tools" }));
    expect(screen.getByRole("button", { name: "Tools" })).not.toHaveAttribute("data-tip-top");
  });

  it("search reveals needs-setup dimmed with member copy, and shows inner tool hits", () => {
    const search = open();
    fireEvent.change(search, { target: { value: "bigquery" } });
    expect(screen.getByTestId("chat-tools-row-bq")).toHaveTextContent("Needs admin setup");
    expect(screen.queryByRole("switch", { name: "BigQuery Reporting" })).not.toBeInTheDocument();

    fireEvent.change(search, { target: { value: "clone" } });
    expect(screen.getByTestId("chat-tools-row-ix")).toHaveTextContent("↳ ix_clone_deal");
    expect(screen.getByTestId("chat-mcp-all-actions")).toHaveTextContent("1 result · 2 on");
    expect(screen.getByRole("button", { name: "Turn it on" })).toHaveAttribute("title", "Applies to 1 connection shown");
  });

  it("admins get Set up › which opens the library on that connection", () => {
    const search = open({ isAdmin: true });
    fireEvent.change(search, { target: { value: "bigquery" } });
    fireEvent.click(screen.getByRole("button", { name: /Set up/ }));
    expect(screen.queryByTestId("chat-tools-popover")).not.toBeInTheDocument();
    const detail = screen.getByTestId("chat-tools-library-detail");
    expect(detail).toHaveTextContent("BigQuery Reporting");
    expect(detail).toHaveTextContent("Needs setup before it can be used.");
    expect(screen.getByRole("link", { name: /Set up in Settings/ })).toHaveAttribute(
      "href",
      "/settings/connections#connector-bq",
    );
  });

  it("arrow keys move the active row and Enter toggles it", () => {
    const toggleMcpServer = vi.fn();
    const search = open({ toggleMcpServer });
    fireEvent.change(search, { target: { value: "magn" } });
    fireEvent.keyDown(search, { key: "Enter" });
    expect(toggleMcpServer).toHaveBeenCalledWith(null, "magnite");
  });

  it("Escape clears the search first, then closes", () => {
    const search = open();
    fireEvent.change(search, { target: { value: "ix" } });
    fireEvent.keyDown(search, { key: "Escape" });
    expect(search).toHaveValue("");
    expect(screen.getByTestId("chat-tools-popover")).toBeInTheDocument();
    fireEvent.keyDown(search, { key: "Escape" });
    expect(screen.queryByTestId("chat-tools-popover")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Tools" })).toHaveFocus();
  });

  it("no results offers the library and clear search", () => {
    const search = open();
    fireEvent.change(search, { target: { value: "xyz" } });
    expect(screen.getByText("No tools match ‘xyz’")).toBeInTheDocument();
    fireEvent.click(screen.getByText("Clear search"));
    expect(search).toHaveValue("");
  });

  it("the library counts every connection and filters by status", () => {
    open({ isAdmin: true });
    fireEvent.click(screen.getByRole("button", { name: "Open library" }));
    const library = screen.getByTestId("chat-tools-library");
    expect(library).toHaveTextContent("2 of 4 on");
    expect(screen.getByRole("link", { name: /Manage connections in Settings/ })).toBeInTheDocument();
    fireEvent.click(within(screen.getByRole("navigation", { name: "Status" })).getByRole("button", { name: /Needs setup/ }));
    expect(screen.getByTestId("chat-tools-library-row-bq")).toBeInTheDocument();
    expect(screen.queryByTestId("chat-tools-library-row-ix")).not.toBeInTheDocument();
  });

  it("members do not see the admin Settings link in the library", () => {
    open();
    fireEvent.click(screen.getByRole("button", { name: "Open library" }));
    expect(screen.queryByRole("link", { name: /Manage connections in Settings/ })).not.toBeInTheDocument();
  });
});

describe("Composer — per-chat Auto-approve toggle", () => {
  it("renders the Auto-approve toggle with aria-pressed and remains clickable while streaming", () => {
    const toggleAutoApprove = vi.fn();
    render(
      <Host
        overrides={{
          isAutoApprove: true,
          toggleAutoApprove,
          isStreaming: true,
        }}
      />,
    );
    const btn = screen.getByRole("button", {
      name: /Auto-approve tools in this chat is on/,
    });
    expect(btn).toHaveAttribute("aria-pressed", "true");
    expect(btn).not.toBeDisabled();
    fireEvent.click(btn);
    expect(toggleAutoApprove).toHaveBeenCalledTimes(1);
  });

  it("renders the three-level approval mode selector and amber Autonomous badge", () => {
    const onChangeApprovalMode = vi.fn();
    render(
      <Host
        overrides={{
          approvalMode: "autonomous",
          isAutoApprove: true,
          onChangeApprovalMode,
        }}
      />,
    );
    const badge = screen.getByTestId("composer-autonomous-indicator");
    expect(badge).toHaveAttribute("aria-pressed", "true");
    expect(badge).toHaveTextContent("Autonomous");
    fireEvent.click(badge);
    expect(onChangeApprovalMode).toHaveBeenCalledWith("manual");

    fireEvent.click(screen.getByTestId("composer-more-button"));
    const menu = screen.getByTestId("composer-more-popover");
    const group = within(menu).getByTestId("composer-approval-mode-group");
    expect(group.className).toContain("linear-gradient");
    const autoRadio = within(menu).getByTestId("composer-approval-mode-auto");
    const autonomousRadio = within(menu).getByTestId(
      "composer-approval-mode-autonomous",
    );
    expect(autonomousRadio).toHaveAttribute("aria-checked", "true");
    expect(autonomousRadio.className).toContain("linear-gradient");
    fireEvent.click(autoRadio);
    expect(onChangeApprovalMode).toHaveBeenCalledWith("auto");

    const infoBtn = within(menu).getByTestId("composer-approval-mode-info");
    expect(infoBtn).toHaveAttribute("title", "More info");
    // It is one of the menu's items, so the arrow keys reach it.
    expect(infoBtn).toHaveAttribute("role", "menuitem");
    within(menu).getByTestId("composer-approval-mode-manual").focus();
    fireEvent.keyDown(menu, { key: "ArrowUp" });
    expect(infoBtn).toHaveFocus();
    fireEvent.click(infoBtn);
    const infoModal = screen.getByTestId("approval-modes-info-modal");
    expect(infoModal).toHaveTextContent("Approval modes");
    expect(infoModal).toHaveTextContent("Manual");
    expect(infoModal).toHaveTextContent("Auto-approve");
    expect(infoModal).toHaveTextContent("Autonomous");
    expect(infoModal).toHaveTextContent("destructive storage or permission changes");
    fireEvent.click(screen.getByTestId("approval-modes-info-close"));
    expect(screen.queryByTestId("approval-modes-info-modal")).toBeNull();
    expect(document.activeElement).toBe(screen.getByTestId("composer-more-button"));
  });

  it("closes More options and preserves focus on the More trigger when switching into Autonomous", () => {
    const onChangeApprovalMode = vi.fn();
    render(
      <Host
        overrides={{
          approvalMode: "manual",
          isAutoApprove: false,
          onChangeApprovalMode,
        }}
      />,
    );
    const moreBtn = screen.getByTestId("composer-more-button");
    fireEvent.click(moreBtn);
    const menu = screen.getByTestId("composer-more-popover");
    fireEvent.click(within(menu).getByTestId("composer-approval-mode-autonomous"));
    expect(screen.queryByTestId("composer-more-popover")).toBeNull();
    expect(onChangeApprovalMode).toHaveBeenCalledWith("autonomous");
    expect(document.activeElement).toBe(moreBtn);
  });
});

// User personas (docs/USER-PERSONAS.md): the persona menu groups the user's
// own personas above the workspace ones, names them by display name, selects
// them by their "user:<name>" ref, and links to Settings → Personas.
describe("Composer — persona picker with user personas", () => {
  it("groups Yours and Workspace and selects a user persona by ref", () => {
    const setSelectedPersona = vi.fn();
    render(
      <Host
        overrides={{
          personas: ["assistant", "trader"],
          selectedPersona: "user:my-twin",
          setSelectedPersona,
          userPersonas: [
            {
              ref: "user:my-twin",
              name: "my-twin",
              display_name: "My Twin",
              description: "",
              kind: "twin",
              autonomy: "advise",
            },
          ],
        }}
      />,
    );
    const trigger = screen.getByRole("button", { name: "Persona — My Twin" });
    fireEvent.click(trigger);
    const listbox = screen.getByRole("listbox", { name: "Persona" });
    const yours = within(listbox).getByRole("group", { name: "Your personas" });
    const mine = within(yours).getByRole("option", { name: /My Twin/ });
    expect(mine).toHaveAttribute("aria-selected", "true");
    expect(within(mine).getByText("Digital twin · suggests actions")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Manage your personas/ })).toHaveAttribute(
      "href",
      "/settings/personas",
    );
    const workspace = within(listbox).getByRole("group", { name: "Workspace personas" });
    fireEvent.click(within(workspace).getByRole("option", { name: "Trader" }));
    expect(setSelectedPersona).toHaveBeenCalledWith("trader");
  });

  it("without user personas lists the workspace roster flat and invites creating one", () => {
    render(<Host overrides={{ personas: ["assistant"], selectedPersona: "assistant" }} />);
    fireEvent.click(screen.getByRole("button", { name: "More options" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Persona — Assistant" }));
    expect(screen.queryByRole("group", { name: "Your personas" })).toBeNull();
    expect(screen.getByRole("option", { name: "Assistant" })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("link", { name: /Create your own persona/ })).toBeInTheDocument();
  });

  it("keeps Persona visible but disabled in More options once a conversation has messages, and keeps it enabled on an empty materialized chat", () => {
    const setSelectedPersona = vi.fn();
    const { rerender } = render(
      <Host
        overrides={{
          activeConversationId: "conv-existing",
          messages: [
            { id: 1, role: "user", content: "Hello", state: "done" },
            { id: 2, role: "assistant", content: "Hi there!", state: "done" },
          ],
          personas: ["assistant", "trader"],
          selectedPersona: "assistant",
          setSelectedPersona,
        }}
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: "More options" }));
    const lockedPersonaItem = screen.getByRole("menuitem", {
      name: "Persona — Assistant (personas can only be changed in a new chat)",
    });
    expect(lockedPersonaItem).toBeDisabled();
    expect(
      within(lockedPersonaItem).getByText("Personas can only be changed in a new chat"),
    ).toBeInTheDocument();
    fireEvent.click(lockedPersonaItem);
    expect(screen.queryByRole("listbox", { name: "Persona" })).toBeNull();

    // When a conversation row exists in the sidebar but has 0 messages yet
    // (e.g., created via Project "New chat" or opening Share before sending),
    // the persona selector remains enabled so the user can still switch.
    rerender(
      <Host
        overrides={{
          activeConversationId: "conv-empty",
          messages: [],
          personas: ["assistant", "trader"],
          selectedPersona: "assistant",
          setSelectedPersona,
        }}
      />,
    );
    const unlockedPersonaItem = screen.getByRole("menuitem", {
      name: "Persona — Assistant",
    });
    expect(unlockedPersonaItem).not.toBeDisabled();
    fireEvent.click(unlockedPersonaItem);
    const listbox = screen.getByRole("listbox", { name: "Persona" });
    fireEvent.click(within(listbox).getByRole("option", { name: "Trader" }));
    expect(setSelectedPersona).toHaveBeenCalledWith("trader");
  });
});

describe("Composer — share button and overflow options menu", () => {
  it("groups Share this chat in More options when private and surfaces the active indicator on the bar when shared", () => {
    const onOpenShare = vi.fn();
    const { rerender } = render(
      <Host
        overrides={{
          onOpenShare,
          shareConversation: null,
        }}
      />,
    );
    expect(screen.queryByTestId("composer-share-button")).toBeNull();
    fireEvent.click(screen.getByTestId("composer-more-button"));
    const shareBtn = screen.getByTestId("composer-share-button");
    expect(shareBtn).toHaveAccessibleName("Share this chat");
    fireEvent.click(shareBtn);
    expect(screen.getByTestId("composer-more-button")).toHaveFocus();
    expect(onOpenShare).toHaveBeenCalledTimes(1);

    rerender(
      <Host
        overrides={{
          onOpenShare,
          shareConversation: { multiplayer: true, team_visible: true },
        }}
      />,
    );
    expect(screen.getByTestId("composer-share-button")).toHaveAccessibleName(
      "Multiplayer — open sharing",
    );

    // A public link beside team sharing is shown and named, never hidden.
    rerender(
      <Host
        overrides={{
          onOpenShare,
          shareConversation: { team_visible: true, share_token: "tok" },
          shareTeam: "Growth",
        }}
      />,
    );
    expect(screen.getByTestId("composer-share-button")).toHaveAccessibleName(
      "Shared with your team and by public link — open sharing",
    );
    expect(screen.getByTestId("composer-share-link-badge")).toBeInTheDocument();
  });

  it("keeps the patrol clock in a sealed chat that has a patrol, and only then", () => {
    const onOpenPatrols = vi.fn();
    const { unmount } = render(
      <Host overrides={{ sealed: true, onOpenPatrols, activePatrolCount: 0 }} />,
    );
    expect(screen.queryByTestId("chat-patrol-button")).toBeNull();
    unmount();
    render(
      <Host overrides={{ sealed: true, onOpenPatrols, activePatrolCount: 1, patrolBarHidden: true }} />,
    );
    fireEvent.click(screen.getByTestId("chat-patrol-button"));
    expect(onOpenPatrols).toHaveBeenCalledTimes(1);
  });

  it("groups secondary controls in More options and closes on Escape", () => {
    const toggleAutoApprove = vi.fn();
    const onOpenMemories = vi.fn();
    const onToggleShowDetails = vi.fn();
    render(
      <Host
        overrides={{
          isAutoApprove: false,
          toggleAutoApprove,
          onOpenPatrols: vi.fn(),
          onOpenMemories,
          showDetails: false,
          onToggleShowDetails,
        }}
      />,
    );
    const moreBtn = screen.getByTestId("composer-more-button");
    fireEvent.click(moreBtn);
    const menu = screen.getByTestId("composer-more-popover");
    const promptItem = within(menu).getByRole("menuitem", { name: "Open prompt library" });
    const personaItem = within(menu).getByRole("menuitem", { name: /Persona/ });
    const memoriesItem = within(menu).getByRole("menuitem", { name: "Manage memories" });
    const patrolItem = within(menu).getByRole("menuitem", { name: "Patrol & recurring schedule" });
    expect(promptItem).toHaveFocus();
    fireEvent.keyDown(menu, { key: "ArrowDown" });
    expect(personaItem).toHaveFocus();
    fireEvent.keyDown(menu, { key: "ArrowDown" });
    expect(memoriesItem).toHaveFocus();
    fireEvent.keyDown(menu, { key: "ArrowUp" });
    expect(personaItem).toHaveFocus();
    expect(patrolItem).toBeInTheDocument();
    const autoApproveItem = within(menu).getByRole("menuitemcheckbox", {
      name: /Auto-approve tools in this chat/,
    });
    fireEvent.click(autoApproveItem);
    expect(toggleAutoApprove).toHaveBeenCalledTimes(1);

    const detailsItem = within(menu).getByRole("menuitemcheckbox", {
      name: /Show details/,
    });
    fireEvent.click(detailsItem);
    expect(onToggleShowDetails).toHaveBeenCalledTimes(1);

    fireEvent.keyDown(menu, { key: "Escape" });
    expect(screen.queryByTestId("composer-more-popover")).toBeNull();
    expect(moreBtn).toHaveFocus();
  });

  it("shows Summarize earlier messages only inside More options and not as a standalone toolbar icon", () => {
    const setConfirmSummarize = vi.fn();
    render(
      <Host
        overrides={{
          activeConversationId: "conv-compact",
          messages: [
            { id: 1, role: "user", content: "Hello", state: "done" },
            { id: 2, role: "assistant", content: "Hi!", state: "done" },
          ],
          contextUsage: {
            used: 42000,
            capacity: 100000,
            fraction: 0.42,
            severity: "ok",
          },
          isSummarizing: false,
          compactToastVisible: true,
          setConfirmSummarize,
        }}
      />,
    );

    // No standalone compact icon or context ring renders on the toolbar outside More options.
    expect(screen.queryByTestId("composer-context-ring")).toBeNull();
    expect(
      screen.queryByRole("button", { name: /Chat .* full\. Summarize earlier messages/ }),
    ).toBeNull();

    // Opening More options exposes the Compact conversation menuitem.
    fireEvent.click(screen.getByTestId("composer-more-button"));
    const compactItem = screen.getByRole("menuitem", {
      name: "Summarize earlier messages (42% full)",
    });
    expect(compactItem).toBeInTheDocument();
    fireEvent.click(compactItem);
    expect(setConfirmSummarize).toHaveBeenCalledWith(true);
  });
});

// Send and Stop never drop the keyboard focus onto the page. Send empties the
// field, which disables Send: it keeps the focus (aria-disabled). Stop goes
// away when the turn ends: pressed from the keyboard, it hands the focus to
// the message field.
describe("Composer — Send and Stop keep the focus", () => {
  function SendHost({ streaming = false }: { streaming?: boolean }) {
    const [prompt, setPrompt] = useState("Summarise the Q4 pipeline");
    return <Host overrides={{ prompt, setPrompt, submitPrompt: async () => setPrompt(""), isStreaming: streaming }} />;
  }

  it("Send pressed from the keyboard keeps the focus once the emptied field disables it", () => {
    render(<SendHost />);
    const send = screen.getByRole("button", { name: "Send message" });
    act(() => send.focus());
    fireEvent.click(send);
    expect(screen.getByPlaceholderText("Ask anything")).toHaveValue("");
    expect(send).toHaveFocus();
    expect(send).not.toHaveAttribute("disabled");
    expect(send).toHaveAttribute("aria-disabled", "true");
    // Tabbing away leaves it natively disabled, like any empty Send.
    act(() => screen.getByPlaceholderText("Ask anything").focus());
    expect(send).toBeDisabled();
  });

  it("Stop pressed from the keyboard hands the focus to the message field when the turn ends", () => {
    const { rerender } = render(<SendHost streaming />);
    const stop = screen.getByRole("button", { name: "Stop generating" });
    act(() => stop.focus());
    rerender(<SendHost streaming={false} />);
    expect(screen.queryByRole("button", { name: "Stop generating" })).toBeNull();
    expect(screen.getByPlaceholderText("Ask anything")).toHaveFocus();
  });

  it("the turn ending does not move the focus when Stop did not have it", () => {
    const { rerender } = render(<SendHost streaming />);
    const send = screen.getByRole("button", { name: "Send message" });
    act(() => send.focus());
    rerender(<SendHost streaming={false} />);
    expect(send).toHaveFocus();
  });
});
