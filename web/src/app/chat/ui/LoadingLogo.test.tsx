import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, cleanup } from "@testing-library/react";

// The bundle's animated loading logo wins, as it ships. Without one,
// LoadingLogo renders fleet's orbital mark by default, but on a branded
// deployment (bundle declares branding.logo) it must show the CLIENT's mark —
// the vendor's animated logo in the client's chat is a branding leak.

const clientConfig = vi.hoisted(() => ({ logoUrl: "", loadingLogoUrl: undefined as string | undefined, spinner: undefined as string | undefined }));
vi.mock("@/app/lib/useClientConfig", () => ({
  useClientConfig: () => ({
    branding: { app_name: "Test", logo_url: clientConfig.logoUrl, loading_logo_url: clientConfig.loadingLogoUrl, spinner_style: clientConfig.spinner },
    pills: [],
    loading: false,
  }),
}));

import { LoadingLogo } from "./LoadingLogo";

afterEach(() => {
  cleanup();
  clientConfig.logoUrl = "";
  clientConfig.loadingLogoUrl = undefined;
  clientConfig.spinner = undefined;
});

describe("spinner styles (demo mode)", () => {
  const part = { ring: "-ring", halo: "-arc-outer", pulse: "-glow", orbit: "-orbit" };

  it.each(["ring", "halo", "pulse", "orbit"] as const)("renders %s around the logo, at the caller's size", (style) => {
    clientConfig.logoUrl = "/api/brand/logo?v=2";
    clientConfig.spinner = style;
    const { container } = render(<LoadingLogo size={20} />);
    expect(container.querySelector(`[id$='${part[style]}']`)).not.toBeNull();
    expect(container.querySelector("img")).toHaveAttribute("src", "/api/brand/logo?v=2");
    const box = container.querySelector("[role='img'][aria-label='Loading']") as HTMLElement;
    expect(box.style.width).toBe("20px");
    // Everything that moves stops under prefers-reduced-motion.
    const css = document.head.querySelector("style[id^='ll']")!.textContent!;
    const [moving, reduced] = css.split("@media (prefers-reduced-motion: reduce)");
    for (const [, id] of moving.matchAll(/#(\S+) \{[^}]*animation:/g)) {
      // The halo names its sparks by their shared class.
      expect(reduced).toContain(id.includes("-spark") ? "-spark" : `#${id}`);
    }
  });

  it("puts a chosen style on fleet's mark when there is no logo", () => {
    clientConfig.spinner = "ring";
    const { container } = render(<LoadingLogo size={20} />);
    expect(container.querySelector("img")).toHaveAttribute("src", "/logos/fleet-mark.svg");
  });

  it("falls back to the halo for a style it does not know", () => {
    clientConfig.logoUrl = "/api/brand/logo";
    clientConfig.spinner = "wobble";
    const { container } = render(<LoadingLogo size={20} />);
    expect(container.querySelector("[id$='-arc-outer']")).not.toBeNull();
  });

  it("previews an override whatever the deployment shows", () => {
    clientConfig.loadingLogoUrl = "/api/brand/loading-logo";
    const { container } = render(<LoadingLogo size={20} overrideSrc="/x.png" overrideStyle="pulse" color="#ff0000" />);
    expect(container.querySelector("img")).toHaveAttribute("src", "/x.png");
    expect(container.querySelector("[id$='-glow'] circle:last-child")).toHaveAttribute("stroke", "#ff0000");
  });
});

describe("LoadingLogo", () => {
  it("renders the fleet orbital mark when the bundle declares no logo", () => {
    const { container } = render(<LoadingLogo size={20} />);
    expect(container.querySelector("img")).toBeNull();
    expect(container.querySelector("svg[aria-label='Loading']")).not.toBeNull();
  });

  it("renders the bundle's brand mark when branding.logo_url is set", () => {
    clientConfig.logoUrl = "/api/brand/logo";
    const { container } = render(<LoadingLogo size={20} />);
    const img = container.querySelector("img");
    expect(img).not.toBeNull();
    expect(img?.getAttribute("src")).toBe("/api/brand/logo");
    // two arcs turning against each other, a bloom and six sparks, in the
    // theme color
    expect(container.querySelector("[id$='-arc-outer']")).toHaveAttribute("stroke", "var(--color-primary)");
    expect(container.querySelector("[id$='-arc-inner']")).not.toBeNull();
    expect(container.querySelector("[id$='-bloom']")).not.toBeNull();
    expect(container.querySelectorAll("[class$='-spark']")).toHaveLength(6);
    const css = document.head.querySelector("style[id^='ll']")!.textContent!;
    expect(css).toMatch(/-arc-inner \{ animation: [^}]*reverse/);
    // fleet's orbital star must not render
    expect(container.innerHTML).not.toContain("1135.96");
  });

  it("keeps the branded loader at the caller's size — never the logo's natural size", () => {
    clientConfig.logoUrl = "/api/brand/logo";
    const { container } = render(<LoadingLogo size={20} />);
    const box = container.firstElementChild as HTMLElement;
    expect(box.style.width).toBe("20px");
    expect(box.style.height).toBe("20px");
    // the mark sits inset inside the box (64%), leaving room for the arc
    const img = container.querySelector("img") as HTMLElement;
    expect(img.style.inset).toBe("18%");
    expect(img.style.width).toBe("64%");
  });

  it("renders the bundle's animated loading logo as it ships, over its still mark", () => {
    clientConfig.logoUrl = "/api/brand/logo";
    clientConfig.loadingLogoUrl = "/api/brand/loading-logo";
    const { container } = render(<LoadingLogo size={20} />);
    const img = container.firstElementChild as HTMLImageElement;
    expect(img.tagName).toBe("IMG");
    expect(img).toHaveAttribute("src", "/api/brand/loading-logo");
    expect(img).toHaveAttribute("alt", "Loading");
    expect([img.style.width, img.style.height]).toEqual(["20px", "20px"]);
    // Its motion is its own: fleet adds no halo and no styles.
    expect(container.querySelector("svg")).toBeNull();
    expect(document.head.querySelector("style[id^='ll']")).toBeNull();
  });

  it("falls back to the still mark in its halo when the animated one fails to load", () => {
    clientConfig.logoUrl = "/api/brand/logo";
    clientConfig.loadingLogoUrl = "/api/brand/loading-logo";
    const { container } = render(<LoadingLogo size={20} />);
    fireEvent.error(container.querySelector("img")!);
    expect(container.querySelector("img")).toHaveAttribute("src", "/api/brand/logo");
    expect(container.querySelector("[id$='-arc-outer']")).not.toBeNull();
  });

  // Every element an animation is set on must be named by the reduced-motion
  // rule, or it keeps moving for someone who asked it not to.
  it.each([["halo", "/api/brand/logo"], ["orbital", ""]])("stops every animation of the %s mark for reduced motion", (_name, logoUrl) => {
    clientConfig.logoUrl = logoUrl;
    const { container, unmount } = render(<LoadingLogo size={20} />);
    const css = document.head.querySelector("style[id^='ll']")!.textContent!;
    const [moving, reduced] = css.split("@media (prefers-reduced-motion: reduce)");
    expect(reduced).toContain("animation: none !important");
    const stopped = reduced.slice(reduced.indexOf("{") + 1, reduced.lastIndexOf("{")).trim();
    const animated = [...moving.matchAll(/(#[\w-]+)\s*\{[^}]*animation:/g)].map((m) => m[1]);
    expect(animated.length).toBeGreaterThan(5);
    for (const id of animated) {
      const el = container.querySelector(id);
      expect(el, id).not.toBeNull();
      expect(el!.matches(stopped), id).toBe(true);
    }
    unmount();
    expect(document.head.querySelector("style[id^='ll']")).toBeNull();
  });
});
