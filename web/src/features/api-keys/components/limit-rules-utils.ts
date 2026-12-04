import type { LimitRuleCreate } from "@/features/api-keys/schemas";
import { formatCompactNumber } from "@/utils/formatters";

export function formatKeyLimitValue(value: number, type: LimitRuleCreate["limitType"]) {
  return type === "cost_usd" ? `$${(value / 1_000_000).toFixed(2)}` : formatCompactNumber(value);
}

export type NormalizedLimitRule = {
  limitType: LimitRuleCreate["limitType"];
  limitWindow: LimitRuleCreate["limitWindow"];
  maxValue: number;
  modelFilter: string | null;
};

function normalizeLimitRule(rule: LimitRuleCreate): NormalizedLimitRule {
  const rawModelFilter = typeof rule.modelFilter === "string" ? rule.modelFilter.trim() : null;
  return {
    limitType: rule.limitType,
    limitWindow: rule.limitWindow,
    maxValue: rule.maxValue,
    modelFilter: rawModelFilter || null,
  };
}

function limitRuleSortKey(rule: NormalizedLimitRule): string {
  return [
    rule.limitType,
    rule.limitWindow,
    rule.modelFilter ?? "",
    String(rule.maxValue),
  ].join("::");
}

export function normalizeLimitRules(rules: LimitRuleCreate[]): NormalizedLimitRule[] {
  return rules
    .reduce<NormalizedLimitRule[]>((normalizedRules, rule) => {
      if (rule.maxValue > 0) {
        normalizedRules.push(normalizeLimitRule(rule));
      }
      return normalizedRules;
    }, [])
    .sort((left, right) => limitRuleSortKey(left).localeCompare(limitRuleSortKey(right)));
}

export function hasLimitRuleChanges(
  initialRules: LimitRuleCreate[],
  currentRules: LimitRuleCreate[],
): boolean {
  const initial = normalizeLimitRules(initialRules);
  const current = normalizeLimitRules(currentRules);
  if (initial.length !== current.length) {
    return true;
  }
  return initial.some((rule, index) => {
    const candidate = current[index];
    if (!candidate) {
      return true;
    }
    return (
      rule.limitType !== candidate.limitType
      || rule.limitWindow !== candidate.limitWindow
      || rule.maxValue !== candidate.maxValue
      || rule.modelFilter !== candidate.modelFilter
    );
  });
}

type RuleIdentity = Pick<LimitRuleCreate, "limitType" | "limitWindow" | "modelFilter">;

/** Type, window and model filter: what an own rule shares with the group rule it tightens. */
function ruleIdentity(rule: RuleIdentity): string {
  const modelFilter = typeof rule.modelFilter === "string" ? rule.modelFilter.trim() : "";
  return [rule.limitType, rule.limitWindow, modelFilter].join("::");
}

/** The group's rule with the same type, window and model filter, which caps the own rule. */
export function ceilingRuleOf<T extends RuleIdentity>(rule: RuleIdentity, ceiling: readonly T[]): T | undefined {
  const identity = ruleIdentity(rule);
  return ceiling.find((candidate) => ruleIdentity(candidate) === identity);
}

type CappedRule = Pick<LimitRuleCreate, "limitType" | "limitWindow" | "modelFilter" | "maxValue">;

/**
 * Whether an own rule above its group rule is a stored one kept or lowered
 * (R14): after the administrator lowers the group, the stored rule stays and
 * the group's maximum applies, so saving the key again is allowed.
 */
export function isKeptAboveCeiling(rule: CappedRule, stored: readonly CappedRule[]): boolean {
  const prior = ceilingRuleOf(rule, stored);
  return prior !== undefined && rule.maxValue <= prior.maxValue;
}

/**
 * The own rules above the group's matching rule that a save refuses (R13):
 * a rule without a matching group rule only tightens and is never above the
 * ceiling, and a stored rule that is kept or lowered stays allowed (R14).
 */
export function rulesAboveCeiling(
  rules: LimitRuleCreate[],
  ceiling: readonly CappedRule[],
  stored: readonly CappedRule[] = [],
): NormalizedLimitRule[] {
  return normalizeLimitRules(rules).filter((rule) => {
    const cap = ceilingRuleOf(rule, ceiling);
    return cap !== undefined && rule.maxValue > cap.maxValue && !isKeptAboveCeiling(rule, stored);
  });
}
