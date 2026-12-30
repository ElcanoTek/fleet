import { t as tr } from "@/app/lib/i18n";
import { Link } from "@/app/lib/Link";
import { patrolHealthText, patrolNeedsSignIn, patrolTone, type PatrolHealth } from "@/app/shared/lib/patrolHealth";
import { Icon } from "./Icon";

/** Why a patrol is red or amber, and for a connector's expired sign-in the way
 *  to fix it. Nothing for a patrol that is fine. `own`: the reader is the
 *  patrol's person, whose connectors those are. */
export function PatrolHealthLine({ patrol, own, className }: { patrol: PatrolHealth; own: boolean; className?: string }) {
  const text = patrolHealthText(patrol);
  if (!text) return null;
  const bad = patrolTone(patrol) === "bad";
  return (
    <p
      data-testid="patrol-health"
      data-tone={bad ? "bad" : "warn"}
      className={[
        "m-0 flex min-w-0 items-start gap-1.5 text-[0.8rem] leading-[1.45]",
        bad ? "text-[var(--color-danger-text)]" : "text-[var(--color-warning-text)]",
        className ?? "",
      ].join(" ")}
    >
      <Icon name="alert-circle" className="mt-[0.15rem] size-3.5 shrink-0" />
      <span className="min-w-0 [overflow-wrap:anywhere]">
        {text}
        {own && patrolNeedsSignIn(patrol) ? (
          <>
            {" "}
            <Link href="/settings/connections" className="text-[var(--color-link)] underline underline-offset-2">
              {tr("Sign in again")}
            </Link>
          </>
        ) : null}
      </span>
    </p>
  );
}
