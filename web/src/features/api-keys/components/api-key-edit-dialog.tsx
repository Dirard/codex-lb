import { useMemo, useReducer } from "react";
import { zodResolver } from "@hookform/resolvers/zod";
import { skipToken, useQuery } from "@tanstack/react-query";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Form, FormControl, FormField, FormItem, FormLabel, FormMessage } from "@/components/ui/form";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Checkbox } from "@/components/ui/checkbox";
import { Badge } from "@/components/ui/badge";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { GroupSelect } from "@/features/account-groups/components/group-select";
import { useAccountGroups } from "@/features/account-groups/hooks/use-account-groups";
import { useAccounts } from "@/features/accounts/hooks/use-accounts";
import { getApiKey } from "@/features/api-keys/api";
import { ExpiryPicker } from "@/features/api-keys/components/expiry-picker";
import { ImagesOnlySwitch } from "@/features/api-keys/components/image-access";
import { LimitRulesEditor } from "@/features/api-keys/components/limit-rules-editor";
import { AccountMultiSelect } from "@/features/api-keys/components/account-multi-select";
import { ModelMultiSelect } from "@/features/api-keys/components/model-multi-select";
import { ReasoningEffortsMultiSelect } from "@/features/api-keys/components/reasoning-efforts-multi-select";
import { UsageSectionsMultiSelect } from "@/features/api-keys/components/usage-sections-multi-select";
import { RequestPoolEditor } from "@/features/api-keys/components/request-pool-editor";
import {
  parseRequestPool,
  requestPoolDraft,
  sameRequestPool,
  type RequestPoolDraft,
} from "@/features/api-keys/components/request-pool-utils";
import { ModelSourceMultiSelect } from "@/features/model-sources/components/model-source-multi-select";
import { REASONING_EFFORTS } from "@/features/api-keys/schemas";
import type {
  ApiKey,
  ApiKeyUpdateRequest,
  LimitRuleCreate,
  LimitType,
  ReasoningEffortType,
  ServiceTierType,
  TrafficClass,
  TransportPolicyOverride,
} from "@/features/api-keys/schemas";
import { parseDate } from "@/utils/formatters";

import { hasLimitRuleChanges, normalizeLimitRules, rulesAboveCeiling } from "./limit-rules-utils";

const TRANSPORT_POLICY_FOLLOW_GLOBAL = "follow_global";
const TRANSPORT_POLICY_LABELS = {
  smart: "apiKeys.transport.smart",
  always_http: "apiKeys.transport.alwaysHttp",
  always_websocket: "apiKeys.transport.alwaysWebsocket",
} as const;

type FormValues = {
  name: string;
  isActive: boolean;
};

export type ApiKeyEditDialogProps = {
  open: boolean;
  busy: boolean;
  apiKey: ApiKey | null;
  onOpenChange: (open: boolean) => void;
  onSubmit: (payload: ApiKeyUpdateRequest) => Promise<void>;
};

type ApiKeyEditFormProps = {
  apiKey: ApiKey;
  busy: boolean;
  onSubmit: (payload: ApiKeyUpdateRequest) => Promise<void>;
  onClose: () => void;
};

function limitsToCreateRules(apiKey: ApiKey): LimitRuleCreate[] {
  return apiKey.limits.map((l) => ({
    limitType: l.limitType,
    limitWindow: l.limitWindow,
    maxValue: l.maxValue,
    modelFilter: l.modelFilter,
  }));
}

function overridesToCreateRules(apiKey: ApiKey): LimitRuleCreate[] {
  return apiKey.limitOverrides.map(({ limitType, limitWindow, maxValue, modelFilter }) => ({
    limitType,
    limitWindow,
    maxValue,
    modelFilter,
  }));
}

function hasSelectionChange(initialIds: string[], nextIds: string[]): boolean {
  if (initialIds.length !== nextIds.length) {
    return true;
  }

  const initialIdSet = new Set(initialIds);
  return nextIds.some((accountId) => !initialIdSet.has(accountId));
}

