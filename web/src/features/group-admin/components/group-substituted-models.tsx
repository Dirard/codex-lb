import { TriangleAlert } from "lucide-react";
import { useTranslation } from "react-i18next";

import type { GroupSubstitutedModel } from "@/features/group-admin/schemas";
import { CurrentBadge } from "@/features/key-page/components/section-card";

/**
 * The notice of the group's report (R18): the models that accounts of the
 * group currently get a weaker one for, and on how many of them. Accounts
 * about which nothing current is known are counted too, so that the numbers
 * add up; they may have answered, but only in ways that prove nothing.
 */
export function GroupSubstitutedModels({ models }: { models: GroupSubstitutedModel[] }) {
  const { t } = useTranslation();
  if (models.length === 0) return null;
  return (
    <section aria-labelledby="group-admin-substituted-title" className="space-y-2 rounded-xl border border-amber-500/25 bg-amber-500/10 p-4">
      <div className="flex flex-wrap items-center gap-2">
        <h2
          id="group-admin-substituted-title"
          className="flex items-center gap-1.5 text-[13px] font-medium uppercase tracking-wider text-amber-700 dark:text-amber-300"
        >
          <TriangleAlert className="h-3.5 w-3.5" aria-hidden="true" />
          {t("accounts.substitutedModels.title")}
        </h2>
        <CurrentBadge />
      </div>
      <ul className="space-y-1 text-sm">
        {models.map((entry) => (
          <li key={entry.model} className="flex flex-wrap items-baseline gap-x-3 gap-y-0.5">
            <span className="break-words font-medium">{entry.model}</span>
            <span className="text-xs tabular-nums text-muted-foreground">
              {t("groupAdmin.substituted.counts", { substituted: entry.substituted, genuine: entry.genuine })}
              {entry.unknown > 0 ? ` · ${t("groupAdmin.substituted.unknown", { count: entry.unknown })}` : null}
            </span>
          </li>
        ))}
      </ul>
      <p className="text-xs text-muted-foreground">{t("groupAdmin.substituted.hint")}</p>
    </section>
  );
}
