import { useQuery } from "@tanstack/react-query";
import { ChevronLeft, ChevronRight, FolderPlus, Plus, RefreshCw, Search, X } from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { AlertMessage } from "@/components/alert-message";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { fetchImageSummary, IMAGE_KEYS_PAGE_SIZE, IMAGE_PERIODS, type ImageSummaryParams } from "@/features/images/api";
import { ImageCreateDialogs, type ImageCreation } from "@/features/images/components/image-create-dialogs";
import { ImageTotals, ImageUsageTable } from "@/features/images/components/image-usage";
import { clockLabel } from "@/features/overview/overview-format";
import { getErrorMessageOrNull } from "@/utils/errors";
import { formatDateTimeInline } from "@/utils/formatters";

const ANY_GROUP = "__any__";
const heading = "text-[13px] font-medium uppercase tracking-wider text-muted-foreground";
const empty = "p-5 text-center text-sm text-muted-foreground";

function KeyPagination({ offset, total, onChange }: { offset: number; total: number; onChange: (offset: number) => void }) {
  const { t } = useTranslation();
  if (total <= IMAGE_KEYS_PAGE_SIZE && !offset) return null;
  const page = Math.floor(offset / IMAGE_KEYS_PAGE_SIZE) + 1;
  const pages = Math.ceil(total / IMAGE_KEYS_PAGE_SIZE);
  return (
    <nav className="flex flex-wrap items-center justify-end gap-2 border-t px-4 py-2 text-xs text-muted-foreground" aria-label={t("keys.page.pagination")}>
      {page <= pages ? <span className="tabular-nums">{t("keys.page.pageOf", { page, pages })}</span> : null}
      <Button type="button" size="sm" variant="outline" className="h-7 text-xs" disabled={!offset} onClick={() => onChange(offset - IMAGE_KEYS_PAGE_SIZE)}>
        <ChevronLeft aria-hidden="true" />
        {t("keys.page.previous")}
      </Button>
      <Button type="button" size="sm" variant="outline" className="h-7 text-xs" disabled={page >= pages} onClick={() => onChange(offset + IMAGE_KEYS_PAGE_SIZE)}>
        {t("keys.page.next")}
        <ChevronRight aria-hidden="true" />
      </Button>
    </nav>
  );
}