type ApiKeyEditDraft = {
  groupId: string | null;
  /** Until explicitly changed, follow the server's own setting across refetches. */
  imagesOnly?: boolean;
  selectedModels: string[];
  selectedAccountIds: string[];
  selectedSourceIds: string[];
  selectedReasoningEfforts: ReasoningEffortType[];
  clearSourceScope: boolean;
  usageSections: string;
  limitRules: LimitRuleCreate[];
  /** A grouped key's own limits below the group's (R13). */
  limitOverrides: LimitRuleCreate[];
  /** The key administers its group (R1); grouped non-fork keys only. */
  groupAdmin: boolean;
  expiresAt: Date | null;
  applyToCodexModel: boolean;
  enforcedModel: string;
  enforcedReasoningEffort: string;
  enforcedServiceTier: string;
  trafficClass: TrafficClass;
  transportPolicyOverride: TransportPolicyOverride | null;
  requestPool: RequestPoolDraft;
};

function createApiKeyEditDraft(apiKey: ApiKey): ApiKeyEditDraft {
  return {
    groupId: apiKey.groupId ?? null,
    selectedModels: apiKey.allowedModels || [],
    selectedAccountIds: apiKey.assignedAccountIds,
    selectedSourceIds: apiKey.assignedSourceIds,
    selectedReasoningEfforts: apiKey.allowedReasoningEfforts || [],
    clearSourceScope: false,
    usageSections: apiKey.usageSections,
    limitRules: limitsToCreateRules(apiKey),
    limitOverrides: overridesToCreateRules(apiKey),
    groupAdmin: apiKey.groupAdmin,
    expiresAt: parseDate(apiKey.expiresAt),
    applyToCodexModel: apiKey.applyToCodexModel,
    enforcedModel: apiKey.enforcedModel || "",
    enforcedReasoningEffort: apiKey.enforcedReasoningEffort || "none",
    enforcedServiceTier: apiKey.enforcedServiceTier || "none",
    trafficClass: apiKey.trafficClass || "foreground",
    transportPolicyOverride: apiKey.transportPolicyOverride,
    requestPool: requestPoolDraft(apiKey.requestPool),
  };
}

function apiKeyEditDraftReducer(
  state: ApiKeyEditDraft,
  patch: Partial<ApiKeyEditDraft>,
): ApiKeyEditDraft {
  return { ...state, ...patch };
}

