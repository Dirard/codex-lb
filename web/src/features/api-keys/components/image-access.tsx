import { ImageIcon } from "lucide-react";
import { useId } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { Switch } from "@/components/ui/switch";

export function ImagesOnlyBadge() {
  const { t } = useTranslation();
  return (
    <Badge variant="outline" className="border-sky-500/30 bg-sky-500/10 text-[10px] text-sky-700 dark:text-sky-300">
      <ImageIcon aria-hidden="true" />
      {t("imageAccess.only")}
    </Badge>
  );
}

type ImagesOnlySwitchProps = {
  scope: "key" | "group";
  checked: boolean;
  inherited?: boolean;
  disabled?: boolean;
  onChange: (checked: boolean) => void;
};

/** Edit the key or group's own restriction independently of inherited access. */
export function ImagesOnlySwitch({ scope, checked, inherited, disabled, onChange }: ImagesOnlySwitchProps) {
  const { t } = useTranslation();
  const id = useId();
  return (
    <div className="flex items-start justify-between gap-3 rounded-md border p-2">
      <div className="space-y-1">
        <label htmlFor={id} className="cursor-pointer text-sm font-medium">{t("imageAccess.only")}</label>
        <div id={`${id}-hint`} className="space-y-1 text-xs text-muted-foreground">
          <p>{scope === "group" ? t("imageAccess.groupHint") : t("imageAccess.keyHint")}</p>
          {inherited ? <p className="font-medium text-sky-700 dark:text-sky-300">{t("imageAccess.inherited")}</p> : null}
        </div>
      </div>
      <Switch
        id={id}
        aria-describedby={`${id}-hint`}
        checked={checked}
        disabled={disabled}
        onCheckedChange={onChange}
      />
    </div>
  );
}
