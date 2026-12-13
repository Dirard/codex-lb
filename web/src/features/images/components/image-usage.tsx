import { Pencil, Plus } from "lucide-react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { ImagesOnlyBadge } from "@/features/api-keys/components/image-access";
import type { ImageMetrics, ImageSummary } from "@/features/images/api";
import { Kpi } from "@/features/key-page/components/key-kpis-section";
import { costLabel } from "@/features/reports/report-format";
import { cn } from "@/lib/utils";
import { formatNumber } from "@/utils/formatters";

// Failed and cancelled requests already count towards their operation.
const measures = [
  { label: "reports.summary.requests", value: (m: ImageMetrics) => formatNumber(m.generations + m.edits) },
  { label: "images.generations", value: (m: ImageMetrics) => formatNumber(m.generations) },
  { label: "images.edits", value: (m: ImageMetrics) => formatNumber(m.edits) },
  { label: "keyPage.lifetime.failed", value: (m: ImageMetrics) => formatNumber(m.failed) },
  { label: "reports.summary.cancelled", value: (m: ImageMetrics) => formatNumber(m.cancelled) },
  { label: "reports.summary.cost", value: (m: ImageMetrics) => costLabel(m.costMicrodollars / 1_000_000) },
];

export function ImageTotals({ totals }: { totals: ImageMetrics }) {
  const { t } = useTranslation();
  return (
    <div className="grid grid-cols-2 gap-4 p-4 sm:grid-cols-3 lg:grid-cols-6">
      {measures.map(({ label, value }) => <Kpi key={label} label={t(label)} value={value(totals)} />)}
    </div>
  );
}

type UsageRow = ImageSummary["groups"][number] | ImageSummary["keys"][number];

function Access({ row }: { row: UsageRow }) {
  const { t } = useTranslation();
  if (row.id === null) return <span className="text-muted-foreground">{t("images.perKey")}</span>;
  if (row.imagesOnly) return <ImagesOnlyBadge />;
  if ("effectiveImagesOnly" in row && row.effectiveImagesOnly) {
    return <Badge variant="outline" className="whitespace-normal" title={t("imageAccess.inherited")}>{t("imageAccess.inheritedOnly")}</Badge>;
  }
  return <span className="text-muted-foreground">{t("images.general")}</span>;
}

function RowLabel({ row, onCreateKey }: { row: UsageRow; onCreateKey?: (groupId: string | null) => void }) {
  const { t } = useTranslation();
  const name = row.id === null ? t("groups.table.ungrouped") : row.name;
  const path = "keyCount" in row ? "/groups?selected=" : "/keys/";
  return (
    <div className="flex items-center justify-between gap-2">
      <div className="min-w-0">
        {row.id === null ? name : (
          <Link
            to={path + encodeURIComponent(row.id)}
            className="flex items-center gap-1.5 hover:underline"
            title={name}
          >
            <span className="truncate">{name}</span>
            <Pencil aria-hidden="true" className="size-3 shrink-0 text-muted-foreground" />
          </Link>
        )}
        <div className="truncate text-[11px] font-normal text-muted-foreground">
          {"keyCount" in row ? t("keys.filters.total", { count: row.keyCount }) : (
            <>
              <span className="font-mono">{row.prefix}</span>
              {" · "}{row.groupName ?? row.groupId ?? t("keys.filters.ungrouped")}
            </>
          )}
        </div>
      </div>
      {onCreateKey ? (
        <Button
          type="button"
          size="sm"
          variant="outline"
          className="text-xs max-lg:size-8 lg:h-7"
          aria-label={t("images.createKeyFor", { name })}
          title={t("images.createKeyFor", { name })}
          onClick={() => onCreateKey(row.id)}
        >
          <Plus aria-hidden="true" />
          <span className="max-lg:hidden">{t("keys.filters.create")}</span>
        </Button>
      ) : null}
    </div>
  );
}

type ImageUsageTableProps =
  | { groups: ImageSummary["groups"]; onCreateKey: (groupId: string | null) => void }
  | { keys: ImageSummary["keys"] };

export function ImageUsageTable(props: ImageUsageTableProps) {
  const { t } = useTranslation();
  const byGroup = "groups" in props;
  const rows = byGroup ? props.groups : props.keys;
  return (
    <div className={cn("overflow-auto rounded-b-xl", byGroup ? "max-h-80" : "max-h-[65dvh]")}>
      <table className="w-full text-sm max-lg:block" aria-label={t(byGroup ? "groups.title" : "keys.page.title")}>
        <thead className="top-0 z-10 bg-card max-lg:sr-only lg:sticky">
          <tr className="border-b text-left text-[11px] uppercase tracking-wider text-muted-foreground">
            <th scope="col" className="w-1/4 px-4 py-2 font-medium">{t(byGroup ? "groups.columns.name" : "keys.table.key")}</th>
            <th scope="col" className="w-1/6 p-2 font-medium">{t("images.access")}</th>
            {measures.map(({ label }) => (
              <th key={label} scope="col" className="p-2 text-right font-medium last:pr-4">{t(label)}</th>
            ))}
          </tr>
        </thead>
        <tbody className="max-lg:block">
          {rows.map((row) => (
            <tr
              key={row.id ?? "__ungrouped__"}
              className="border-b last:border-0 hover:bg-muted/30 max-lg:grid max-lg:grid-cols-6 max-lg:items-center max-lg:gap-y-2 max-lg:p-3"
            >
              <th scope="row" className="min-w-0 text-left font-medium max-lg:col-span-3 lg:max-w-[16rem] lg:px-4 lg:py-2">
                <RowLabel row={row} onCreateKey={byGroup ? props.onCreateKey : undefined} />
              </th>
              <td className="text-xs max-lg:col-span-3 max-lg:pl-2 max-lg:text-right lg:p-2">
                <Access row={row} />
                {"status" in row ? (
                  <div className={cn("text-[11px]", row.status === "active" ? "text-emerald-700 dark:text-emerald-400" : "text-muted-foreground")}>
                    {t(`common.states.${row.status}`, { defaultValue: row.status })}
                  </div>
                ) : null}
              </td>
              {measures.map(({ label, value }) => (
                <td
                  key={label}
                  className={cn(
                    "tabular-nums last:font-medium max-lg:col-span-2 lg:p-2 lg:text-right lg:last:pr-4",
                    label === "keyPage.lifetime.failed" && row.usage.failed > 0 && "text-destructive",
                  )}
                >
                  <span className="block text-[11px] text-muted-foreground lg:hidden" aria-hidden="true">{t(label)}</span>
                  {value(row.usage)}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
