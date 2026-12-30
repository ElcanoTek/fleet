// Settings → General → Emails sent without asking: the recipients the person
// chose not to be asked about, in every chat (docs/EMAIL-GRANTS.md).

import { t as tr } from "@/app/lib/i18n";
import { AllEmailGrants } from "@/app/chat/ui/EmailGrants";
import { SetRow } from "./ui/atoms";

export function EmailGrantsRow() {
  return (
    <SetRow
      label={tr("Emails sent without asking")}
      desc={
        <div data-testid="settings-email-grants" className="grid gap-2">
          <span>
            {tr("Recipients you chose not to be asked about, chat by chat, with “Don't ask again” on an email's approval card.")}
          </span>
          <AllEmailGrants />
        </div>
      }
    >
      {null}
    </SetRow>
  );
}
