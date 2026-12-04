import { useState } from "react";
import { Plus } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { LimitRuleCard } from "@/features/api-keys/components/limit-rule-card";
import { ceilingRuleOf, formatKeyLimitValue, isKeptAboveCeiling } from "@/features/api-keys/components/limit-rules-utils";
import type { LimitRuleCreate } from "@/features/api-keys/schemas";
import { limitTemplateLabel } from "@/features/groups/groups-format";
import { cn } from "@/lib/utils";

/** A group rule: an own rule with its type, window and model filter may not exceed its maximum. */
export type CeilingRule = Pick<LimitRuleCreate, "limitType" | "limitWindow" | "maxValue" | "modelFilter">;

export type LimitRulesEditorProps = {
  rules: LimitRuleCreate[];
  onChange: (rules: LimitRuleCreate[]) => void;
  /** The group's rules when the rules are a grouped key's own limits (R13). */
  ceiling?: readonly CeilingRule[];
  /**
   * The key's stored own rules in this group: one kept or lowered stays
   * allowed above a group rule lowered since (R14).
   */
  stored?: readonly CeilingRule[];
  /** Model ids of the model filter instead of the administrator's model catalog. */
  modelOptions?: string[];
  label?: string;
};

function makeDefaultRule(): LimitRuleCreate {
  return {
    limitType: "total_tokens",
    limitWindow: "weekly",
    maxValue: 0,
    modelFilter: null,
  };
}

function basicRule(limitType: "total_tokens" | "cost_usd"): LimitRuleCreate {
  return { limitType, limitWindow: "weekly", maxValue: 0, modelFilter: null };
}

/**
 * The group's maximum for a rule, and an error when a new or raised rule
 * exceeds it; a stored rule above a lowered group rule is capped, not refused.
 */
function CeilingHint({
  rule,
  ceiling,
  stored = [],
}: {
  rule: LimitRuleCreate;
  ceiling?: readonly CeilingRule[];
  stored?: readonly CeilingRule[];
}) {
  const { t } = useTranslation();
  const cap = ceiling ? ceilingRuleOf(rule, ceiling) : undefined;
  if (!cap) return null;
  const value = formatKeyLimitValue(cap.maxValue, cap.limitType);
  const above = rule.maxValue > cap.maxValue && !isKeptAboveCeiling(rule, stored);
  return (
    <p role={above ? "alert" : undefined} className={cn("text-[11px]", above ? "text-destructive" : "text-muted-foreground")}>
      {above ? t("apiKeys.ownLimits.aboveGroup", { value }) : t("apiKeys.ownLimits.groupCeiling", { value })}
    </p>
  );
}

