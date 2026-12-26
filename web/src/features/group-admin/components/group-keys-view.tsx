import { Plus } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { AlertMessage } from "@/components/alert-message";
import { Button } from "@/components/ui/button";
import { ApiKeyCreatedDialog } from "@/features/api-keys/components/api-key-created-dialog";
import { GroupKeyActions } from "@/features/group-admin/components/group-key-actions";
import { GroupKeyEditorDialog } from "@/features/group-admin/components/group-key-editor-dialog";
import { GroupKeysTable } from "@/features/group-admin/components/group-keys-table";
import { GroupSubstitutedModels } from "@/features/group-admin/components/group-substituted-models";
import { useGroupSummary } from "@/features/group-admin/hooks/use-group-admin";
import type { GroupAdminSummary } from "@/features/group-admin/schemas";
import { limitTemplateLabel } from "@/features/groups/groups-format";
import { Delta, Kpi } from "@/features/key-page/components/key-kpis-section";
import { PoolRemaining } from "@/features/key-page/components/key-limits-section";
import { KeyPage } from "@/features/key-page/components/key-page";
import { KeyPeriodPicker } from "@/features/key-page/components/key-period-picker";
import { CurrentBadge, KeyPageSkeleton, SectionCard } from "@/features/key-page/components/section-card";
import { useKeyPagePeriod } from "@/features/key-page/hooks/use-key-page";
import { clockOrDateLabel, countLabel, fractionPercent, usd } from "@/features/key-page/key-page-format";
import { browserTimeZone } from "@/features/key-page/period";
import { getErrorMessageOrNull } from "@/utils/errors";
import { formatNumber } from "@/utils/formatters";

/** The group's period totals against the previous period of equal length. */
function GroupKpis({ data }: { data: GroupAdminSummary }) {
  const { t } = useTranslation();
  const { summary, previous, period } = data;
  const tokens = summary.inputTokens + summary.outputTokens;
  const activeKeys = data.keys.filter((key) => key.measures.requests > 0).length;
  return (
    <section aria-labelledby="group-admin-kpis-title" className="rounded-xl border bg-card p-4">
      <div className="mb-3 flex flex-wrap items-baseline justify-between gap-2">
        <h2 id="group-admin-kpis-title" className="text-[13px] font-medium uppercase tracking-wider text-muted-foreground">
          {t("keyPage.kpis.title")}
        </h2>
        <p className="text-[11px] tabular-nums text-muted-foreground">
          {t("keyPage.kpis.comparedWith", { from: period.previousStart, to: period.previousEnd })}
        </p>
      </div>
      <div className="grid grid-cols-2 gap-4 md:grid-cols-3 xl:grid-cols-5">
        <Kpi label={t("keyPage.kpis.requests")} value={formatNumber(summary.requests)}>
          <Delta current={summary.requests} previous={previous?.requests ?? null} format={formatNumber} />
        </Kpi>
        <Kpi label={t("keyPage.kpis.errors")} value={formatNumber(summary.errors)}>
          <Delta current={summary.errors} previous={previous?.errors ?? null} format={formatNumber} />
          {" · "}
          {t("keyPage.kpis.errorRate", { value: fractionPercent(summary.requests > 0 ? summary.errors / summary.requests : null) })}
        </Kpi>
        <Kpi label={t("keyPage.kpis.cost")} value={usd(summary.costUsd)}>
          <Delta current={summary.costUsd} previous={previous?.costUsd ?? null} format={usd} />
        </Kpi>
        <Kpi label={t("keyPage.kpis.tokens")} value={countLabel(tokens)}>
          <Delta
            current={tokens}
            previous={previous ? previous.inputTokens + previous.outputTokens : null}
            format={countLabel}
          />
        </Kpi>
        <Kpi label={t("groupAdmin.kpis.activeKeys")} value={formatNumber(activeKeys)}>
          {t("groupAdmin.kpis.ofKeys", { count: data.keys.length })}
        </Kpi>
      </div>
    </section>
  );
}

