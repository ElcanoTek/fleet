import * as React from "react"

// useDisabledKeepsFocus: a button that turns disabled while it has the
// keyboard focus keeps it.
//
// A pressed button is often disabled until the work it started is done (Save,
// Delete, Send). Natively `disabled`, it cannot hold the focus: Chromium moves
// the focus to the page's <body>, so a keyboard user is put back at the top
// of the page and a screen reader loses its place. This keeps such a button
// focusable while it holds the focus: it is `aria-disabled` instead (still
// read as unavailable, still shown disabled by the `aria-disabled:` styles)
// and a press does nothing, the form it submits included. Once the focus
// leaves it, it is natively `disabled` again, out of the Tab order like any
// other disabled button. A button that is disabled before it ever has the
// focus is never changed.
//
// It returns the button's props with `disabled`, `aria-disabled`, `onFocus`,
// `onBlur` and `onClick` adjusted; spread them on the <button>. `enabled`
// false (an `asChild` button that renders a link) leaves the props unchanged.
//
// fleet adds this to Flag's Button (components/ui/button.tsx); it belongs
// upstream in Flag's registry.

type KeepFocusProps<E extends HTMLElement> = {
  disabled?: boolean
  "aria-disabled"?: React.AriaAttributes["aria-disabled"]
  onFocus?: React.FocusEventHandler<E>
  onBlur?: React.FocusEventHandler<E>
  onClick?: React.MouseEventHandler<E>
}

export function useDisabledKeepsFocus<
  E extends HTMLElement,
  P extends KeepFocusProps<E>,
>(props: P, enabled = true): P {
  const [focused, setFocused] = React.useState(false)
  // Set while the window is in the background with the button held: undoes
  // the check below (on unmount too).
  const stopRecheck = React.useRef<(() => void) | null>(null)
  React.useEffect(() => () => stopRecheck.current?.(), [])
  if (!enabled) return props
  const hold = focused && Boolean(props.disabled)
  const { onFocus, onBlur, onClick } = props
  return {
    ...props,
    disabled: hold ? false : props.disabled,
    "aria-disabled": hold ? true : props["aria-disabled"],
    onFocus: (event: React.FocusEvent<E>) => {
      setFocused(true)
      onFocus?.(event)
    },
    onBlur: (event: React.FocusEvent<E>) => {
      const button = event.currentTarget
      const doc = button.ownerDocument
      if (doc.activeElement !== button) {
        setFocused(false)
      } else if (!stopRecheck.current && doc.defaultView) {
        // The window losing the focus blurs the button as well, but the
        // button stays the page's active element and has the focus again
        // when the window does: it is still held. A script can move the
        // focus meanwhile without a blur reaching the button, so it is
        // checked again when the window has the focus back.
        const view = doc.defaultView
        const recheck = () => {
          stop()
          if (doc.activeElement !== button) setFocused(false)
        }
        const stop = () => {
          view.removeEventListener("focus", recheck)
          stopRecheck.current = null
        }
        view.addEventListener("focus", recheck)
        stopRecheck.current = stop
      }
      onBlur?.(event)
    },
    // Enter and Space still click an aria-disabled button: the press is
    // dropped, and preventDefault stops a submit button's form submission.
    onClick: hold ? (event: React.MouseEvent<E>) => event.preventDefault() : onClick,
  }
}
