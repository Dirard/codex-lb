import { ShieldCheck } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { cn } from "@/lib/utils";

/** Marks a key that administers its group (R17). */
export function GroupAdminBadge({ className }: { className?: string }) {
  const { t } = useTranslation();
  return (
    <Badge
      variant="outline"
      className={cn("border-violet-500/30 bg-violet-500/10 text-violet-700 dark:text-violet-300", className)}
    >
      <ShieldCheck aria-hidden="true" />
      {t("apiKeys.groupAdmin.badge")}
    </Badge>
  );
}