export function ImagesPage() {
  const { t } = useTranslation();
  const [creating, setCreating] = useState<ImageCreation>(null);
  const [params, setParams] = useState<ImageSummaryParams>({ days: 7, offset: 0, q: "", groupId: "" });
  const [search, setSearch] = useState("");
  useEffect(() => {
    const q = search.trim();
    if (q === params.q) return;
    const timer = window.setTimeout(() => setParams((current) => ({ ...current, q, offset: 0 })), 300);
    return () => window.clearTimeout(timer);
  }, [search, params.q]);

  const summary = useQuery({
    queryKey: ["images", "summary", params],
    queryFn: ({ signal }) => fetchImageSummary(params, signal),
    refetchInterval: 60_000,
    staleTime: 10_000,
    // Keep global totals and groups visible while changing the key filters.
    placeholderData: (previous) => previous?.days === params.days ? previous : undefined,
  });
  const data = summary.data;
  const page = summary.isPlaceholderData ? undefined : data;
  const filtered = Boolean(params.q || params.groupId);
  const error = getErrorMessageOrNull(summary.error) ?? t("images.loadFailed");
  const createKey = (groupId: string | null) => setCreating({ groupId });

  return (
    <div className="animate-fade-in-up space-y-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight">{t("images.title")}</h1>
          <p className="mt-1 text-xs text-muted-foreground">{t("images.subtitle")}</p>
        </div>
        <div className="flex flex-wrap gap-2">
          <Button type="button" size="sm" variant="outline" className="text-xs" onClick={() => setCreating("group")}>
            <FolderPlus aria-hidden="true" />
            {t("groups.create")}
          </Button>
          <Button type="button" size="sm" className="text-xs" onClick={() => createKey(params.groupId || null)}>
            <Plus aria-hidden="true" />
            {t("keys.filters.create")}
          </Button>
        </div>
      </div>

      {summary.isError ? (
        <div role="alert" className="flex flex-wrap items-center gap-2">
          <AlertMessage variant="error">
            {data ? t("groups.staleSince", { time: clockLabel(data.generatedAt), error }) : error}
          </AlertMessage>
          <Button type="button" variant="outline" size="sm" disabled={summary.isFetching} onClick={() => void summary.refetch()}>
            {t("common.actions.retry")}
          </Button>
        </div>
      ) : null}

      <section className="rounded-xl border bg-card" aria-labelledby="image-activity">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-2">
          <div className="flex flex-wrap items-baseline gap-x-3">
            <h2 id="image-activity" className={heading}>{t("images.activity")}</h2>
            {data ? <span className="text-xs tabular-nums text-muted-foreground">
              {formatDateTimeInline(data.since)} – {formatDateTimeInline(data.generatedAt)}
            </span> : null}
          </div>
          <div className="flex flex-wrap items-center gap-1" role="group" aria-label={t("requests.period")}>
            {IMAGE_PERIODS.map((days) => (
              <Button
                key={days}
                type="button"
                size="sm"
                className="h-7 px-2 text-xs"
                variant={params.days === days ? "secondary" : "ghost"}
                aria-pressed={params.days === days}
                onClick={() => setParams({ ...params, days, offset: 0 })}
              >
                {t(`requests.timeframes.${days === 1 ? "24h" : `${days}d`}`)}
              </Button>
            ))}
            <Button
              type="button"
              size="icon-sm"
              variant="ghost"
              aria-label={t("groups.refresh")}
              title={t("groups.refresh")}
              disabled={summary.isFetching}
              onClick={() => void summary.refetch()}
            >
              <RefreshCw aria-hidden="true" className={summary.isFetching ? "animate-spin" : undefined} />
            </Button>
          </div>
        </div>
        {data ? <ImageTotals totals={data.totals} /> : summary.isPending ? <Skeleton className="m-4 h-12" /> : null}
      </section>

      {data ? (
        <section className="rounded-xl border bg-card" aria-labelledby="image-groups">
          <h2 id="image-groups" className={`${heading} border-b px-4 py-3`}>{t("groups.title")}</h2>
          {data.groups.length ? (
            <ImageUsageTable groups={data.groups} onCreateKey={createKey} />
          ) : <p className={empty}>{t("images.noGroups")}</p>}
        </section>
      ) : summary.isPending ? <Skeleton className="h-32 rounded-xl" /> : null}

      <section className="rounded-xl border bg-card" aria-labelledby="image-keys">
        <div className="flex flex-wrap items-center gap-2 border-b px-4 py-2">
          <h2 id="image-keys" className={`${heading} mr-auto`}>
            {t("keys.page.title")}
            {page ? <span className="ml-2 tabular-nums">{page.totalKeys}</span> : null}
          </h2>
          <div className="relative w-full sm:w-60">
            <Search aria-hidden="true" className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              value={search}
              onChange={(event) => setSearch(event.target.value)}
              maxLength={256}
              className="h-8 pl-8 text-xs"
              placeholder={t("keys.filters.search")}
              aria-label={t("keys.filters.search")}
            />
          </div>
          <Select
            value={params.groupId || ANY_GROUP}
            onValueChange={(value) => setParams({ ...params, groupId: value === ANY_GROUP ? "" : value, offset: 0 })}
          >
            <SelectTrigger size="sm" className="w-44 text-xs" aria-label={t("keys.filters.group")}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={ANY_GROUP}>{t("keys.filters.anyGroup")}</SelectItem>
              {params.groupId && !data?.groups.some((group) => group.id === params.groupId) ? (
                <SelectItem value={params.groupId}>{params.groupId}</SelectItem>
              ) : null}
              {data?.groups.map((group) => group.id === null ? null : (
                <SelectItem key={group.id} value={group.id}>{group.name}</SelectItem>
              ))}
            </SelectContent>
          </Select>
          {filtered || search ? (
            <Button
              type="button"
              size="sm"
              variant="ghost"
              className="text-xs"
              onClick={() => {
                setSearch("");
                setParams({ ...params, q: "", groupId: "", offset: 0 });
              }}
            >
              <X aria-hidden="true" />
              {t("keys.filters.reset")}
            </Button>
          ) : null}
        </div>
        {page ? (
          <>
            {page.keys.length ? <ImageUsageTable keys={page.keys} /> : (
              <p className={empty}>{t(filtered ? "keys.page.noMatches" : "images.noKeys")}</p>
            )}
            <KeyPagination offset={params.offset} total={page.totalKeys} onChange={(offset) => setParams({ ...params, offset })} />
          </>
        ) : summary.isFetching ? <Skeleton className="m-4 h-32" /> : null}
      </section>

      <ImageCreateDialogs creating={creating} onClose={() => setCreating(null)} />
    </div>
  );
}
