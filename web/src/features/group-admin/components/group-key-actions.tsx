import { Ellipsis, Pencil } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";

import { ConfirmDialog } from "@/components/confirm-dialog";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { ApiKeyCreatedDialog } from "@/features/api-keys/components/api-key-created-dialog";
import type { LimitOverride } from "@/features/api-keys/schemas";
import { GroupKeyEditorDialog } from "@/features/group-admin/components/group-key-editor-dialog";
import { groupAdminErrorMessage } from "@/features/group-admin/errors";
import { useGroupKeyMutations } from "@/features/group-admin/hooks/use-group-admin";
import type { GroupAdminKeyRow } from "@/features/group-admin/schemas";

type Confirmation = "disable" | "regenerate" | "delete";

/**
 * The group administrator's actions on a key it may change (R9, R10): Edit,
 * Disable or Enable, Regenerate (the new secret shown once) and Delete, the
 * destructive ones after a confirmation. A table row shows them in a menu,
 * the key page as buttons.
 */
export function GroupKeyActions({
  apiKey,
  groupLimits,
  models,
  layout,
  onDeleted,
}: {
  apiKey: GroupAdminKeyRow;
  groupLimits: LimitOverride[];
  models: string[];
  layout: "menu" | "buttons";
  onDeleted?: () => void;
}) {
  const { t } = useTranslation();
  const { update, regenerate, remove } = useGroupKeyMutations();
  const [editing, setEditing] = useState(false);
  const [confirm, setConfirm] = useState<Confirmation | null>(null);
  const [secret, setSecret] = useState<string | null>(null);
  const busy = update.isPending || regenerate.isPending || remove.isPending;
  const disabled = apiKey.status === "disabled";
  const failed = (fallback: string) => (error: unknown) => toast.error(groupAdminErrorMessage(t, error, t(fallback)));

  const setActive = (isActive: boolean) =>
    update.mutate(
      { keyId: apiKey.id, payload: { isActive } },
      { onSuccess: () => toast.success(t("apiKeys.toasts.updated")), onError: failed("apiKeys.toasts.updateFailed") },
    );

  const confirmation: Record<Confirmation, { title: string; description: string; label: string; run: () => void }> = {
    disable: {
      title: t("overview.actions.disableConfirmTitle", { name: apiKey.name }),
      description: t("overview.actions.disableConfirmDescription"),
      label: t("common.actions.disable"),
      run: () => setActive(false),
    },
    regenerate: {
      title: t("keyPage.actions.regenerateTitle"),
      description: t("keyPage.actions.regenerateDescription"),
      label: t("common.actions.regenerate"),
      run: () =>
        regenerate.mutate(apiKey.id, {
          onSuccess: (result) => {
            toast.success(t("apiKeys.toasts.regenerated"));
            setSecret(result.key);
          },
          onError: failed("apiKeys.toasts.regenerateFailed"),
        }),
    },
    delete: {
      title: t("apiKeys.deleteDialog.title"),
      description: t("apiKeys.deleteDialog.description"),
      label: t("common.actions.delete"),
      run: () =>
        remove.mutate(apiKey.id, {
          onSuccess: () => {
            toast.success(t("apiKeys.toasts.deleted"));
            onDeleted?.();
          },
          onError: failed("apiKeys.toasts.deleteFailed"),
        }),
    },
  };
  const active = confirm ? confirmation[confirm] : null;
  const toggleActive = () => (disabled ? setActive(true) : setConfirm("disable"));

  return (
    <>
      {layout === "buttons" ? (
        <>
          <Button type="button" size="sm" variant="outline" className="h-8 gap-1.5 text-xs" disabled={busy} onClick={() => setEditing(true)}>
            <Pencil className="h-3.5 w-3.5" aria-hidden="true" />
            {t("common.actions.edit")}
          </Button>
          <Button type="button" size="sm" variant="outline" className="h-8 text-xs" disabled={busy} onClick={toggleActive}>
            {disabled ? t("common.actions.enable") : t("common.actions.disable")}
          </Button>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button type="button" size="icon-sm" variant="ghost" disabled={busy} aria-label={t("keyPage.actions.more")}>
                <Ellipsis className="size-4" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem onSelect={() => setConfirm("regenerate")}>{t("common.actions.regenerate")}</DropdownMenuItem>
              <DropdownMenuSeparator />
              <DropdownMenuItem variant="destructive" onSelect={() => setConfirm("delete")}>{t("common.actions.delete")}</DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </>
      ) : (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              type="button"
              size="icon-sm"
              variant="ghost"
              disabled={busy}
              aria-label={t("keys.table.rowActions", { name: apiKey.name })}
            >
              <Ellipsis className="size-4" />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuItem onSelect={() => setEditing(true)}>{t("common.actions.edit")}</DropdownMenuItem>
            <DropdownMenuItem onSelect={toggleActive}>
              {disabled ? t("common.actions.enable") : t("common.actions.disable")}
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={() => setConfirm("regenerate")}>{t("common.actions.regenerate")}</DropdownMenuItem>
            <DropdownMenuSeparator />
            <DropdownMenuItem variant="destructive" onSelect={() => setConfirm("delete")}>{t("common.actions.delete")}</DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      )}

      <ConfirmDialog
        open={active !== null}
        title={active?.title ?? ""}
        description={active?.description}
        confirmLabel={active?.label}
        confirmDisabled={busy}
        onOpenChange={(open) => {
          if (!open) setConfirm(null);
        }}
        onConfirm={() => {
          active?.run();
          setConfirm(null);
        }}
      />
      {editing ? (
        <GroupKeyEditorDialog apiKey={apiKey} groupLimits={groupLimits} models={models} onClose={() => setEditing(false)} />
      ) : null}
      <ApiKeyCreatedDialog
        open={secret !== null}
        apiKey={secret}
        onOpenChange={(open) => {
          if (!open) setSecret(null);
        }}
      />
    </>
  );
}
