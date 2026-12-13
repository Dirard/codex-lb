import { useReducer } from "react";
import { zodResolver } from "@hookform/resolvers/zod";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { GroupSelect } from "@/features/account-groups/components/group-select";
import { useAccountGroups } from "@/features/account-groups/hooks/use-account-groups";
import { AccountMultiSelect } from "@/features/api-keys/components/account-multi-select";
import { ExpiryPicker } from "@/features/api-keys/components/expiry-picker";
import { ImagesOnlySwitch } from "@/features/api-keys/components/image-access";
import { LimitRulesEditor } from "@/features/api-keys/components/limit-rules-editor";
import { ModelMultiSelect } from "@/features/api-keys/components/model-multi-select";
import { ReasoningEffortsMultiSelect } from "@/features/api-keys/components/reasoning-efforts-multi-select";
import { RequestPoolEditor } from "@/features/api-keys/components/request-pool-editor";
import {
  parseRequestPool,
  requestPoolDraft,
  type RequestPoolDraft,
} from "@/features/api-keys/components/request-pool-utils";
import { UsageSectionsMultiSelect } from "@/features/api-keys/components/usage-sections-multi-select";
import { ModelSourceMultiSelect } from "@/features/model-sources/components/model-source-multi-select";
import { REASONING_EFFORTS } from "@/features/api-keys/schemas";
import type {
  ApiKeyCreateRequest,
  LimitRuleCreate,
  ReasoningEffortType,
  ServiceTierType,
  TrafficClass,
  TransportPolicyOverride,
} from "@/features/api-keys/schemas";

const TRANSPORT_POLICY_FOLLOW_GLOBAL = "follow_global";
const TRANSPORT_POLICY_LABELS = {
  smart: "apiKeys.transport.smart",
  always_http: "apiKeys.transport.alwaysHttp",
  always_websocket: "apiKeys.transport.alwaysWebsocket",
} as const;

type FormValues = {
  name: string;
};

export type ApiKeyCreateDialogProps = {
  open: boolean;
  busy: boolean;
  defaultImagesOnly?: boolean;
  defaultGroupId?: string | null;
  onOpenChange: (open: boolean) => void;
  onSubmit: (payload: ApiKeyCreateRequest) => Promise<void>;
};

type ApiKeyCreateFormProps = Omit<ApiKeyCreateDialogProps, "open" | "onOpenChange"> & {
  onClose: () => void;
};

type ApiKeyCreateDraft = {
  groupId: string | null;
  imagesOnly: boolean;
  selectedModels: string[];
  selectedAccountIds: string[];
  selectedSourceIds: string[];
  selectedReasoningEfforts: ReasoningEffortType[];
  usageSections: string;
  limitRules: LimitRuleCreate[];
  expiresAt: Date | null;
  enforcedModel: string;
  enforcedReasoningEffort: string;
  enforcedServiceTier: string;
  trafficClass: TrafficClass;
  transportPolicyOverride: TransportPolicyOverride | null;
  applyToCodexModel: boolean;
  requestPool: RequestPoolDraft;
};

const initialApiKeyCreateDraft = {
  selectedModels: [],
  selectedAccountIds: [],
  selectedSourceIds: [],
  selectedReasoningEfforts: [],
  usageSections: "upstream_limits,account_pool_usage",
  limitRules: [],
  expiresAt: null,
  enforcedModel: "",
  enforcedReasoningEffort: "none",
  enforcedServiceTier: "none",
  trafficClass: "foreground",
  transportPolicyOverride: null,
  applyToCodexModel: false,
  requestPool: requestPoolDraft(null),
} satisfies Omit<ApiKeyCreateDraft, "groupId" | "imagesOnly">;

function apiKeyCreateDraftReducer(
  state: ApiKeyCreateDraft,
  patch: Partial<ApiKeyCreateDraft>,
): ApiKeyCreateDraft {
  return { ...state, ...patch };
}

