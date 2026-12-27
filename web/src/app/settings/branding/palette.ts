import { t as tr } from "@/app/lib/i18n";
// The color choices of Settings → Branding, and the button colors its preview
// paints. The server decides the real ones (internal/httpapi/demo_branding.go
// and theme_contrast.go); buttonColors follows the same two rules so the
// preview shows, before saving, what saving will give.

export type Preset = { id: string; name: string; primary: string; accent: string };

export const PRESETS: readonly Preset[] = [
  { id: "indigo", name: tr("Elcano Indigo"), primary: "#7272ab", accent: "#7c84d6" },
  { id: "ocean", name: tr("Ocean Blue"), primary: "#2563eb", accent: "#0ea5e9" },
  { id: "emerald", name: tr("Emerald"), primary: "#059669", accent: "#10b981" },
  { id: "crimson", name: tr("Crimson"), primary: "#dc2626", accent: "#f43f5e" },
  { id: "amber", name: tr("Amber Gold"), primary: "#f59e0b", accent: "#d97706" },
  { id: "teal", name: tr("Teal"), primary: "#0d9488", accent: "#14b8a6" },
  { id: "slate", name: tr("Slate"), primary: "#475569", accent: "#64748b" },
];

export const HEX_COLOR = /^#[0-9a-f]{6}$/i;

type RGB = [number, number, number];

const channels = (hex: string): RGB => [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16)) as RGB;
const toHex = (c: RGB) => `#${c.map((v) => Math.round(v).toString(16).padStart(2, "0")).join("")}`;

function luminance(c: RGB): number {
  const [r, g, b] = c.map((v) => {
    const s = v / 255;
    return s <= 0.04045 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

export function contrastRatio(a: string, b: string): number {
  const [x, y] = [luminance(channels(a)), luminance(channels(b))];
  return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
}

/** The fill and label of a primary button: white or near-black text, on the
 * primary moved toward black or white by as little as WCAG AA needs. */
export function buttonColors(primary: string): { fill: string; text: string } {
  const base = channels(primary);
  const text = luminance(base) < 0.35 ? "#ffffff" : "#111827";
  for (let pct = 0; pct <= 100; pct++) {
    for (const toward of [0, 255]) {
      const fill = toHex(base.map((v) => v + ((toward - v) * pct) / 100) as RGB);
      if (contrastRatio(fill, text) >= 4.5) return { fill, text };
    }
  }
  return { fill: primary, text };
}
