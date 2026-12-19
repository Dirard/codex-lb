import { useId } from "react";
import type { Control } from "react-hook-form";
import { useTranslation } from "react-i18next";

import { Checkbox } from "@/components/ui/checkbox";
import { Button } from "@/components/ui/button";
import { FormControl, FormField, FormItem, FormLabel, FormMessage } from "@/components/ui/form";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import type {
  ModelSourceDraft,
  ModelSourceFormValues,
} from "@/features/model-sources/components/model-source-form";
import {
  modelSourceKind,
  OPENAI_LIVE_MODEL,
  parseReasoningEffortsInput,
} from "@/features/model-sources/components/model-source-form";

type ModelSourceFormFieldsProps = {
  control: Control<ModelSourceFormValues>;
  draft: ModelSourceDraft;
  updateDraft: (patch: Partial<ModelSourceDraft>) => void;
  apiKeyLabel: string;
  apiKeyPlaceholder?: string;
  kindReadOnly?: boolean;
};

const CAPABILITY_TOGGLES = [
  ["supportsChatCompletions", "modelSources.capabilities.chatCompletions"] as const,
  ["supportsResponses", "modelSources.capabilities.responses"] as const,
  ["supportsAudioTranscriptions", "modelSources.capabilities.audioTranscriptions"] as const,
  ["supportsEmbeddings", "modelSources.capabilities.embeddings"] as const,
  ["supportsLive", "modelSources.capabilities.live"] as const,
  ["supportsStreaming", "modelSources.capabilities.streaming"] as const,
  ["supportsTools", "modelSources.capabilities.tools"] as const,
  ["supportsVision", "modelSources.capabilities.vision"] as const,
  ["supportsReasoning", "modelSources.capabilities.reasoning"] as const,
];

const DEFAULT_REASONING_EFFORTS = ["low", "medium", "high"];

type ModelSourceKindSelectProps = {
  draft: ModelSourceDraft;
  updateDraft: (patch: Partial<ModelSourceDraft>) => void;
  readOnly?: boolean;
};

export function ModelSourceKindSelect({ draft, updateDraft, readOnly = false }: ModelSourceKindSelectProps) {
  const { t } = useTranslation();
  const fieldId = useId();
  return (
    <div className="space-y-1">
      <label htmlFor={`${fieldId}-kind`} className="text-sm font-medium">{t("modelSources.fields.provider", { defaultValue: "Provider" })}</label>
      <Select value={draft.kind} disabled={readOnly} onValueChange={(value) => updateDraft({ kind: modelSourceKind(value) })}>
        <SelectTrigger id={`${fieldId}-kind`} className="w-full"><SelectValue /></SelectTrigger>
        <SelectContent>
          <SelectItem value="openai_compatible">OpenAI-compatible API</SelectItem>
          <SelectItem value="zai">Z.AI / GLM</SelectItem>
          <SelectItem value="grok_subscription">{t("modelSources.grok.provider")}</SelectItem>
        </SelectContent>
      </Select>
    </div>
  );
}

