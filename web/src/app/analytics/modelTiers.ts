import { t as tr } from "@/app/lib/i18n";

// The model tiers of Analytics → Models & Cost, shared by its cards, its
// table and its model-mix chart so all three name and sort a model the same
// way: a model's display name (a pinned model's label before its slug), and
// whether it is included (zero cost), billed, or has no price data.

export type PinnedModelMeta = {
  slug: string;
  label?: string;
  free?: boolean;
  inputPricePerMtok?: number;
  outputPricePerMtok?: number;
};

export function modelDisplayName(
  b: { key: string; label?: string },
  pinned?: ReadonlyArray<PinnedModelMeta>,
): string {
  if (b.key === "") {
    return b.label
      ? tr("{0} (deleted chats & default-model turns)", [b.label])
      : tr("(deleted chats & default-model turns)");
  }
  const cleanKey = b.key.trim().toLowerCase().replace(/^openrouter\//, "");
  const matchedPin = pinned?.find(
    (p) => p.slug.trim().toLowerCase().replace(/^openrouter\//, "") === cleanKey,
  );
  if (matchedPin?.label && matchedPin.label.trim() !== "") {
    return `${matchedPin.label.trim()} (${b.key})`;
  }
  return b.key;
}

export type ModelTier = "included" | "billed" | "unpriced";

export function classifyModelBucket(
  b: { key: string; cost_usd: number },
  pinned: ReadonlyArray<PinnedModelMeta> | undefined,
): ModelTier {
  const rawKey = (b.key ?? "").trim().toLowerCase();
  const cleanKey = rawKey.replace(/^openrouter\//, "");
  const matchedPin =
    rawKey && pinned
      ? pinned.find(
          (p) =>
            p.slug.trim().toLowerCase().replace(/^openrouter\//, "") === cleanKey,
        )
      : undefined;
  const isPinnedZeroRated =
    !!matchedPin &&
    (matchedPin.free === true ||
      (matchedPin.inputPricePerMtok === 0 &&
        matchedPin.outputPricePerMtok === 0));
  if (rawKey && (cleanKey.endsWith(":free") || isPinnedZeroRated)) {
    return "included";
  }
  if (b.cost_usd > 0) return "billed";
  if (!rawKey) return "unpriced";
  if (
    matchedPin &&
    ((matchedPin.inputPricePerMtok ?? 0) > 0 ||
      (matchedPin.outputPricePerMtok ?? 0) > 0)
  ) {
    return "unpriced";
  }
  const hasFreePinned =
    !!pinned &&
    pinned.some(
      (p) =>
        p.free === true ||
        (p.inputPricePerMtok === 0 && p.outputPricePerMtok === 0),
    );
  if (hasFreePinned) {
    return rawKey.startsWith("openrouter/") ? "included" : "unpriced";
  }
  if (rawKey.startsWith("openrouter/")) {
    return "included";
  }
  return "unpriced";
}
