// The shared setup's lazy chunks, checked (vitest.setup.ts). The app renders
// a plain-text placeholder while a React.lazy chunk loads and swaps it out
// when the chunk lands; in a test, when that happened depended on how busy
// the machine was, so a test that asserted on the placeholder it had found
// failed only under load (#2102 QA). A chunk a module asks for is now loaded
// before each test, so the test sees the loaded part from the first render.

import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { Component, lazy, Suspense, type ReactNode } from "react";

import { UserTurn } from "@/app/chat/ui/ChatTranscript";

afterEach(cleanup);

// Asked for when this file loads, like the app's lazy parts.
const LoadedCard = lazy(() => import("./lazyChunkFixture"));

class Boundary extends Component<{ children: ReactNode }, { error: string | null }> {
  state: { error: string | null } = { error: null };
  static getDerivedStateFromError(error: Error) {
    return { error: error.message };
  }
  render() {
    return this.state.error ? <p>{this.state.error}</p> : this.props.children;
  }
}

describe("lazy chunks in tests", () => {
  it("renders a chunk a module asks for without its placeholder", () => {
    render(
      <Suspense fallback={<p>Placeholder</p>}>
        <LoadedCard />
      </Suspense>,
    );
    expect(screen.getByText("Loaded card")).toBeInTheDocument();
    expect(screen.queryByText("Placeholder")).not.toBeInTheDocument();
  });

  it("renders a chat message's Markdown on the first render", () => {
    // The transcript's lazy Markdown chunk, the one whose swap the chat tests
    // raced: the text is the rendered paragraph, not the plain-text stand-in.
    render(
      <UserTurn
        message={{ id: 1, role: "user", content: "Watching them.", state: "done" }}
        isLastUser
        isStreaming={false}
        editRequestSignal={0}
        onResend={() => {}}
      />,
    );
    const text = screen.getByText("Watching them.");
    expect(text.tagName).toBe("P");
    expect(text).toHaveClass("assistant-markdown-p");
  });

  it("still shows the placeholder for a chunk first asked for inside a test", async () => {
    const LateCard = lazy(() => import("./lazyChunkFixture"));
    render(
      <Suspense fallback={<p>Placeholder</p>}>
        <LateCard />
      </Suspense>,
    );
    expect(screen.getByText("Placeholder")).toBeInTheDocument();
    await screen.findByText("Loaded card");
    expect(screen.queryByText("Placeholder")).not.toBeInTheDocument();
  });

  it("hands a chunk that fails to the error boundary, and names it in a warning", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    vi.spyOn(console, "error").mockImplementation(() => {});
    const BrokenCard = lazy(() =>
      import("./lazyChunkFixture").then((): { default: () => null } => {
        throw new Error("chunk failed to load");
      }),
    );
    render(
      <Boundary>
        <Suspense fallback={<p>Placeholder</p>}>
          <BrokenCard />
        </Suspense>
      </Boundary>,
    );
    await screen.findByText("chunk failed to load");
    expect(warn).toHaveBeenCalledWith(
      expect.stringMatching(/lazy chunk \S*lazyChunkFixture\S* failed to load/),
      expect.any(Error),
    );
  });
});
