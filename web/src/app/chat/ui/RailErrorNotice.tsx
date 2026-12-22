import { useImperativeHandle, type Ref } from "react";
import { ToastLayer, useToastQueue } from "@/app/shared/ui/toastQueue";

// RailErrorNotice — the chat sidebar's error line. The rail's project and
// move mutations are optimistic, so a failed request used to snap the UI
// back with only a console.error, which reads as "the feature silently
// doesn't work" (e.g. dragging a chat onto a project against a backend that
// predates the endpoint). One brief visible line makes the failure
// diagnosable.
//
// Fixed to the viewport (rail mutations can fire from anywhere), gone after
// five seconds on screen, and a newer one replaces it. On the toast layer, so
// a failure is readable over the dialog or the sidebar it came from; one
// already up when a dialog opens waits behind it, with its time held
// (toastQueue.ts).
//
// Its own component so that the queue, which follows every dialog and
// sidebar that opens or closes, re-renders this line and not the chat page
// that shows it.

export type RailErrorNoticeHandle = { show: (message: string) => void };

export function RailErrorNotice({ ref }: { ref: Ref<RailErrorNoticeHandle> }) {
  const { shown, show } = useToastQueue<{ message: string }>();
  useImperativeHandle(
    ref,
    () => ({
      show: (message: string) => show({ message }, 5000, { replace: true, holdWhileHidden: true }),
    }),
    [show],
  );
  return (
    <ToastLayer>
      {shown.map((t) => (
        <div
          key={t.id}
          role="alert"
          className="fixed bottom-6 left-1/2 z-(--layer-toast) -translate-x-1/2 rounded-md border border-[var(--color-border-strong)] bg-[var(--color-surface-2)] px-3 py-1.5 text-[0.8rem] text-[var(--color-text-primary)] shadow-[var(--shadow-md)]"
        >
          {t.message}
        </div>
      ))}
    </ToastLayer>
  );
}