export function ModelSourceFormFields({
  control,
  draft,
  updateDraft,
  apiKeyLabel,
  apiKeyPlaceholder,
  kindReadOnly = false,
}: ModelSourceFormFieldsProps) {
  const { t } = useTranslation();
  const fieldId = useId();
  // A Grok subscription source borrows its account's token for xAI's fixed
  // endpoint, so it has no key to enter and no URL to change.
  const grok = draft.kind === "grok_subscription";
  return (
    <>
      <ModelSourceKindSelect draft={draft} updateDraft={updateDraft} readOnly={kindReadOnly} />
      <div className="grid gap-3 sm:grid-cols-2">
        <FormField
          control={control}
          name="name"
          render={({ field }) => (
            <FormItem>
	              <FormLabel>{t("apiKeys.table.name")}</FormLabel>
              <FormControl>
                <Input {...field} autoComplete="off" />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />

        <FormField
          control={control}
          name="baseUrl"
          render={({ field }) => (
            <FormItem>
	              <FormLabel>{t("modelSources.fields.baseUrl")}</FormLabel>
              <FormControl>
                <Input {...field} placeholder="https://api.example.com/v1" autoComplete="off" readOnly={grok} />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
      </div>

      {grok ? null : (
        <FormField
          control={control}
          name="apiKey"
          render={({ field }) => (
            <FormItem>
              <FormLabel>{apiKeyLabel}</FormLabel>
              <FormControl>
                <Input {...field} type="password" autoComplete="new-password" placeholder={apiKeyPlaceholder} />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
      )}

      <FormField
        control={control}
        name="models"
        render={({ field }) => (
          <FormItem>
	            <div className="flex items-center justify-between gap-2">
              <FormLabel>{t("apiKeys.table.models")}</FormLabel>
              {draft.supportsLive ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="h-7 text-xs"
                  onClick={() => {
                    const models = field.value
                      .split(/[\n,]/)
                      .map((model) => model.trim())
                      .filter(Boolean);
                    if (!models.includes(OPENAI_LIVE_MODEL)) {
                      field.onChange([...models, OPENAI_LIVE_MODEL].join(", "));
                    }
                  }}
                >
                  {t("modelSources.actions.addLiveModel")}
                </Button>
              ) : null}
            </div>
            <FormControl>
              <Input
                {...field}
                placeholder={draft.supportsLive ? `${OPENAI_LIVE_MODEL}, other-model` : "deepseek-v4-flash, local-coder"}
                autoComplete="off"
              />
            </FormControl>
            <FormMessage />
          </FormItem>
        )}
      />

      <div className="grid gap-3 sm:grid-cols-2">
        <div className="space-y-1">
	          <label className="text-sm font-medium">{t("modelSources.fields.contextWindow")}</label>
          <Input
            value={draft.contextWindow}
            onChange={(event) => updateDraft({ contextWindow: event.target.value })}
            placeholder="e.g. 32768"
            inputMode="numeric"
          />
        </div>
        <div className="space-y-1">
	          <label className="text-sm font-medium">{t("modelSources.fields.maxOutputTokens")}</label>
          <Input
            value={draft.maxOutputTokens}
            onChange={(event) => updateDraft({ maxOutputTokens: event.target.value })}
            placeholder="e.g. 4096"
            inputMode="numeric"
          />
        </div>
      </div>

      <div className="space-y-2">
	        <div className="text-sm font-medium">{t("modelSources.fields.pricing")}</div>
	        <p className="text-xs text-muted-foreground">
	          {t("modelSources.fields.pricingDescription")}
	        </p>
        <div className="grid gap-3 sm:grid-cols-3">
          <div className="space-y-1">
	            <label className="text-xs text-muted-foreground">{t("common.units.input")}</label>
            <Input
              value={draft.inputPer1M}
              onChange={(event) => updateDraft({ inputPer1M: event.target.value })}
              placeholder="0.00"
              inputMode="decimal"
            />
          </div>
          <div className="space-y-1">
	            <label className="text-xs text-muted-foreground">{t("common.units.cached")}</label>
            <Input
              value={draft.cachedInputPer1M}
              onChange={(event) => updateDraft({ cachedInputPer1M: event.target.value })}
              placeholder="0.00"
              inputMode="decimal"
            />
          </div>
          <div className="space-y-1">
	            <label className="text-xs text-muted-foreground">{t("common.units.output")}</label>
            <Input
              value={draft.outputPer1M}
              onChange={(event) => updateDraft({ outputPer1M: event.target.value })}
              placeholder="0.00"
              inputMode="decimal"
            />
          </div>
        </div>
      </div>

      <div className="space-y-2">
	        <div className="text-sm font-medium">{t("modelSources.fields.audioPricing")}</div>
	        <p className="text-xs text-muted-foreground">
	          {t("modelSources.fields.audioPricingDescription")}
	        </p>
        <div className="grid gap-3 sm:grid-cols-3">
          <div className="space-y-1">
	            <label className="text-xs text-muted-foreground">{t("modelSources.fields.perMinute")}</label>
            <Input
              value={draft.audioPerMinute}
              onChange={(event) => updateDraft({ audioPerMinute: event.target.value })}
              placeholder="0.00"
              inputMode="decimal"
            />
          </div>
        </div>
      </div>

      <div className="grid gap-3 sm:grid-cols-2">
        <label htmlFor={`${fieldId}-timeout`} className="space-y-1 text-sm font-medium">
          <span>{t("modelSources.fields.timeoutSeconds", { defaultValue: "Request timeout (seconds)" })}</span>
          <Input id={`${fieldId}-timeout`} type="number" min={1} max={86400} step={1} placeholder="600" value={draft.timeoutSeconds} onChange={(event) => updateDraft({ timeoutSeconds: event.target.value })} />
        </label>
        <label htmlFor={`${fieldId}-concurrency`} className="space-y-1 text-sm font-medium">
          <span>{t("modelSources.fields.maxConcurrency", { defaultValue: "Concurrent requests (optional)" })}</span>
          <Input id={`${fieldId}-concurrency`} type="number" min={1} max={100000} step={1} value={draft.maxConcurrency} onChange={(event) => updateDraft({ maxConcurrency: event.target.value })} />
        </label>
      </div>

      <div className="grid gap-2 sm:grid-cols-2">
	        {CAPABILITY_TOGGLES.map(([key, labelKey]) => (
          <label key={key} className="flex items-center gap-2 rounded-md border p-2 text-sm">
            <Checkbox
              checked={draft[key]}
              disabled={draft.kind !== "openai_compatible" && ["supportsAudioTranscriptions", "supportsEmbeddings", "supportsLive"].includes(key)}
              onCheckedChange={(checked) =>
                updateDraft({
                  [key]: checked === true,
                  ...(key === "supportsReasoning" && checked === true
                    ? {
                        reasoningEffortsInput:
                          draft.reasoningEffortsInput || DEFAULT_REASONING_EFFORTS.join(", "),
                        reasoningEfforts:
                          draft.reasoningEfforts.length > 0
                            ? draft.reasoningEfforts
                            : DEFAULT_REASONING_EFFORTS,
                        defaultReasoningEffort: draft.defaultReasoningEffort || "medium",
                      }
                    : {}),
                })
              }
            />
	            {t(labelKey)}
          </label>
        ))}
      </div>

      {draft.supportsReasoning ? (
        <div className="space-y-3 rounded-md border p-3">
          <div>
            <div className="text-sm font-medium">{t("modelSources.fields.reasoningEfforts")}</div>
            <p className="text-xs text-muted-foreground">
              {t("modelSources.fields.reasoningEffortsDescription")}
            </p>
          </div>

          <div className="space-y-1">
            <label className="text-xs text-muted-foreground" htmlFor="model-source-reasoning-efforts">
              {t("modelSources.fields.reasoningEfforts")}
            </label>
            <Input
              id="model-source-reasoning-efforts"
              aria-label={t("modelSources.fields.reasoningEfforts")}
              value={draft.reasoningEffortsInput}
              onChange={(event) => {
                const reasoningEffortsInput = event.target.value;
                const reasoningEfforts = parseReasoningEffortsInput(reasoningEffortsInput);
                updateDraft({
                  reasoningEffortsInput,
                  reasoningEfforts,
                  defaultReasoningEffort: reasoningEfforts.includes(draft.defaultReasoningEffort)
                    ? draft.defaultReasoningEffort
                    : (reasoningEfforts[0] ?? ""),
                });
              }}
              placeholder={t("modelSources.fields.reasoningEffortsPlaceholder")}
              autoComplete="off"
            />
          </div>

          <div className="space-y-1">
            <label
              className="text-xs text-muted-foreground"
              htmlFor="model-source-default-reasoning-effort"
            >
              {t("modelSources.fields.defaultReasoningEffort")}
            </label>
            <Select
              value={draft.defaultReasoningEffort}
              onValueChange={(value) => updateDraft({ defaultReasoningEffort: value })}
              disabled={draft.reasoningEfforts.length === 0}
            >
              <SelectTrigger
                id="model-source-default-reasoning-effort"
                aria-label={t("modelSources.fields.defaultReasoningEffort")}
                className="w-full"
              >
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {draft.reasoningEfforts.map((effort) => (
                  <SelectItem key={effort} value={effort}>
                    {effort}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
        </div>
      ) : null}
    </>
  );
}
