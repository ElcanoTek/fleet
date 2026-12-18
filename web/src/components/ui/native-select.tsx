import * as React from "react"
import { ChevronDownIcon } from "lucide-react"

import { cn } from "@/lib/utils"

// Shorthand `px-*` / `p-*` in caller `className` would otherwise strip `pe-8`
// via tailwind-merge and let option text collide with the overlaid chevron
// (`end-2.5`); keep the inline-end gutter unless an explicit `pe-*` /
// `[padding-inline-end:...]` override is supplied.
const EXPLICIT_END_PADDING_RE =
  /(?:^|\s)!?-?pe-\S+|(?:^|\s)!?\[padding-inline-end:[^\]]+\]/
const EXPLICIT_SM_END_PADDING_RE =
  /(?:^|\s)data-\[size=sm\]:!?-?pe-\S+|(?:^|\s)data-\[size=sm\]:!?\[padding-inline-end:[^\]]+\]/

// Flag COMPONENTS.md "Form Inputs" / "Dropdowns": native <select> with a
// chevron affordance, matching Flag's field shell (2.5rem default, 2rem sm,
// overlay-soft fill, --input edge, --focus-ring). Tier A: .select-wrap >
// select + .select-icon, .select-wrap--sm.
function NativeSelect({
  className,
  wrapperClassName,
  size = "default",
  ...props
}: Omit<React.ComponentProps<"select">, "size"> & {
  size?: "default" | "sm"
  wrapperClassName?: string
}) {
  const hasExplicitEndPadding = className
    ? EXPLICIT_END_PADDING_RE.test(className)
    : false
  const hasExplicitSmEndPadding = className
    ? EXPLICIT_SM_END_PADDING_RE.test(className)
    : false

  return (
    <div
      data-slot="native-select-wrapper"
      className={cn(
        "group/native-select relative w-full has-[>select:not(.w-full)]:w-fit",
        wrapperClassName
      )}
    >
      <select
        data-slot="native-select"
        data-size={size}
        className={cn(
          "peer w-full min-w-0 cursor-pointer appearance-none rounded-md border border-input bg-(--color-overlay-soft) py-1 ps-3 text-body-md text-foreground [transition:var(--transition-fast)] outline-none enabled:hover:border-(--color-border-strong) focus-visible:border-ring focus-visible:shadow-(--focus-ring) disabled:cursor-not-allowed disabled:opacity-50 aria-invalid:border-destructive aria-invalid:enabled:hover:border-destructive data-[size=default]:h-10 data-[size=sm]:h-8 data-[size=sm]:rounded-sm data-[size=sm]:ps-2.5 data-[size=sm]:text-caption [&_optgroup]:bg-popover [&_optgroup]:text-popover-foreground [&_option]:bg-popover [&_option]:text-popover-foreground",
          className,
          !hasExplicitEndPadding && "pe-8",
          !hasExplicitEndPadding &&
            !hasExplicitSmEndPadding &&
            "data-[size=sm]:pe-7"
        )}
        {...props}
      />
      <ChevronDownIcon
        data-slot="native-select-icon"
        aria-hidden="true"
        className="pointer-events-none absolute top-1/2 end-2.5 size-4 -translate-y-1/2 text-muted-foreground select-none peer-disabled:opacity-50"
      />
    </div>
  )
}

function NativeSelectOption({
  ...props
}: React.ComponentProps<"option">) {
  return <option data-slot="native-select-option" {...props} />
}

function NativeSelectOptGroup({
  className,
  ...props
}: React.ComponentProps<"optgroup">) {
  return (
    <optgroup
      data-slot="native-select-optgroup"
      className={cn("bg-popover text-popover-foreground", className)}
      {...props}
    />
  )
}

export { NativeSelect, NativeSelectOptGroup, NativeSelectOption }
