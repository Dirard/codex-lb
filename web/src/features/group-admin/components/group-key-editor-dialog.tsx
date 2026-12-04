import { useMemo, useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";

import { AlertMessage } from "@/components/alert-message";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ExpiryPicker } from "@/features/api-keys/components/expiry-picker";
import { LimitRulesEditor } from "@/features/api-keys/components/limit-rules-editor";
import {
  hasLimitRuleChanges,
  normalizeLimitRules,
  rulesAboveCeiling,
} from "@/features/api-keys/components/limit-rules-utils";
import { ModelMultiSelect } from "@/features/api-keys/components/model-multi-select";
import { ReasoningEffortsMultiSelect } from "@/features/api-keys/components/reasoning-efforts-multi-select";
import { RequestPoolEditor } from "@/features/api-keys/components/request-pool-editor";
import {
  parseRequestPool,
  requestPoolDraft,
  sameRequestPool,
  type RequestPoolDraft,
} from "@/features/api-keys/components/request-pool-utils";
import {
  REASONING_EFFORTS,
  type LimitOverride,
  type LimitRuleCreate,
  type ReasoningEffortType,
} from "@/features/api-keys/schemas";
import { groupAdminErrorMessage } from "@/features/group-admin/errors";
import { useGroupKeyMutations } from "@/features/group-admin/hooks/use-group-admin";
import type { GroupAdminKeyRow, GroupKeyCreateRequest, GroupKeyUpdateRequest } from "@/features/group-admin/schemas";
import { parseDate } from "@/utils/formatters";

type Draft = {
  name: string;
  expiresAt: Date | null;
  models: string[];
  efforts: ReasoningEffortType[];
  limits: LimitRuleCreate[];
  pool: RequestPoolDraft;
};

function ruleDrafts(rules: LimitOverride[]): LimitRuleCreate[] {
  return rules.map(({ limitType, limitWindow, maxValue, modelFilter }) => ({ limitType, limitWindow, maxValue, modelFilter }));
}

/** The known efforts of a key, in the editor's order. */
function effortsOf(values: string[]): ReasoningEffortType[] {
  const selected = new Set(values);
  return REASONING_EFFORTS.filter((effort) => selected.has(effort));
}

function draftOf(apiKey: GroupAdminKeyRow | null): Draft {
  return {
    name: apiKey?.name ?? "",
    expiresAt: parseDate(apiKey?.expiresAt),
    models: apiKey?.allowedModels ?? [],
    efforts: effortsOf(apiKey?.allowedReasoningEfforts ?? []),
    limits: ruleDrafts(apiKey?.limitOverrides ?? []),
    pool: requestPoolDraft(apiKey?.requestPool ?? null),
  };
}

function sameSet(left: string[], right: string[]): boolean {
  return left.length === right.length && left.every((value) => right.includes(value));
}

export type GroupKeyEditorDialogProps = {
  /** The key to change; null creates a key in the session's group. */
  apiKey: GroupAdminKeyRow | null;
  /** The group's rules: the ceiling of the key's own limits. */
  groupLimits: LimitOverride[];
  /** The model ids of the group summary. */
  models: string[];
  onClose: () => void;
  /** After a create: the plaintext key, shown once. */
  onCreated?: (secret: string) => void;
};

/**
 * The group administrator's key editor (R9, R13): name, expiry, allowed
 * models and efforts, own limits capped by the group's and the request pool.
 * It sends only these fields: every field on create, only the changed ones
 * on an edit. A server refusal stays in the dialog as a message.
 */
