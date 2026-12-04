import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { GroupAdminBadge } from "@/features/api-keys/components/group-admin-badge";
import { LimitUsageBar } from "@/features/api-keys/components/api-key-limit-usage";
import type { LimitOverride } from "@/features/api-keys/schemas";
import { GroupKeyActions } from "@/features/group-admin/components/group-key-actions";
import type { GroupAdminKey } from "@/features/group-admin/schemas";
import { KeyStatusBadge } from "@/features/key-page/components/key-page-header";
import { TableHeadRow, Th } from "@/features/key-page/components/section-card";
import { dateTimeLabel, usd } from "@/features/key-page/key-page-format";
import { agoLabel, percentLabel, untilLabel } from "@/features/overview/overview-format";
import { cn } from "@/lib/utils";
import { formatNumber } from "@/utils/formatters";

function Expiry({ apiKey }: { apiKey: GroupAdminKey }) {
  const { t } = useTranslation();
  if (!apiKey.expiresAt) return <span className="text-muted-foreground">{t("keyPage.header.neverExpires")}</span>;
  const until = untilLabel(apiKey.expiresAt);
  if (apiKey.status === "expired" || !until) {
    return <span className="text-amber-600 dark:text-amber-400">{t("common.states.expired")}</span>;
  }
  return <span title={dateTimeLabel(apiKey.expiresAt)}>{t("keys.table.expiresIn", { until })}</span>;
}

function MaxLimit({ percent }: { percent: number | null }) {
  const { t } = useTranslation();
  if (percent === null) return <span className="text-muted-foreground">—</span>;
  return (
    <div className="min-w-[6rem] space-y-1">
      <span className={cn("font-medium tabular-nums", percent >= 90 && "text-red-600 dark:text-red-400")}>{percentLabel(percent)}</span>
      <LimitUsageBar percent={percent} label={t("keys.table.fullestLimit")} />
    </div>
  );
}

/**
 * Every key of the group with its period requests, errors and cost, fullest
 * limit, last use and expiry (R5). A row opens the key's page; keys the group
 * administrator may change carry its actions (R10).
 */
export function GroupKeysTable({
  keys,
  groupLimits,
  models,
  onOpen,
}: {
  keys: GroupAdminKey[];
  groupLimits: LimitOverride[];
  models: string[];
  onOpen: (keyId: string) => void;
}) {
  const { t } = useTranslation();
  if (keys.length === 0) {
    return <p className="px-4 py-3 text-sm text-muted-foreground">{t("groupAdmin.keys.empty")}</p>;
  }
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-sm" data-testid="group-keys-table">
        <thead>
          <TableHeadRow>
            <Th>{t("keys.table.key")}</Th>
            <Th>{t("keys.table.status")}</Th>
            <Th align="right">{t("keyPage.columns.requests")}</Th>
            <Th align="right">{t("keyPage.kpis.errors")}</Th>
            <Th align="right">{t("keyPage.columns.cost")}</Th>
            <Th>{t("keys.table.fullestLimit")}</Th>
            <Th>{t("keys.table.lastUsed")}</Th>
            <Th>{t("keys.table.expiry")}</Th>
            <Th><span className="sr-only">{t("keys.table.actions")}</span></Th>
          </TableHeadRow>
        </thead>
        <tbody>
          {keys.map((apiKey) => (
            <tr
              key={apiKey.id}
              data-testid="group-key-row"
              className="cursor-pointer border-b last:border-0 hover:bg-muted/50"
              onClick={() => onOpen(apiKey.id)}
            >
              <td className="max-w-[18rem] px-3 py-2">
                <button
                  type="button"
                  className="block max-w-full truncate text-left font-medium hover:underline"
                  onClick={(event) => {
                    event.stopPropagation();
                    onOpen(apiKey.id);
                  }}
                >
                  {apiKey.name}
                </button>
                <span className="block font-mono text-[11px] text-muted-foreground">{apiKey.prefix}</span>
                {apiKey.groupAdmin || apiKey.parentId || apiKey.isCurrent ? (
                  <div className="mt-1 flex flex-wrap gap-1">
                    {apiKey.groupAdmin ? <GroupAdminBadge className="text-[10px]" /> : null}
                    {apiKey.parentId ? (
                      <Badge variant="outline" className="text-[10px]">{t("groupAdmin.keys.fork")}</Badge>
                    ) : null}
                    {apiKey.isCurrent ? (
                      <Badge variant="secondary" className="text-[10px]">{t("groupAdmin.keys.you")}</Badge>
                    ) : null}
                  </div>
                ) : null}
              </td>
              <td className="px-3 py-2"><KeyStatusBadge status={apiKey.status} /></td>
              <td className="px-3 py-2 text-right tabular-nums">{formatNumber(apiKey.measures.requests)}</td>
              <td className={cn("px-3 py-2 text-right tabular-nums", apiKey.measures.errors > 0 && "text-red-600 dark:text-red-400")}>
                {formatNumber(apiKey.measures.errors)}
              </td>
              <td className="px-3 py-2 text-right tabular-nums">{usd(apiKey.measures.costUsd)}</td>
              <td className="px-3 py-2 text-xs"><MaxLimit percent={apiKey.maxLimitPercent} /></td>
              <td className="whitespace-nowrap px-3 py-2 text-xs">
                {agoLabel(apiKey.lastUsedAt) ?? <span className="text-muted-foreground">{t("keys.table.never")}</span>}
              </td>
              <td className="whitespace-nowrap px-3 py-2 text-xs"><Expiry apiKey={apiKey} /></td>
              <td className="px-3 py-2" onClick={(event) => event.stopPropagation()}>
                {apiKey.editable ? (
                  <GroupKeyActions apiKey={apiKey} groupLimits={groupLimits} models={models} layout="menu" />
                ) : null}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
