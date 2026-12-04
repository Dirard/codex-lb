import { LogOut } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { AlertMessage } from "@/components/alert-message";
import { Button } from "@/components/ui/button";
import { deleteKeyReportSession } from "@/features/key-reports/api";

/**
 * Ends the report session: deletes the cookie, then leaves through onExit;
 * a failed deletion keeps the session and says so instead of claiming a
 * sign-out.
 */
export function KeyReportSignOut({ onExit }: { onExit: (message?: string) => void }) {
  const { t } = useTranslation();
  const [signingOut, setSigningOut] = useState(false);
  const [signOutFailed, setSignOutFailed] = useState(false);
  const signOut = async () => {
    setSigningOut(true);
    setSignOutFailed(false);
    try {
      await deleteKeyReportSession();
      onExit();
    } catch {
      setSignOutFailed(true);
      setSigningOut(false);
    }
  };
  return (
    <>
      <Button type="button" size="sm" variant="outline" className="h-8 gap-1.5 text-xs" disabled={signingOut} onClick={() => void signOut()}>
        <LogOut className="h-3.5 w-3.5" aria-hidden="true" />
        {t("keyReports.signOut")}
      </Button>
      {signOutFailed ? (
        <div role="alert" className="w-full">
          <AlertMessage variant="error">{t("keyReports.signOutFailed")}</AlertMessage>
        </div>
      ) : null}
    </>
  );
}
