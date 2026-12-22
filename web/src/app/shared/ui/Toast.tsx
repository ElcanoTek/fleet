import { t as tr } from "@/app/lib/i18n";
import { createContext, useCallback, useContext, useMemo } from "react";
import { CloseButton } from "./CloseButton";
import { ToastLayer, useToastQueue } from "./toastQueue";

// Toast notifications for the orchestrator view. Replaces moc's imperative
// toast.js (document.body manipulation) with a React context and a
// container portalled to the page body (ToastLayer). showToast(message, type)
// is exposed via useToast().
//
// A toast waits behind a dialog opened after it and comes back when the
// dialog closes (toastQueue.ts). An error or a warning keeps its time while
// it waits; a success or an info message keeps counting.

export type ToastType = "success" | "error" | "warning" | "info";

type ToastContextValue = {
  // durationMs 0 keeps the toast until it is dismissed.
  showToast: (message: string, type?: ToastType, durationMs?: number) => void;
};

const ToastContext = createContext<ToastContextValue | null>(null);

export function ToastProvider({ children }: { children: React.ReactNode }) {
  const { shown: toasts, show, dismiss } = useToastQueue<{ message: string; type: ToastType }>();

  const showToast = useCallback(
    (message: string, type: ToastType = "info", durationMs = 4000) => {
      show({ message, type }, durationMs, { holdWhileHidden: type === "error" || type === "warning" });
    },
    [show],
  );
  const value = useMemo(() => ({ showToast }), [showToast]);

  return (
    <ToastContext.Provider value={value}>
      {children}
      {/* The toast itself stays a non-interactive live region (role="alert"):
          dismissal lives on a real <button> inside it, not on the container.
          The container used to carry the onClick, which made dismissal
          mouse-only — a keyboard or switch user had no way to clear a toast at
          all. Giving the container a key handler instead would have meant
          putting an auto-expiring element into the tab order and re-labelling a
          status message as a widget; a dedicated close button is the standard
          accessible toast shape and keeps the announcement semantics intact. */}
      <ToastLayer>
        <div className="toast-container" aria-live="polite" aria-atomic="true">
          {toasts.map((t) => (
            <div
              key={t.id}
              className={`toast toast--${t.type} flex items-start gap-2`}
              role="alert"
            >
              <span className="min-w-0 flex-1">{t.message}</span>
              <CloseButton
                className="-my-1.5 -mr-2"
                label={tr("Dismiss notification")}
                onClick={() => dismiss(t.id)}
              />
            </div>
          ))}
        </div>
      </ToastLayer>
    </ToastContext.Provider>
  );
}

export function useToast(): ToastContextValue {
  const ctx = useContext(ToastContext);
  // Fall back to a no-op so components used outside a provider (e.g. isolated
  // unit tests) don't crash.
  if (!ctx) {
    return { showToast: () => {} };
  }
  return ctx;
}