function ApiKeyEditForm({ apiKey, busy, onSubmit, onClose }: ApiKeyEditFormProps) {
  const { t } = useTranslation();
  const { groupsQuery } = useAccountGroups();
  const { accountsQuery } = useAccounts();
  const formSchema = z.object({
    name: z.string().min(1, t("apiKeys.validation.nameRequired")),
    isActive: z.boolean(),
  });
  const form = useForm<FormValues>({
    resolver: zodResolver(formSchema),
    defaultValues: {
      name: apiKey.name,
      isActive: apiKey.isActive,
    },
  });

  const initialLimitRules = useMemo(() => limitsToCreateRules(apiKey), [apiKey]);
  const initialLimitOverrides = useMemo(() => overridesToCreateRules(apiKey), [apiKey]);
  const [draft, updateDraft] = useReducer(apiKeyEditDraftReducer, apiKey, createApiKeyEditDraft);
  const hasMalformedReasoningPolicy = apiKey.allowedReasoningEfforts?.length === 0;
  // A fork's scope and inherited settings are its parent's.
  const isFork = apiKey.fork !== null;
  const grouped = draft.groupId !== null;
  const groupChanged = draft.groupId !== (apiKey.groupId ?? null);
  const selectedGroup = grouped
    ? (groupsQuery.data ?? []).find((group) => group.id === draft.groupId) ?? null
    : null;
  const imagesOnly = draft.imagesOnly ?? apiKey.imagesOnly;
  // When the fork has its own restriction, its effective flag alone cannot
  // tell us whether clearing it will leave the parent's restriction in force.
  const parentId = apiKey.imagesOnly ? apiKey.fork?.parentId : undefined;
  const parent = useQuery({
    queryKey: ["api-keys", "detail", parentId],
    queryFn: parentId ? () => getApiKey(parentId) : skipToken,
  });
  const inherited = Boolean(
    selectedGroup?.imagesOnly ||
    (!groupChanged && !apiKey.imagesOnly && apiKey.effectiveImagesOnly) ||
    (parentId && parent.data?.effectiveImagesOnly),
  );
  const effectiveImagesOnly = imagesOnly || inherited;
  // The group's rules cap the key's own limits (R13). In the key's own group a
  // stored rule above a group rule lowered since is capped and can be kept;
  // only a new or raised rule must stay within the group (R14).
  const storedOverrides = groupChanged ? [] : initialLimitOverrides;
  const overridesAboveGroup =
    selectedGroup !== null && rulesAboveCeiling(draft.limitOverrides, selectedGroup.limits, storedOverrides).length > 0;
  const inheritedAccountLabels = selectedGroup
    ? selectedGroup.accountIds.map(
        (accountId) =>
          (accountsQuery.data ?? []).find((account) => account.accountId === accountId)?.email
          ?? accountId,
      )
    : [];

  const handleSubmit = async (values: FormValues) => {
    const requestPool = parseRequestPool(draft.requestPool);
    if (requestPool === undefined || overridesAboveGroup) {
      return;
    }
    const normalizedLimits = normalizeLimitRules(draft.limitRules);
    const normalizedOverrides = normalizeLimitRules(draft.limitOverrides);
    const shouldSubmitAssignedAccountIds =
      hasSelectionChange(apiKey.assignedAccountIds, draft.selectedAccountIds) ||
      (apiKey.accountAssignmentScopeEnabled && draft.selectedAccountIds.length === 0);
    // A source-scoped key whose assigned sources were all deleted comes back
    // as scopeEnabled=true with an empty id list (deny-all). Submitting an
    // empty list would make the backend disable scoping and silently broaden
    // the key to every source, so an empty->empty selection is only sent when
    // the user explicitly opts to remove the restriction.
    const shouldSubmitAssignedSourceIds =
      hasSelectionChange(apiKey.assignedSourceIds, draft.selectedSourceIds) ||
      (apiKey.sourceAssignmentScopeEnabled && draft.selectedSourceIds.length === 0 && draft.clearSourceScope);
    const payload: ApiKeyUpdateRequest = {
      name: values.name,
      ...(imagesOnly !== apiKey.imagesOnly ? { imagesOnly } : {}),
      allowedModels: draft.selectedModels.length > 0 ? draft.selectedModels : null,
      applyToCodexModel: draft.applyToCodexModel,
      enforcedModel: draft.enforcedModel.trim() ? draft.enforcedModel.trim() : null,
      enforcedReasoningEffort:
        draft.enforcedReasoningEffort === "none" ? null : draft.enforcedReasoningEffort as ReasoningEffortType,
      ...(draft.selectedReasoningEfforts.length > 0 ||
        (apiKey.allowedReasoningEfforts !== null && !hasMalformedReasoningPolicy)
        ? { allowedReasoningEfforts: draft.selectedReasoningEfforts.length > 0 ? draft.selectedReasoningEfforts : null }
        : {}),
      enforcedServiceTier: draft.enforcedServiceTier === "none" ? null : draft.enforcedServiceTier as ServiceTierType,
      ...(isFork
        ? {}
        : { trafficClass: draft.trafficClass, transportPolicyOverride: draft.transportPolicyOverride, usageSections: draft.usageSections }),
      expiresAt: draft.expiresAt?.toISOString() ?? null,
      isActive: values.isActive,
    };
    if (!isFork && !grouped && shouldSubmitAssignedAccountIds) {
      payload.assignedAccountIds = draft.selectedAccountIds;
    }
    if (!isFork && shouldSubmitAssignedSourceIds) {
      payload.assignedSourceIds = draft.selectedSourceIds;
    }
    if (!grouped && hasLimitRuleChanges(initialLimitRules, draft.limitRules)) {
      payload.limits = normalizedLimits;
    }
    if (!isFork && groupChanged) {
      payload.groupId = draft.groupId;
    }
    // The group admin role and limit overrides belong to a group. A move
    // clears them unless this request sets them again (R2).
    if (grouped && !isFork && (groupChanged ? draft.groupAdmin : draft.groupAdmin !== apiKey.groupAdmin)) {
      payload.groupAdmin = draft.groupAdmin;
    }
    if (
      grouped &&
      !isFork &&
      (groupChanged ? normalizedOverrides.length > 0 : hasLimitRuleChanges(initialLimitOverrides, draft.limitOverrides))
    ) {
      payload.limitOverrides = normalizedOverrides;
    }
    if (!sameRequestPool(requestPool, apiKey.requestPool)) {
      payload.requestPool = requestPool;
    }
    try {
      await onSubmit(payload);
    } catch {
      return;
    }
    onClose();
  };

  return (
    <Form {...form}>
      <form onSubmit={form.handleSubmit(handleSubmit)}>
        <div className="grid gap-x-6 sm:grid-cols-2">
          {/* Left column — General */}
          <div className="space-y-3 pl-1 pr-2 sm:max-h-[55vh] sm:overflow-y-auto sm:overscroll-contain">
            <h4 className="sticky top-0 bg-background pb-1 text-xs font-semibold uppercase tracking-wider text-muted-foreground">{t("apiKeys.form.general")}</h4>

            <FormField
              control={form.control}
              name="name"
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t("apiKeys.form.name")}</FormLabel>
                  <FormControl>
                    <Input {...field} autoComplete="off" />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />

            {isFork ? (
              <div role="note" className="space-y-1 rounded-md border p-2 text-xs">
                <p className="font-medium">{t("apiKeys.fork.title", { name: apiKey.fork?.parentName || apiKey.fork?.parentId })}</p>
                <p className="text-muted-foreground">{t("apiKeys.fork.inherited")}</p>
              </div>
            ) : null}

            <ImagesOnlySwitch
              scope="key"
              checked={imagesOnly}
              inherited={inherited}
              disabled={busy}
              onChange={(imagesOnly) => updateDraft({ imagesOnly })}
            />

            <div className="space-y-1">
              <div className="text-sm font-medium">{t("apiKeys.form.allowedModels")}</div>
              <ModelMultiSelect
                imagesOnly={effectiveImagesOnly}
                value={draft.selectedModels}
                onChange={(selectedModels) => updateDraft({ selectedModels })}
              />
            </div>

            <div className="flex items-center gap-2 rounded-md border p-2 text-sm">
              <Checkbox
                id="edit-api-key-apply-to-codex-model"
                checked={draft.applyToCodexModel}
                onCheckedChange={(checked) => updateDraft({ applyToCodexModel: checked === true })}
              />
              <label htmlFor="edit-api-key-apply-to-codex-model" className="cursor-pointer">
                {t("apiKeys.form.applyToCodexModel")}
              </label>
            </div>

            {!isFork ? (
              <>
            <div className="space-y-1">
              <label htmlFor="edit-api-key-group" className="text-sm font-medium">{t("apiKeys.form.group")}</label>
              <GroupSelect
                groupsQuery={groupsQuery}
                value={draft.groupId}
                // A move resets the group admin role and limits. Image access stays with the key.
                onChange={(groupId) => updateDraft({ groupId, groupAdmin: false, limitOverrides: [] })}
                id="edit-api-key-group"
              />
            </div>

            {grouped ? (
              <div className="flex items-start justify-between gap-3 rounded-md border p-2">
                <div className="space-y-0.5">
                  <label htmlFor="edit-api-key-group-admin" className="text-sm font-medium">
                    {t("apiKeys.groupAdmin.switch")}
                  </label>
                  <p className="text-xs text-muted-foreground">
                    {t(effectiveImagesOnly ? "imageAccess.adminPaused" : "apiKeys.groupAdmin.hint")}
                  </p>
                </div>
                <Switch
                  id="edit-api-key-group-admin"
                  checked={draft.groupAdmin}
                  disabled={effectiveImagesOnly && !draft.groupAdmin}
                  onCheckedChange={(groupAdmin) => updateDraft({ groupAdmin })}
                />
              </div>
            ) : null}

            <div className="space-y-1">
              <div className="text-sm font-medium">{t("apiKeys.form.assignedAccounts")}</div>
              {grouped ? (
                <div className="space-y-2">
                  <p className="rounded-md border p-2 text-xs text-muted-foreground">
                    {t("apiKeys.form.managedByGroup")}
                  </p>
                  <div className="flex flex-wrap gap-1">
                    {inheritedAccountLabels.map((label) => (
                      <Badge key={label} variant="secondary" className="text-xs">
                        {label}
                      </Badge>
                    ))}
                    {selectedGroup && selectedGroup.accountIds.length === 0 ? (
                      <p className="text-xs text-muted-foreground">{t("apiKeys.accountSelect.empty")}</p>
                    ) : null}
                  </div>
                </div>
              ) : (
                <AccountMultiSelect value={draft.selectedAccountIds} onChange={(selectedAccountIds) => updateDraft({ selectedAccountIds })} />
              )}
            </div>
              </>
            ) : null}

            {!isFork ? (
              <>
            <div className="space-y-1">
              <div className="text-sm font-medium">{t("apiKeys.form.assignedModelSources")}</div>
              <ModelSourceMultiSelect
                value={draft.selectedSourceIds}
                onChange={(selectedSourceIds) => updateDraft({ selectedSourceIds })}
              />
              {apiKey.sourceAssignmentScopeEnabled &&
              apiKey.assignedSourceIds.length === 0 &&
              draft.selectedSourceIds.length === 0 ? (
                <div className="space-y-1 rounded-md border border-destructive/50 p-2 text-xs">
                  <p className="text-muted-foreground">
                    {t("apiKeys.form.missingSourceRestriction")}
                  </p>
                  <div className="flex items-center gap-2">
                    <Checkbox
                      id="edit-api-key-clear-source-scope"
                      checked={draft.clearSourceScope}
                      onCheckedChange={(checked) => updateDraft({ clearSourceScope: checked === true })}
                    />
                    <label htmlFor="edit-api-key-clear-source-scope" className="cursor-pointer">
                      {t("apiKeys.form.removeSourceRestriction")}
                    </label>
                  </div>
                </div>
              ) : null}
            </div>

            <div className="space-y-1">
              <div className="text-sm font-medium">{t("apiKeys.form.usageSections")}</div>
              <UsageSectionsMultiSelect value={draft.usageSections} onChange={(usageSections) => updateDraft({ usageSections })} />
            </div>
              </>
            ) : null}

            <div className="space-y-1">
              <div className="text-sm font-medium">{t("apiKeys.form.enforcedModel")}</div>
              <Input
                value={draft.enforcedModel}
                onChange={(e) => updateDraft({ enforcedModel: e.target.value })}
                placeholder="e.g. gpt-5.3-codex"
                autoComplete="off"
              />
            </div>

            <div className="space-y-1">
              <label htmlFor="edit-api-key-enforced-reasoning" className="text-sm font-medium">{t("apiKeys.form.enforcedReasoning")}</label>
              <Select
                value={draft.enforcedReasoningEffort}
                disabled={draft.selectedReasoningEfforts.length > 0 || hasMalformedReasoningPolicy}
                onValueChange={(enforcedReasoningEffort) => updateDraft({ enforcedReasoningEffort, selectedReasoningEfforts: [] })}
              >
                <SelectTrigger id="edit-api-key-enforced-reasoning">
                  <SelectValue placeholder={t("common.options.none")} />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="none">{t("common.options.none")}</SelectItem>
                  {REASONING_EFFORTS.map((effort) => (
                    <SelectItem key={effort} value={effort}>{t(`common.reasoning.${effort}`)}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            <div className="space-y-1">
              <div className="text-sm font-medium">{t("apiKeys.form.allowedReasoningEfforts")}</div>
              <ReasoningEffortsMultiSelect
                value={draft.selectedReasoningEfforts}
                disabled={draft.enforcedReasoningEffort !== "none"}
                onChange={(selectedReasoningEfforts) => updateDraft({
                  selectedReasoningEfforts,
                  enforcedReasoningEffort: selectedReasoningEfforts.length > 0 ? "none" : draft.enforcedReasoningEffort,
                })}
              />
            </div>

            <div className="space-y-1">
              <label htmlFor="edit-api-key-enforced-service-tier" className="text-sm font-medium">
                {t("apiKeys.form.enforcedServiceTier")}
              </label>
              <Select value={draft.enforcedServiceTier} onValueChange={(enforcedServiceTier) => updateDraft({ enforcedServiceTier })}>
                <SelectTrigger id="edit-api-key-enforced-service-tier">
                  <SelectValue placeholder={t("common.options.none")} />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="none">{t("common.options.none")}</SelectItem>
                  <SelectItem value="auto">{t("common.serviceTier.auto")}</SelectItem>
                  <SelectItem value="default">{t("common.serviceTier.default")}</SelectItem>
                  <SelectItem value="priority">{t("common.serviceTier.priority")}</SelectItem>
                  <SelectItem value="flex">{t("common.serviceTier.flex")}</SelectItem>
                  <SelectItem value="ultrafast">{t("common.serviceTier.ultrafast")}</SelectItem>
                </SelectContent>
              </Select>
            </div>

            {!isFork ? (
              <>
            <div className="space-y-1">
              <label className="text-sm font-medium" htmlFor="edit-api-key-traffic-class">
                {t("apiKeys.form.trafficClass")}
              </label>
              <Select value={draft.trafficClass} onValueChange={(value) => updateDraft({ trafficClass: value as TrafficClass })}>
                <SelectTrigger id="edit-api-key-traffic-class">
                  <SelectValue placeholder={t("common.traffic.foreground")} />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="foreground">{t("common.traffic.foreground")}</SelectItem>
                  <SelectItem value="opportunistic">{t("common.traffic.opportunistic")}</SelectItem>
                </SelectContent>
              </Select>
            </div>

            <div className="space-y-1">
              <label className="text-sm font-medium" htmlFor="edit-api-key-transport-policy">
                {t("apiKeys.form.httpClientRouting")}
              </label>
              <Select
                value={draft.transportPolicyOverride ?? TRANSPORT_POLICY_FOLLOW_GLOBAL}
                onValueChange={(value) =>
                  updateDraft({
                    transportPolicyOverride:
                      value === TRANSPORT_POLICY_FOLLOW_GLOBAL ? null : value as TransportPolicyOverride,
                  })
                }
              >
                <SelectTrigger id="edit-api-key-transport-policy">
                  <SelectValue placeholder={t("apiKeys.transport.followGlobal")} />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value={TRANSPORT_POLICY_FOLLOW_GLOBAL}>{t("apiKeys.transport.followGlobal")}</SelectItem>
                  {Object.entries(TRANSPORT_POLICY_LABELS).map(([value, label]) => (
                    <SelectItem key={value} value={value}>
                      {t(label)}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
              </>
            ) : null}

            <div className="space-y-1">
              <div className="text-sm font-medium">{t("apiKeys.form.expiry")}</div>
              <ExpiryPicker value={draft.expiresAt} onChange={(expiresAt) => updateDraft({ expiresAt })} />
            </div>

            <FormField
              control={form.control}
              name="isActive"
              render={({ field }) => (
                <div className="flex items-center justify-between rounded-md border p-2">
                  <span className="text-sm">{t("common.states.active")}</span>
                  <Switch checked={field.value} onCheckedChange={field.onChange} />
                </div>
              )}
            />
          </div>

          {/* Right column — Limits */}
          <div className="space-y-3 pl-1 pr-2 max-sm:mt-3 max-sm:border-t max-sm:pt-3 sm:max-h-[55vh] sm:overflow-y-auto sm:overscroll-contain">
            <h4 className="sticky top-0 bg-background pb-1 text-xs font-semibold uppercase tracking-wider text-muted-foreground">{t("apiKeys.form.limits")}</h4>
            {grouped ? (
              // A fork's limits are bound to its parent; it has no own limits.
              selectedGroup && !isFork ? (
                // Keyed by group: a new group starts a new set of own limits.
                <LimitRulesEditor
                  key={selectedGroup.id}
                  label={t("apiKeys.ownLimits.title")}
                  rules={draft.limitOverrides}
                  ceiling={selectedGroup.limits}
                  stored={storedOverrides}
                  onChange={(limitOverrides) => updateDraft({ limitOverrides })}
                />
              ) : (
                <p className="rounded-md border p-2 text-xs text-muted-foreground">
                  {t("apiKeys.form.managedByGroup")}
                </p>
              )
            ) : (
              <LimitRulesEditor rules={draft.limitRules} onChange={(limitRules) => updateDraft({ limitRules })} />
            )}

            <RequestPoolEditor
              idPrefix="edit-api-key"
              value={draft.requestPool}
              onChange={(requestPool) => updateDraft({ requestPool })}
            />

            {apiKey.limits.length > 0 ? (
              <div className="space-y-1">
                <div className="text-xs font-medium text-muted-foreground">{t("apiKeys.form.currentUsage")}</div>
                <div className="space-y-1">
                  {apiKey.limits.map((limit) => (
                    <LimitUsageBar key={limit.id} limit={limit} />
                  ))}
                </div>
              </div>
            ) : null}
          </div>
        </div>

        <DialogFooter className="mt-4">
          <Button type="submit" disabled={busy || form.formState.isSubmitting || overridesAboveGroup}>
            {t("common.actions.save")}
          </Button>
        </DialogFooter>
      </form>
    </Form>
  );
}

function LimitUsageBar({ limit }: { limit: ApiKey["limits"][number] }) {
  const isCost = limit.limitType === "cost_usd";
  const percent = limit.maxValue > 0 ? Math.min(100, (limit.currentValue / limit.maxValue) * 100) : 0;
  const current = isCost ? `$${(limit.currentValue / 1_000_000).toFixed(2)}` : formatTokenCount(limit.currentValue);
  const max = isCost ? `$${(limit.maxValue / 1_000_000).toFixed(2)}` : formatTokenCount(limit.maxValue);
  const typeLabel = LIMIT_TYPE_SHORT[limit.limitType];
  const windowLabel = limit.limitWindow;
  const modelLabel = limit.modelFilter || "all";

  return (
    <div className="rounded border p-1.5">
      <div className="flex items-center justify-between text-xs">
        <span className="text-muted-foreground">
          {typeLabel} ({windowLabel}, {modelLabel})
        </span>
        <span className="tabular-nums">
          {current} / {max}
        </span>
      </div>
      <div className="mt-1 h-1.5 w-full rounded-full bg-muted">
        <div
          className={`h-full rounded-full ${percent >= 90 ? "bg-destructive" : "bg-primary"}`}
          style={{ width: `${percent}%` }}
        />
      </div>
    </div>
  );
}

const LIMIT_TYPE_SHORT: Record<LimitType, string> = {
  total_tokens: "Tokens",
  input_tokens: "Input",
  output_tokens: "Output",
  cost_usd: "Cost",
  credits: "Credits",
};

function formatTokenCount(n: number): string {
  if (n >= 1_000_000_000) return `${(n / 1_000_000_000).toFixed(1)}B`;
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}K`;
  return String(n);
}

export function ApiKeyEditDialog({ open, busy, apiKey, onOpenChange, onSubmit }: ApiKeyEditDialogProps) {
  const { t } = useTranslation();
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[calc(100dvh-2rem)] overflow-y-auto sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>{t("apiKeys.editDialog.title")}</DialogTitle>
          <DialogDescription>{t("apiKeys.editDialog.description")}</DialogDescription>
        </DialogHeader>

        {apiKey ? (
          <ApiKeyEditForm
            key={`${apiKey.id}:${open ? "open" : "closed"}`}
            apiKey={apiKey}
            busy={busy}
            onSubmit={onSubmit}
            onClose={() => onOpenChange(false)}
          />
        ) : (
          <p className="text-sm text-muted-foreground">{t("apiKeys.editDialog.selectKey")}</p>
        )}
      </DialogContent>
    </Dialog>
  );
}