export function LimitRulesEditor({ rules, onChange, ceiling, stored, modelOptions, label }: LimitRulesEditorProps) {
  const { t } = useTranslation();
  const [ruleKeys, setRuleKeys] = useState(() =>
    rules.map((_, index) => `limit-rule-${index}`),
  );
  const [nextRuleKey, setNextRuleKey] = useState(() => rules.length);
  const [advanced, setAdvanced] = useState(() => {
    if (rules.length === 0) return false;
    // If any non-standard rule exists, start in advanced mode
    return rules.some(
      (r) =>
        (r.limitType !== "total_tokens" && r.limitType !== "cost_usd") ||
        r.limitWindow !== "weekly" ||
        (r.modelFilter !== null && r.modelFilter !== undefined),
    );
  });

  // Derive basic mode values from rules
  const weeklyTokenRule = rules.find(
    (r) => r.limitType === "total_tokens" && r.limitWindow === "weekly" && !r.modelFilter,
  );
  const weeklyCostRule = rules.find(
    (r) => r.limitType === "cost_usd" && r.limitWindow === "weekly" && !r.modelFilter,
  );

  const handleBasicTokenChange = (raw: string) => {
    const val = raw ? parseInt(raw, 10) : 0;
    const otherRules = rules.filter(
      (r) => !(r.limitType === "total_tokens" && r.limitWindow === "weekly" && !r.modelFilter),
    );
    if (val > 0) {
      onChange([
        ...otherRules,
        { limitType: "total_tokens", limitWindow: "weekly", maxValue: val, modelFilter: null },
      ]);
    } else {
      onChange(otherRules);
    }
  };

  const handleBasicCostChange = (raw: string) => {
    const usd = raw ? parseFloat(raw) : 0;
    const otherRules = rules.filter(
      (r) => !(r.limitType === "cost_usd" && r.limitWindow === "weekly" && !r.modelFilter),
    );
    if (usd > 0) {
      onChange([
        ...otherRules,
        {
          limitType: "cost_usd",
          limitWindow: "weekly",
          maxValue: Math.round(usd * 1_000_000),
          modelFilter: null,
        },
      ]);
    } else {
      onChange(otherRules);
    }
  };

  const addRule = () => {
    setRuleKeys([...ruleKeys, `limit-rule-${nextRuleKey}`]);
    setNextRuleKey(nextRuleKey + 1);
    onChange([...rules, makeDefaultRule()]);
  };

  const updateRule = (index: number, updated: LimitRuleCreate) => {
    const next = [...rules];
    next[index] = updated;
    onChange(next);
  };

  const removeRule = (index: number) => {
    setRuleKeys(ruleKeys.filter((_, i) => i !== index));
    onChange(rules.filter((_, i) => i !== index));
  };

  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between">
        <span className="text-sm font-medium">{label ?? t("apiKeys.form.limits")}</span>
        <div className="flex items-center gap-2">
          <span className="text-xs text-muted-foreground">{t("apiKeys.limitRules.advanced")}</span>
          <Switch
            checked={advanced}
            onCheckedChange={setAdvanced}
          />
        </div>
      </div>

      {ceiling ? (
        <div className="space-y-0.5 rounded-md border bg-muted/20 p-2 text-xs" data-testid="limit-ceiling">
          <p className="font-medium">{t("apiKeys.ownLimits.groupLimits")}</p>
          <p className="text-muted-foreground">
            {ceiling.length > 0
              ? ceiling.map((rule) => limitTemplateLabel({ ...rule, modelFilter: rule.modelFilter ?? null }, t)).join(" · ")
              : t("groups.limits.none")}
          </p>
          <p className="text-muted-foreground">{t("apiKeys.ownLimits.hint")}</p>
        </div>
      ) : null}

      {!advanced ? (
        <div className="space-y-2">
          <div>
            <label htmlFor="weekly-token-limit" className="text-xs text-muted-foreground">{t("apiKeys.limitRules.weeklyTokenLimit")}</label>
            <Input
              id="weekly-token-limit"
              type="number"
              min={1}
              value={weeklyTokenRule ? String(weeklyTokenRule.maxValue) : ""}
              onChange={(e) => handleBasicTokenChange(e.target.value)}
              placeholder={t("apiKeys.limitRules.noLimit")}
            />
            <CeilingHint rule={weeklyTokenRule ?? basicRule("total_tokens")} ceiling={ceiling} stored={stored} />
          </div>
          <div>
            <label htmlFor="weekly-cost-limit" className="text-xs text-muted-foreground">{t("apiKeys.limitRules.weeklyCostLimit")}</label>
            <Input
              id="weekly-cost-limit"
              type="number"
              min={0.01}
              step={0.01}
              value={
                weeklyCostRule && weeklyCostRule.maxValue > 0
                  ? String(weeklyCostRule.maxValue / 1_000_000)
                  : ""
              }
              onChange={(e) => handleBasicCostChange(e.target.value)}
              placeholder={t("apiKeys.limitRules.noLimit")}
            />
            <CeilingHint rule={weeklyCostRule ?? basicRule("cost_usd")} ceiling={ceiling} stored={stored} />
          </div>
        </div>
      ) : (
        <div className="space-y-2">
          {rules.map((rule, index) => (
            <div key={ruleKeys[index] ?? `limit-rule-${index}`} className="space-y-1">
              <LimitRuleCard
                rule={rule}
                modelOptions={modelOptions}
                onChange={(updated) => updateRule(index, updated)}
                onRemove={() => removeRule(index)}
              />
              <CeilingHint rule={rule} ceiling={ceiling} stored={stored} />
            </div>
          ))}
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="w-full"
            onClick={addRule}
          >
            <Plus className="mr-1 size-3.5" />
            {t("apiKeys.limitRules.addRule")}
          </Button>
          {rules.length > 1 ? (
            <p className="text-xs text-muted-foreground">
              {t("apiKeys.limitRules.andHint")}
            </p>
          ) : null}
        </div>
      )}
    </div>
  );
}
