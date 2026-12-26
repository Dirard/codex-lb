import { TriangleAlert } from "lucide-react";
import { useTranslation } from "react-i18next";

import type { SubstitutedModel } from "@/features/accounts/schemas";
import { useDateDisplayFormatStore } from "@/hooks/use-date-format";
import { cn } from "@/lib/utils";
import { formatDateTimeInline } from "@/utils/formatters";

type SubstitutedModelsProps = {
  models: SubstitutedModel[];
};

/**
 * The models of one table row that ChatGPT answers with a weaker one, with
 * the dates where no detail sheet shows them.
 */
export function SubstitutedModelsMark({ models, dates = false }: SubstitutedModelsProps & { dates?: boolean }) {
  const { t } = useTranslation();
  const dateDisplayFormat = useDateDisplayFormatStore((s) => s.dateDisplayFormat);
  if (models.length === 0) {
    return null;
  }
  return (
    <p
      className={cn("mt-0.5 flex items-start gap-1 text-[11px] text-amber-700 dark:text-amber-300", dates && "min-w-52")}
      title={t("accounts.substitutedModels.hint")}
      data-testid="substituted-models-mark"
    >
      <TriangleAlert className="mt-px h-3 w-3 shrink-0" aria-hidden="true" />
      <span>
        {t("accounts.substitutedModels.mark")}
        {models.map((entry) => (
          <span key={entry.model} className="block">
            <span className="whitespace-nowrap">{entry.model}</span>
            {dates ? (
              <span className="block text-muted-foreground">
                {t("accounts.substitutedModels.dates", {
                  since: formatDateTimeInline(entry.since, dateDisplayFormat),
                  checked: formatDateTimeInline(entry.checkedAt, dateDisplayFormat),
                })}
              </span>
            ) : null}
          </span>
        ))}
      </span>
    </p>
  );
}

/** Explains the mark: which models, since when, and what codex-lb does. */
export function SubstitutedModels({ models }: SubstitutedModelsProps) {
  const { t } = useTranslation();
  const dateDisplayFormat = useDateDisplayFormatStore((s) => s.dateDisplayFormat);
  if (models.length === 0) {
    return null;
  }
  return (
    <section
      className="space-y-3 rounded-lg border border-amber-500/25 bg-amber-500/10 p-4"
      aria-label={t("accounts.substitutedModels.title")}
    >
      <h3 className="flex items-center gap-1.5 text-xs font-semibold uppercase tracking-wider text-amber-700 dark:text-amber-300">
        <TriangleAlert className="h-3.5 w-3.5" aria-hidden="true" />
        {t("accounts.substitutedModels.title")}
      </h3>
      <p className="text-xs text-muted-foreground">{t("accounts.substitutedModels.hint")}</p>
      <dl className="space-y-2 text-xs">
        {models.map((entry) => (
          <div key={entry.model} className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5">
            <dt className="min-w-0 break-words font-medium">{entry.model}</dt>
            <dd className="text-muted-foreground">
              {t("accounts.substitutedModels.dates", {
                since: formatDateTimeInline(entry.since, dateDisplayFormat),
                checked: formatDateTimeInline(entry.checkedAt, dateDisplayFormat),
              })}
            </dd>
          </div>
        ))}
      </dl>
      <p className="text-xs text-muted-foreground">{t("accounts.substitutedModels.routing")}</p>
    </section>
  );
}
