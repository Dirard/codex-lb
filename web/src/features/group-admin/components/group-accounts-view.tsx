import { useTranslation } from "react-i18next";

import { AlertMessage } from "@/components/alert-message";
import { StatusBadge } from "@/components/status-badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { SubstitutedModelsMark } from "@/features/accounts/components/substituted-models";
import { LimitUsageBar } from "@/features/api-keys/components/api-key-limit-usage";
import { useGroupAccounts } from "@/features/group-admin/hooks/use-group-admin";
import type { GroupAdminAccount } from "@/features/group-admin/schemas";
import { AccountLabel } from "@/features/key-page/components/key-admin-sections";
import { SectionCard, TableHeadRow, Th } from "@/features/key-page/components/section-card";
import { dateTimeLabel } from "@/features/key-page/key-page-format";
import { percentLabel, untilLabel } from "@/features/overview/overview-format";
import { normalizeStatus } from "@/utils/account-status";
import { getErrorMessageOrNull } from "@/utils/errors";

/** One quota window: used percent, bar and the time until its reset. */
function QuotaCell({ window, label }: { window: GroupAdminAccount["primary"]; label: string }) {
  const { t } = useTranslation();
  if (!window || window.usedPercent === null) return <span className="text-muted-foreground">—</span>;
  const until = untilLabel(window.resetAt);
  return (
    <div className="min-w-[7rem] space-y-1">
      <div className="flex items-baseline justify-between gap-2">
        <span className="font-medium tabular-nums">{percentLabel(window.usedPercent)}</span>
        <span className="text-[11px] text-muted-foreground" title={dateTimeLabel(window.resetAt)}>
          {until ? t("overview.window.resetsIn", { until }) : t("overview.window.noReset")}
        </span>
      </div>
      <LimitUsageBar percent={window.usedPercent} label={label} />
    </div>
  );
}

/**
 * The group's accounts (R6): label, kind, plan, status and the used share
 * of the 5-hour and weekly windows with their resets, marked with the models
 * the account gets a weaker one for (R18). Accounts carry labels only, so the
 * list is keyed by position.
 */
export function GroupAccountsView() {
  const { t } = useTranslation();
  const query = useGroupAccounts();
  const accounts = query.data?.accounts;
  const errorMessage = getErrorMessageOrNull(query.error) ?? t("groupAdmin.accounts.loadFailed");
  return (
    <SectionCard id="group-admin-accounts" title={t("groupAdmin.accounts.title")}>
      {query.isError ? (
        <div className="flex flex-wrap items-center gap-3 px-4 pt-3" role="alert">
          <AlertMessage variant="error">{errorMessage}</AlertMessage>
          <Button type="button" variant="outline" size="sm" className="h-7 text-xs" onClick={() => void query.refetch()} disabled={query.isFetching}>
            {t("common.actions.retry")}
          </Button>
        </div>
      ) : null}
      {!accounts ? (
        query.isError ? null : (
          <div className="space-y-2 p-4" aria-hidden="true">
            {Array.from({ length: 4 }, (_, index) => <Skeleton key={index} className="h-8 w-full" />)}
          </div>
        )
      ) : accounts.length === 0 ? (
        <p className="px-4 py-3 text-sm text-muted-foreground">{t("groupAdmin.accounts.empty")}</p>
      ) : (
        <div className="overflow-x-auto">
          <table className="w-full text-sm" data-testid="group-accounts-table">
            <thead>
              <TableHeadRow>
                <Th>{t("keyPage.columns.account")}</Th>
                <Th>{t("groupAdmin.accounts.kind")}</Th>
                <Th>{t("accounts.table.plan")}</Th>
                <Th>{t("keyPage.columns.status")}</Th>
                <Th>{t("groupAdmin.accounts.primary")}</Th>
                <Th>{t("groupAdmin.accounts.secondary")}</Th>
              </TableHeadRow>
            </thead>
            <tbody>
              {accounts.map((account, index) => (
                <tr key={index} className="border-b last:border-0" data-testid="group-account-row">
                  <td className="max-w-64 px-3 py-2 text-xs">
                    <AccountLabel accountId={null} label={account.label} directory={undefined} />
                    <SubstitutedModelsMark models={account.substitutedModels} dates />
                  </td>
                  <td className="px-3 py-2 text-xs">
                    {t(`groupAdmin.accounts.kinds.${account.kind}`, { defaultValue: account.kind })}
                  </td>
                  <td className="px-3 py-2 text-xs">{account.planType ?? "—"}</td>
                  <td className="px-3 py-2"><StatusBadge status={normalizeStatus(account.status)} /></td>
                  <td className="px-3 py-2 text-xs">
                    <QuotaCell window={account.primary} label={t("groupAdmin.accounts.primaryUsage", { name: account.label })} />
                  </td>
                  <td className="px-3 py-2 text-xs">
                    <QuotaCell window={account.secondary} label={t("groupAdmin.accounts.secondaryUsage", { name: account.label })} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </SectionCard>
  );
}