export function GroupKeyEditorDialog({ apiKey, groupLimits, models, onClose, onCreated }: GroupKeyEditorDialogProps) {
  const { t } = useTranslation();
  const { create, update } = useGroupKeyMutations();
  const [draft, setDraft] = useState(() => draftOf(apiKey));
  const [error, setError] = useState<string | null>(null);
  const ceiling = useMemo(() => ruleDrafts(groupLimits), [groupLimits]);
  const initialLimits = useMemo(() => ruleDrafts(apiKey?.limitOverrides ?? []), [apiKey]);
  // Only a new or raised own rule must stay within the group; a stored rule
  // above a group rule lowered since is capped and can be kept (R14).
  const aboveGroup = rulesAboveCeiling(draft.limits, ceiling, initialLimits).length > 0;
  const busy = create.isPending || update.isPending;
  const change = (patch: Partial<Draft>) => setDraft((current) => ({ ...current, ...patch }));

  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setError(null);
    const name = draft.name.trim();
    if (!name) {
      setError(t("apiKeys.validation.nameRequired"));
      return;
    }
    const requestPool = parseRequestPool(draft.pool);
    if (requestPool === undefined) return;
    if (aboveGroup) {
      setError(t("groupAdmin.errors.limit_above_group"));
      return;
    }
    const limitOverrides = normalizeLimitRules(draft.limits);
    const expiresAt = draft.expiresAt?.toISOString() ?? null;
    const fail = (failure: unknown) =>
      setError(groupAdminErrorMessage(t, failure, t(apiKey ? "apiKeys.toasts.updateFailed" : "apiKeys.toasts.createFailed")));

    if (!apiKey) {
      const payload: GroupKeyCreateRequest = { name };
      if (expiresAt) payload.expiresAt = expiresAt;
      if (draft.models.length > 0) payload.allowedModels = draft.models;
      if (draft.efforts.length > 0) payload.allowedReasoningEfforts = draft.efforts;
      if (limitOverrides.length > 0) payload.limitOverrides = limitOverrides;
      if (requestPool) payload.requestPool = requestPool;
      create.mutate(payload, {
        onSuccess: (result) => {
          toast.success(t("apiKeys.toasts.created"));
          onCreated?.(result.key);
          onClose();
        },
        onError: fail,
      });
      return;
    }

    const payload: GroupKeyUpdateRequest = {};
    if (name !== apiKey.name) payload.name = name;
    if (expiresAt !== (parseDate(apiKey.expiresAt)?.toISOString() ?? null)) payload.expiresAt = expiresAt;
    if (!sameSet(draft.models, apiKey.allowedModels)) payload.allowedModels = draft.models.length > 0 ? draft.models : null;
    if (!sameSet(draft.efforts, effortsOf(apiKey.allowedReasoningEfforts))) {
      payload.allowedReasoningEfforts = draft.efforts.length > 0 ? draft.efforts : null;
    }
    if (hasLimitRuleChanges(initialLimits, draft.limits)) payload.limitOverrides = limitOverrides;
    if (!sameRequestPool(requestPool, apiKey.requestPool)) payload.requestPool = requestPool;
    if (Object.keys(payload).length === 0) {
      onClose();
      return;
    }
    update.mutate(
      { keyId: apiKey.id, payload },
      {
        onSuccess: () => {
          toast.success(t("apiKeys.toasts.updated"));
          onClose();
        },
        onError: fail,
      },
    );
  };

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose(); }}>
      <DialogContent className="sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>{apiKey ? t("groupAdmin.editor.editTitle", { name: apiKey.name }) : t("groupAdmin.editor.createTitle")}</DialogTitle>
          <DialogDescription>{t("groupAdmin.editor.description")}</DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} noValidate>
          <div className="grid gap-x-6 sm:grid-cols-2">
            <div className="max-h-[55vh] space-y-3 overflow-y-auto overscroll-contain pl-1 pr-2">
              <h4 className="sticky top-0 bg-background pb-1 text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                {t("apiKeys.form.general")}
              </h4>
              <div className="space-y-1">
                <Label htmlFor="group-key-name">{t("apiKeys.form.name")}</Label>
                <Input
                  id="group-key-name"
                  value={draft.name}
                  maxLength={128}
                  autoComplete="off"
                  onChange={(event) => change({ name: event.target.value })}
                />
              </div>
              <div className="space-y-1">
                <div className="text-sm font-medium">{t("apiKeys.form.expiry")}</div>
                <ExpiryPicker value={draft.expiresAt} onChange={(expiresAt) => change({ expiresAt })} />
              </div>
              <div className="space-y-1">
                <div className="text-sm font-medium">{t("apiKeys.form.allowedModels")}</div>
                <ModelMultiSelect options={models} value={draft.models} onChange={(selected) => change({ models: selected })} />
              </div>
              <div className="space-y-1">
                <div className="text-sm font-medium">{t("apiKeys.form.allowedReasoningEfforts")}</div>
                <ReasoningEffortsMultiSelect value={draft.efforts} onChange={(efforts) => change({ efforts })} />
              </div>
            </div>
            <div className="max-h-[55vh] space-y-3 overflow-y-auto overscroll-contain pl-1 pr-2 max-sm:mt-3 max-sm:border-t max-sm:pt-3">
              <h4 className="sticky top-0 bg-background pb-1 text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                {t("apiKeys.form.limits")}
              </h4>
              <LimitRulesEditor
                label={t("apiKeys.ownLimits.title")}
                rules={draft.limits}
                ceiling={ceiling}
                stored={initialLimits}
                modelOptions={models}
                onChange={(limits) => change({ limits })}
              />
              <RequestPoolEditor idPrefix="group-key" value={draft.pool} onChange={(pool) => change({ pool })} />
            </div>
          </div>
          {error ? (
            <div role="alert" className="mt-3">
              <AlertMessage variant="error">{error}</AlertMessage>
            </div>
          ) : null}
          <DialogFooter className="mt-4">
            <Button type="button" variant="outline" disabled={busy} onClick={onClose}>{t("common.cancel")}</Button>
            <Button type="submit" disabled={busy || aboveGroup}>
              {apiKey ? t("common.actions.save") : t("common.actions.create")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
