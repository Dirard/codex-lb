import type { ApiKey } from "@/features/api-keys/schemas";
import {
  GroupAdminAccountsSchema,
  GroupAdminSummarySchema,
  type GroupAdminAccountsJson,
  type GroupAdminSummaryJson,
} from "@/features/group-admin/schemas";
import { localDateISO, periodDays, shiftISODate, type KeyPagePeriod } from "@/features/key-page/period";
import { KeyPageResponseSchema, type KeyPageResponseJson } from "@/features/key-page/schemas";
import { createKeyPage, type KeyPageOptions } from "@/test/mocks/key-page-factories";
import { createWindowHealth } from "@/test/mocks/overview-factories";

type KeyJson = NonNullable<GroupAdminSummaryJson["keys"]>[number];
type MeasuresJson = GroupAdminSummaryJson["summary"];

const NOW = Date.now();
const iso = (offsetMinutes: number) => new Date(NOW + offsetMinutes * 60_000).toISOString();

export function createUsageMeasures(overrides: Partial<MeasuresJson> = {}): MeasuresJson {
  return {
    requests: 0,
    inputTokens: 0,
    outputTokens: 0,
    cachedInputTokens: 0,
    reasoningTokens: 0,
    costUsd: 0,
    errors: 0,
    cancelled: 0,
    ...overrides,
  };
}

/** One key row of the group summary: an editable key without traffic unless overridden. */
export function createGroupAdminKey(id: string, name: string, overrides: Partial<KeyJson> = {}): KeyJson {
  return {
    id,
    name,
    prefix: `sk-${id.slice(0, 6)}`,
    status: "active",
    parentId: null,
    groupAdmin: false,
    isCurrent: false,
    editable: true,
    expiresAt: null,
    lastUsedAt: iso(-30),
    createdAt: iso(-7 * 24 * 60),
    allowedModels: [],
    allowedReasoningEfforts: [],
    limitOverrides: [],
    requestPool: null,
    measures: createUsageMeasures(),
    maxLimitPercent: null,
    ...overrides,
  };
}

/** The group's weekly cost limit of $50, the ceiling of its keys' own limits. */
export const GROUP_WEEKLY_COST = {
  limitType: "cost_usd" as const,
  limitWindow: "weekly" as const,
  maxValue: 50_000_000,
  currentValue: 0,
  modelFilter: null,
};

/** GET /api/key-reports/group for a period: the group "Team A" with its keys. */
export function createGroupAdminSummary(
  keys: KeyJson[],
  { period, overrides = {} }: { period?: KeyPagePeriod; overrides?: Partial<GroupAdminSummaryJson> } = {},
): GroupAdminSummaryJson {
  const today = localDateISO();
  const range = period ?? { from: shiftISODate(today, -6), to: today };
  const days = periodDays(range);
  const total = keys.reduce(
    (sum, key) => ({
      requests: sum.requests + key.measures.requests,
      errors: sum.errors + key.measures.errors,
      costUsd: sum.costUsd + key.measures.costUsd,
    }),
    { requests: 0, errors: 0, costUsd: 0 },
  );
  const summary: GroupAdminSummaryJson = {
    generatedAt: iso(0),
    group: { id: "grp_a", name: "Team A", limits: [GROUP_WEEKLY_COST], accountCount: 2, substitutedModels: [] },
    period: {
      start: range.from,
      end: range.to,
      timezone: "UTC",
      previousStart: shiftISODate(range.from, -days),
      previousEnd: shiftISODate(range.from, -1),
      days,
    },
    summary: createUsageMeasures({ ...total, inputTokens: total.requests * 1_000, outputTokens: total.requests * 250 }),
    previous: createUsageMeasures({ requests: 100, errors: 2, costUsd: 2.5, inputTokens: 100_000, outputTokens: 25_000 }),
    daily: [{ date: range.to, total: createUsageMeasures(total) }],
    keys,
    pool: {
      scope: "group",
      accountCount: 2,
      primary: createWindowHealth(),
      secondary: createWindowHealth({ remainingPercent: 64 }),
      purchasedCredits: null,
    },
    models: ["gpt-5.1", "gpt-4o-mini"],
    ...overrides,
  };
  GroupAdminSummarySchema.parse(summary);
  return summary;
}

/** GET /api/key-reports/group/accounts: labels only, no ids or e-mails. */
export function createGroupAdminAccounts(
  substitutedModels: NonNullable<GroupAdminAccountsJson["accounts"]>[number]["substitutedModels"] = [],
): GroupAdminAccountsJson {
  const accounts: GroupAdminAccountsJson = {
    accounts: [
      {
        label: "al…@example.com",
        kind: "chatgpt",
        planType: "plus",
        status: "active",
        primary: { usedPercent: 35, resetAt: iso(120) },
        secondary: { usedPercent: 62, resetAt: iso(3 * 24 * 60) },
        substitutedModels,
      },
      {
        label: "Partner source",
        kind: "source",
        planType: null,
        status: "rate_limited",
        primary: null,
        secondary: null,
      },
    ],
  };
  GroupAdminAccountsSchema.parse(accounts);
  return accounts;
}

/**
 * The key page in the group administrator's scope: the owner's page plus the
 * account label of each request, labelled cost by account and lifetime
 * totals, without any account id.
 */
export function createGroupKeyPage(apiKey: ApiKey, options: Omit<KeyPageOptions, "scope" | "overrides"> = {}): KeyPageResponseJson {
  const page = createKeyPage(apiKey, { ...options, scope: "owner" });
  const response: KeyPageResponseJson = {
    ...page,
    scope: "group_admin",
    key: { ...page.key, groupAdmin: apiKey.groupAdmin, limitOverrides: apiKey.limitOverrides },
    recentRequests: (page.recentRequests ?? []).map((row, index) => ({
      ...row,
      accountLabel: index % 2 === 0 ? "al…@example.com" : "Other account",
    })),
    byAccount: [
      { accountId: null, label: "al…@example.com", deleted: false, requests: 100, costUsd: 1.25, share: 71.4 },
      { accountId: null, label: "Other account", deleted: false, requests: 40, costUsd: 0.5, share: 28.6 },
    ],
    lifetime: {
      requestCount: 2_500,
      failedCount: 60,
      usage: { inputTokens: 3_000_000, outputTokens: 750_000, cachedInputTokens: 900_000, reasoningTokens: 100_000, costMicrodollars: 23_450_000 },
    },
  };
  KeyPageResponseSchema.parse(response);
  return response;
}
