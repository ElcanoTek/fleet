"use client"

import * as React from "react"
import { Switch as SwitchPrimitive } from "radix-ui"

import { useDisabledKeepsFocus } from "@/hooks/use-disabled-keeps-focus"
import { cn } from "@/lib/utils"

// Flag COMPONENTS.md "Switch": 30x18 (lg 38x22), on/off track tokens that
// hold 3:1, a 14px (16px) knob inset 2px (3px), a hover halo, a dimmed
// pressed track and --focus-ring-picker. Tier A: .switch / .switch--lg.
// The transparent ::after extends the click target 3px past the track on
// every side, so the 18px switch is a 24px target without looking bigger.
function Switch({
  className,
  size = "default",
  ...props
}: React.ComponentProps<typeof SwitchPrimitive.Root> & {
  size?: "default" | "lg"
}) {
  // fleet: a Switch disabled while it has the focus (toggled, then saving)
  // keeps the focus, aria-disabled until it leaves (see the hook). To upstream.
  const kept = useDisabledKeepsFocus(props)
  return (
    <SwitchPrimitive.Root
      data-slot="switch"
      data-size={size}
      className={cn(
        "peer group/switch relative inline-flex shrink-0 cursor-pointer items-center rounded-full border-0 after:absolute after:-inset-[3px] after:content-[''] [transition:var(--transition-fast)] outline-none enabled:hover:shadow-[0_0_0_3px_var(--color-pill-hover-bg)] focus-visible:shadow-(--focus-ring-picker) enabled:active:brightness-[0.92] disabled:cursor-not-allowed disabled:opacity-50 aria-disabled:pointer-events-none aria-disabled:opacity-50 data-[size=default]:h-[18px] data-[size=default]:w-[30px] data-[size=lg]:h-[22px] data-[size=lg]:w-[38px] data-[state=checked]:bg-(--color-switch-track-on) data-[state=unchecked]:bg-(--color-switch-track-off)",
        className
      )}
      {...kept}
    >
      <SwitchPrimitive.Thumb
        data-slot="switch-thumb"
        className="pointer-events-none block rounded-full bg-(--color-switch-knob) shadow-(--shadow-switch-knob) [transition:transform_var(--transition-base)] group-data-[size=default]/switch:ms-[2px] group-data-[size=default]/switch:size-[14px] group-data-[size=default]/switch:data-[state=checked]:translate-x-[12px] group-data-[size=default]/switch:data-[state=checked]:rtl:-translate-x-[12px] group-data-[size=lg]/switch:ms-[3px] group-data-[size=lg]/switch:size-[16px] group-data-[size=lg]/switch:data-[state=checked]:translate-x-[16px] group-data-[size=lg]/switch:data-[state=checked]:rtl:-translate-x-[16px]"
      />
    </SwitchPrimitive.Root>
  )
}

export { Switch }