/** The group's per-key limits (the ceiling of own limits) and its remaining quota. */
function GroupRemaining({ data }: { data: GroupAdminSummary }) {
  const { t } = useTranslation();
  const { group, pool } = data;
  return (
    <SectionCard id="group-admin-remaining" title={t("groupAdmin.remaining.title")} badge={<CurrentBadge />}>
      <div className="space-y-3 p-4">
        <div className="space-y-1 text-sm">
          <p className="text-[11px] font-medium uppercase tracking-wider text-muted-foreground">{t("groupAdmin.remaining.keyLimits")}</p>
          {group.limits.length > 0 ? (
            <ul className="flex flex-wrap gap-x-4 gap-y-1" aria-label={t("groupAdmin.remaining.keyLimits")}>
              {group.limits.map((rule) => (
                <li key={`${rule.limitType}:${rule.limitWindow}:${rule.modelFilter ?? ""}`} className="tabular-nums">
                  {limitTemplateLabel(rule, t)}
                </li>
              ))}
            </ul>
          ) : (
            <p className="text-muted-foreground">{t("groups.limits.none")}</p>
          )}
          <p className="text-xs text-muted-foreground">{t("groupAdmin.remaining.ceilingNote")}</p>
        </div>
        {pool ? <PoolRemaining pool={pool} /> : (
          <p className="text-sm text-muted-foreground">{t("groupAdmin.remaining.accounts", { count: group.accountCount })}</p>
        )}
      </div>
    </SectionCard>
  );
}

/**
 * The Keys view of the group dashboard (R15): one period picker in the URL,
 * the period KPIs, the group's limits and remaining quota, and its keys with
 * create and per-key actions. A key opens its page in group mode, with the
 * actions only when the group administrator may change it (R16).
 */
export function GroupKeysView({
  selectedKeyId,
  onSelect,
  onExit,
  onGroupName,
}: {
  selectedKeyId: string | null;
  onSelect: (keyId: string | null) => void;
  onExit: (message?: string) => void;
  /** The group's current name from each summary read, for the header. */
  onGroupName?: (name: string) => void;
}) {
  const { t } = useTranslation();
  const { period, setPeriod } = useKeyPagePeriod();
  const timezone = useMemo(() => browserTimeZone(), []);
  const query = useGroupSummary(period, timezone);
  const [creating, setCreating] = useState(false);
  const [secret, setSecret] = useState<string | null>(null);
  const data = query.data;
  const groupLimits = data?.group.limits ?? [];
  const models = data?.models ?? [];
  const groupName = data?.group.name;
  useEffect(() => {
    if (groupName !== undefined) onGroupName?.(groupName);
  }, [groupName, onGroupName]);

  if (selectedKeyId) {
    const row = data?.keys.find((key) => key.id === selectedKeyId);
    return (
      <KeyPage
        key={selectedKeyId}
        mode="group"
        keyId={selectedKeyId}
        onExit={onExit}
        onBack={() => onSelect(null)}
        actions={
          row?.editable ? (
            <GroupKeyActions apiKey={row} groupLimits={groupLimits} models={models} layout="buttons" onDeleted={() => onSelect(null)} />
          ) : null
        }
      />
    );
  }

  const errorMessage = getErrorMessageOrNull(query.error) ?? t("groupAdmin.loadFailed");
  return (
    <div className="space-y-4">
      <KeyPeriodPicker period={period} timezone={timezone} onChange={setPeriod} />
      {query.isError ? (
        <div className="flex flex-wrap items-center gap-3 rounded-xl border bg-card p-3" role="alert">
          <AlertMessage variant="error">
            {data ? t("keyPage.staleSince", { time: clockOrDateLabel(data.generatedAt), error: errorMessage }) : errorMessage}
          </AlertMessage>
          <Button type="button" variant="outline" size="sm" onClick={() => void query.refetch()} disabled={query.isFetching}>
            {t("common.actions.retry")}
          </Button>
        </div>
      ) : null}
      {!data ? (
        query.isError ? null : <KeyPageSkeleton />
      ) : (
        <>
          <GroupSubstitutedModels models={data.group.substitutedModels} />
          <GroupKpis data={data} />
          <GroupRemaining data={data} />
          <SectionCard
            id="group-admin-keys"
            title={t("groupAdmin.keys.title")}
            actions={
              <Button type="button" size="sm" className="h-7 gap-1.5 text-xs" onClick={() => setCreating(true)}>
                <Plus className="h-3.5 w-3.5" aria-hidden="true" />
                {t("groupAdmin.keys.create")}
              </Button>
            }
          >
            <GroupKeysTable keys={data.keys} groupLimits={groupLimits} models={models} onOpen={onSelect} />
          </SectionCard>
        </>
      )}
      {creating ? (
        <GroupKeyEditorDialog
          apiKey={null}
          groupLimits={groupLimits}
          models={models}
          onClose={() => setCreating(false)}
          onCreated={setSecret}
        />
      ) : null}
      <ApiKeyCreatedDialog
        open={secret !== null}
        apiKey={secret}
        onOpenChange={(open) => {
          if (!open) setSecret(null);
        }}
      />
    </div>
  );
}
