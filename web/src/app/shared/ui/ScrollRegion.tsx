import { useEffect, useRef, useState, type ReactNode } from "react";

// ScrollRegion is a box that scrolls when its content does not fit: sideways
// (axis "x": a code block's long line, a many-column table) or down (axis
// "y": a list in a dialog whose height is capped), or either way (axis "both":
// a table that fills its panel). While it overflows it is a
// keyboard stop with a name, so the hidden part can be reached with the arrow
// keys (axe scrollable-region-focusable: a box that scrolls and holds nothing
// a keyboard can reach is out of a keyboard user's reach); while everything
// fits it is not a stop, so a reply full of short code blocks, or a filtered
// list of three rows, does not fill the Tab order with places where nothing
// happens. Module-level on purpose: a component defined inside a render is a
// new element type each time and remounts its subtree (see the note on
// `components` in chat/ui/AssistantContent.tsx).
export function ScrollRegion({
  as: Tag = "div",
  axis = "x",
  className,
  label,
  testId,
  children,
}: {
  as?: "div" | "pre";
  // "y" expects a box whose height is capped (max-height), not fixed: the
  // check reruns when the box or its first child resizes, and a capped box
  // resizes whenever its content crosses the cap. A box of fixed height
  // would miss content that changes after its first child.
  axis?: "x" | "y" | "both";
  className: string;
  label: string;
  testId?: string;
  children: ReactNode;
}) {
  const ref = useRef<HTMLDivElement | null>(null);
  // One element type for the JSX below; the tag itself is still `as`.
  const Region = Tag as "div";
  const [overflows, setOverflows] = useState(false);
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const check = () =>
      setOverflows(
        (axis !== "y" && el.scrollWidth > el.clientWidth + 1) || (axis !== "x" && el.scrollHeight > el.clientHeight + 1),
      );
    check();
    if (typeof ResizeObserver === "undefined") return;
    // The box and its content: streamed text widens the content without
    // resizing the box that scrolls it. A box with a capped height grows and
    // shrinks with its content until it reaches the cap, so its own resizes
    // say when a list starts or stops overflowing.
    const observer = new ResizeObserver(check);
    observer.observe(el);
    if (el.firstElementChild) observer.observe(el.firstElementChild);
    return () => observer.disconnect();
  }, [axis]);
  return (
    <Region
      ref={ref}
      className={className}
      data-testid={testId}
      // A group, not a region: a region is a page landmark, and a reply with
      // three wide code blocks would add three landmarks of the same name to
      // a screen reader's list.
      {...(overflows ? { tabIndex: 0, role: "group", "aria-label": label } : {})}
    >
      {children}
    </Region>
  );
}