function ApiKeyCreateForm({
  busy,
  defaultImagesOnly = false,
  defaultGroupId = null,
  onClose,
  onSubmit,
}: ApiKeyCreateFormProps) {
  const { t } = useTranslation();
  const { groupsQuery } = useAccountGroups();
  const formSchema = z.object({
    name: z.string().min(1, t("apiKeys.validation.nameRequired")),
  });
  const form = useForm<FormValues>({
    resolver: zodResolver(formSchema),
    defaultValues: { name: "" },
  });

  const [draft, updateDraft] = useReducer(apiKeyCreateDraftReducer, {
    ...initialApiKeyCreateDraft,
    imagesOnly: defaultImagesOnly,
    groupId: defaultGroupId,
  });
  const inherited = groupsQuery.data?.find((group) => group.id === draft.groupId)?.imagesOnly ?? false;
  const effectiveImagesOnly = draft.imagesOnly || inherited;

  const handleSubmit = async (values: FormValues) => {
    const requestPool = parseRequestPool(draft.requestPool);
    if (requestPool === undefined) {
      return;
    }
    const grouped = draft.groupId !== null;
    const validLimits = draft.limitRules.filter((rule) => rule.maxValue > 0);
    const payload: ApiKeyCreateRequest = {
      name: values.name,
      ...(draft.imagesOnly ? { imagesOnly: true } : {}),
      allowedModels: draft.selectedModels.length > 0 ? draft.selectedModels : undefined,
      ...(grouped ? { groupId: draft.groupId } : {}),
      ...(!grouped && draft.selectedAccountIds.length > 0
        ? { assignedAccountIds: draft.selectedAccountIds }
        : {}),
      usageSections: draft.usageSections,
      ...(!effectiveImagesOnly ? {
        ...(draft.selectedSourceIds.length > 0 ? { assignedSourceIds: draft.selectedSourceIds } : {}),
        applyToCodexModel: draft.applyToCodexModel,
        enforcedModel: draft.enforcedModel.trim() || null,
        enforcedReasoningEffort:
          draft.enforcedReasoningEffort === "none" ? null : draft.enforcedReasoningEffort as ReasoningEffortType,
        ...(draft.selectedReasoningEfforts.length > 0 ? { allowedReasoningEfforts: draft.selectedReasoningEfforts } : {}),
        enforcedServiceTier: draft.enforcedServiceTier === "none" ? null : draft.enforcedServiceTier as ServiceTierType,
        trafficClass: draft.trafficClass,
        transportPolicyOverride: draft.transportPolicyOverride,
      } : {}),
      expiresAt: draft.expiresAt?.toISOString(),
      ...(!grouped && validLimits.length > 0 ? { limits: validLimits } : {}),
      ...(requestPool ? { requestPool } : {}),
    };

    try {
      await onSubmit(payload);
    } catch {
      return;
    }

    onClose();
  };

  return (
    <Form {...form}>
      <form className="flex min-h-0 flex-1 flex-col" onSubmit={form.handleSubmit(handleSubmit)}>
        <div
          className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-6 pb-4"
          data-testid="api-key-create-scroll-region"
        >
          <div className="grid gap-x-6 sm:grid-cols-2">
            <div className="space-y-3 pl-1 pr-2">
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

            <div className="space-y-1">
              <label htmlFor="create-api-key-group" className="text-sm font-medium">{t("apiKeys.form.group")}</label>
              <GroupSelect
                groupsQuery={groupsQuery}
                value={draft.groupId}
                onChange={(groupId) => updateDraft({ groupId })}
                id="create-api-key-group"
              />
            </div>

            <ImagesOnlySwitch
              scope="key"
              checked={draft.imagesOnly}
              inherited={inherited}
              disabled={busy}
              onChange={(imagesOnly) => updateDraft({ imagesOnly })}
            />

            <div className="space-y-1">
              <p className="text-sm font-medium">{t("apiKeys.form.allowedModels")}</p>
              <ModelMultiSelect
                imagesOnly={effectiveImagesOnly}
                value={draft.selectedModels}
                onChange={(selectedModels) => updateDraft({ selectedModels })}
              />
            </div>

            <div className="space-y-1">
              <p className="text-sm font-medium">{t("apiKeys.form.assignedAccounts")}</p>
              {draft.groupId ? (
                <p className="rounded-md border p-2 text-xs text-muted-foreground">
                  {t("apiKeys.form.managedByGroup")}
                </p>
              ) : (
                <AccountMultiSelect value={draft.selectedAccountIds} onChange={(selectedAccountIds) => updateDraft({ selectedAccountIds })} />
              )}
            </div>

            <div className="space-y-1">
              <label className="text-sm font-medium">{t("apiKeys.form.usageSections")}</label>
              <UsageSectionsMultiSelect value={draft.usageSections} onChange={(usageSections) => updateDraft({ usageSections })} />
            </div>

            {!effectiveImagesOnly ? (
              <>
                <div className="flex items-center gap-2 rounded-md border p-2 text-sm">
                  <Checkbox
                    id="create-api-key-apply-to-codex-model"
                    checked={draft.applyToCodexModel}
                    onCheckedChange={(checked) => updateDraft({ applyToCodexModel: checked === true })}
                  />
                  <label htmlFor="create-api-key-apply-to-codex-model" className="cursor-pointer">
                    {t("apiKeys.form.applyToCodexModel")}
                  </label>
                </div>

                <div className="space-y-1">
                  <p className="text-sm font-medium">{t("apiKeys.form.assignedModelSources")}</p>
                  <ModelSourceMultiSelect
                    value={draft.selectedSourceIds}
                    onChange={(selectedSourceIds) => updateDraft({ selectedSourceIds })}
                  />
                </div>

                <div className="space-y-1">
                  <label htmlFor="create-api-key-enforced-model" className="text-sm font-medium">{t("apiKeys.form.enforcedModel")}</label>
                  <Input
                    id="create-api-key-enforced-model"
                    value={draft.enforcedModel}
                    onChange={(e) => updateDraft({ enforcedModel: e.target.value })}
                    placeholder="e.g. gpt-5.3-codex"
                    autoComplete="off"
                  />
                </div>

                <div className="space-y-1">
                  <label htmlFor="create-api-key-enforced-reasoning" className="text-sm font-medium">{t("apiKeys.form.enforcedReasoning")}</label>
                  <Select
                    value={draft.enforcedReasoningEffort}
                    disabled={draft.selectedReasoningEfforts.length > 0}
                    onValueChange={(enforcedReasoningEffort) => updateDraft({ enforcedReasoningEffort, selectedReasoningEfforts: [] })}
                  >
                    <SelectTrigger id="create-api-key-enforced-reasoning">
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
                  <p className="text-sm font-medium">{t("apiKeys.form.allowedReasoningEfforts")}</p>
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
                  <label htmlFor="create-api-key-enforced-service-tier" className="text-sm font-medium">{t("apiKeys.form.enforcedServiceTier")}</label>
                  <Select value={draft.enforcedServiceTier} onValueChange={(enforcedServiceTier) => updateDraft({ enforcedServiceTier })}>
                    <SelectTrigger id="create-api-key-enforced-service-tier">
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

                <div className="space-y-1">
                  <FormLabel htmlFor="create-api-key-traffic-class">{t("apiKeys.form.trafficClass")}</FormLabel>
                  <Select value={draft.trafficClass} onValueChange={(value) => updateDraft({ trafficClass: value as TrafficClass })}>
                    <SelectTrigger id="create-api-key-traffic-class">
                      <SelectValue placeholder={t("common.traffic.foreground")} />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="foreground">{t("common.traffic.foreground")}</SelectItem>
                      <SelectItem value="opportunistic">{t("common.traffic.opportunistic")}</SelectItem>
                    </SelectContent>
                  </Select>
                </div>

                <div className="space-y-1">
                  <FormLabel htmlFor="create-api-key-transport-policy">{t("apiKeys.form.httpClientRouting")}</FormLabel>
                  <Select
                    value={draft.transportPolicyOverride ?? TRANSPORT_POLICY_FOLLOW_GLOBAL}
                    onValueChange={(value) =>
                      updateDraft({
                        transportPolicyOverride:
                          value === TRANSPORT_POLICY_FOLLOW_GLOBAL ? null : value as TransportPolicyOverride,
                      })
                    }
                  >
                    <SelectTrigger id="create-api-key-transport-policy">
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
              <p className="text-sm font-medium">{t("apiKeys.form.expiry")}</p>
              <ExpiryPicker value={draft.expiresAt} onChange={(expiresAt) => updateDraft({ expiresAt })} />
            </div>
          </div>

            <div className="space-y-3 pl-1 pr-2 max-sm:mt-3 max-sm:border-t max-sm:pt-3">
            <h4 className="sticky top-0 bg-background pb-1 text-xs font-semibold uppercase tracking-wider text-muted-foreground">{t("apiKeys.form.limits")}</h4>
            {draft.groupId ? (
              <p className="rounded-md border p-2 text-xs text-muted-foreground">
                {t("apiKeys.form.managedByGroup")}
              </p>
            ) : (
              <LimitRulesEditor rules={draft.limitRules} onChange={(limitRules) => updateDraft({ limitRules })} />
            )}

            <RequestPoolEditor
              idPrefix="create-api-key"
              value={draft.requestPool}
              onChange={(requestPool) => updateDraft({ requestPool })}
            />
          </div>
        </div>
        </div>

        <DialogFooter className="border-t px-6 py-4">
          <Button type="submit" disabled={busy || form.formState.isSubmitting}>
            {t("common.actions.create")}
          </Button>
        </DialogFooter>
      </form>
    </Form>
  );
}

export function ApiKeyCreateDialog({ open, onOpenChange, ...formProps }: ApiKeyCreateDialogProps) {
  const { t } = useTranslation();
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      {open ? (
        <DialogContent className="flex max-h-[calc(100dvh-2rem)] flex-col gap-0 overflow-hidden p-0 sm:max-w-3xl">
          <DialogHeader className="px-6 pt-6 pr-12 pb-2">
            <DialogTitle>{t("apiKeys.createDialog.title")}</DialogTitle>
            <DialogDescription>{t("apiKeys.createDialog.description")}</DialogDescription>
          </DialogHeader>
          <ApiKeyCreateForm {...formProps} onClose={() => onOpenChange(false)} />
        </DialogContent>
      ) : null}
    </Dialog>
  );
}
