import { z } from "zod";

export const LIMIT_TYPES = ["total_tokens", "input_tokens", "output_tokens", "cost_usd", "credits"] as const;
export const LIMIT_WINDOWS = ["daily", "weekly", "monthly", "5h", "7d"] as const;

export type LimitType = (typeof LIMIT_TYPES)[number];
export type LimitWindowType = (typeof LIMIT_WINDOWS)[number];

const LimitRuleSchema = z.object({
  id: z.number(),
  limitType: z.enum(LIMIT_TYPES),
  limitWindow: z.enum(LIMIT_WINDOWS),
  maxValue: z.number(),
  currentValue: z.number(),
  modelFilter: z.string().nullable(),
  resetAt: z.iso.datetime({ offset: true }),
});

export const LimitRuleCreateSchema = z.object({
  limitType: z.enum(LIMIT_TYPES),
  limitWindow: z.enum(LIMIT_WINDOWS),
  maxValue: z.number().int().positive(),
  modelFilter: z.string().nullable().optional(),
});

/**
 * An own limit of a grouped key (`limitOverrides`), which can only lower the
 * group's matching rule; a group's rules read the same way.
 */
export const LimitOverrideSchema = z.object({
  limitType: z.enum(LIMIT_TYPES),
  limitWindow: z.enum(LIMIT_WINDOWS),
  maxValue: z.number(),
  currentValue: z.number().optional(),
  modelFilter: z.string().nullish().transform((value) => value || null),
  resetAt: z.iso.datetime({ offset: true }).nullish(),
});

/** Go encodes an empty list as null; it reads as empty. */
export const LimitOverridesSchema = z.array(LimitOverrideSchema).nullish().transform((value) => value ?? []);

export const RequestPoolSchema = z.object({
  requestsPerMinute: z.number().int().min(1).max(10000),
  maxWaitSeconds: z.number().int().min(0).max(60),
});

export const KEY_ACTORS = ["owner", "admin"] as const;

/** Set on a fork: a child key its parent's holder manages through the key API. */
export const KeyForkSchema = z.object({
  parentId: z.string(),
  parentName: z.string().default(""),
  createdBy: z.enum(KEY_ACTORS),
  updatedBy: z.enum(KEY_ACTORS),
  updatedAt: z.iso.datetime({ offset: true }),
});

const ApiKeyUsageSummarySchema = z.object({
  requestCount: z.number().int().nonnegative(),
  totalTokens: z.number().int().nonnegative(),
  cachedInputTokens: z.number().int().nonnegative(),
  totalCostUsd: z.number().nonnegative().default(0),
});

const SERVICE_TIERS = ["auto", "default", "priority", "flex", "ultrafast"] as const;
export type ServiceTierType = (typeof SERVICE_TIERS)[number];

export const TRAFFIC_CLASSES = ["foreground", "opportunistic"] as const;
export type TrafficClass = (typeof TRAFFIC_CLASSES)[number];
export const TRANSPORT_POLICY_OVERRIDES = ["smart", "always_http", "always_websocket"] as const;
export type TransportPolicyOverride = (typeof TRANSPORT_POLICY_OVERRIDES)[number];
export const REASONING_EFFORTS = ["minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent"] as const;
export type ReasoningEffortType = (typeof REASONING_EFFORTS)[number];
export const ENFORCED_REASONING_EFFORTS = ["none", ...REASONING_EFFORTS] as const;

export const ApiKeySchema = z.object({
  id: z.string(),
  name: z.string(),
  keyPrefix: z.string(),
  /** Only the key's own setting is writable. The effective value includes the parent and group. */
  imagesOnly: z.boolean().default(false),
  effectiveImagesOnly: z.boolean().default(false),
  allowedModels: z.array(z.string()).nullable(),
  applyToCodexModel: z.boolean().default(false),
  enforcedModel: z.string().nullable().default(null),
  allowedReasoningEfforts: z.array(z.enum(REASONING_EFFORTS)).nullable().default(null),
  trafficClass: z
    .enum(TRAFFIC_CLASSES)
    .default("foreground"),
  transportPolicyOverride: z.enum(TRANSPORT_POLICY_OVERRIDES).nullable().default(null),
  enforcedReasoningEffort: z.enum(ENFORCED_REASONING_EFFORTS).nullable().default(null),
  enforcedServiceTier: z
    .enum(SERVICE_TIERS)
    .nullable()
    .default(null),
  usageSections: z.string().default("upstream_limits,account_pool_usage"),
  groupId: z.string().nullable().default(null),
  expiresAt: z.iso.datetime({ offset: true }).nullable(),
  isActive: z.boolean(),
  accountAssignmentScopeEnabled: z.boolean().default(false),
  sourceAssignmentScopeEnabled: z.boolean().default(false),
  assignedAccountIds: z.array(z.string()).default([]),
  assignedSourceIds: z.array(z.string()).default([]),
  createdAt: z.iso.datetime({ offset: true }),
  lastUsedAt: z.iso.datetime({ offset: true }).nullable(),
  limits: z.array(LimitRuleSchema).default([]),
  /** A grouped key's own rules below the group's; `limits` holds the merged result. */
  limitOverrides: LimitOverridesSchema,
  /** The key signs in to the group dashboard and manages its group's keys. */
  groupAdmin: z.boolean().default(false),
  requestPool: RequestPoolSchema.nullable().default(null),
  fork: KeyForkSchema.nullable().default(null),
  usageSummary: ApiKeyUsageSummarySchema.nullable().default(null),
});

export const USAGE_SECTIONS = ["upstream_limits", "account_pool_usage"] as const;
export type UsageSection = (typeof USAGE_SECTIONS)[number];

export const USAGE_SECTION_LABELS: Record<UsageSection, string> = {
  upstream_limits: "Upstream limits",
  account_pool_usage: "Account pool usage",
};

export const ApiKeyCreateRequestSchema = z.object({
  name: z.string().min(1).max(128),
  imagesOnly: z.boolean().optional(),
  allowedModels: z.array(z.string()).optional(),
  applyToCodexModel: z.boolean().optional(),
  trafficClass: z.enum(TRAFFIC_CLASSES).optional(),
  transportPolicyOverride: z.enum(TRANSPORT_POLICY_OVERRIDES).nullable().optional(),
  enforcedModel: z.string().min(1).nullable().optional(),
  allowedReasoningEfforts: z.array(z.enum(REASONING_EFFORTS)).min(1).nullable().optional(),
  enforcedReasoningEffort: z.enum(ENFORCED_REASONING_EFFORTS).nullable().optional(),
  enforcedServiceTier: z
    .enum(SERVICE_TIERS)
    .nullable()
    .optional(),
  usageSections: z.string().optional(),
  groupId: z.string().nullable().optional(),
  weeklyTokenLimit: z.number().int().positive().nullable().optional(),
  expiresAt: z.iso.datetime({ offset: true }).nullable().optional(),
  assignedAccountIds: z.array(z.string()).optional(),
  assignedSourceIds: z.array(z.string()).optional(),
  limits: z.array(LimitRuleCreateSchema).optional(),
  limitOverrides: z.array(LimitRuleCreateSchema).optional(),
  groupAdmin: z.boolean().optional(),
  requestPool: RequestPoolSchema.nullable().optional(),
});

export const ApiKeyCreateResponseSchema = ApiKeySchema.extend({
  key: z.string(),
});

export const ApiKeyUpdateRequestSchema = z.object({
  name: z.string().min(1).max(128).optional(),
  imagesOnly: z.boolean().optional(),
  allowedModels: z.array(z.string()).nullable().optional(),
  applyToCodexModel: z.boolean().optional(),
  trafficClass: z.enum(TRAFFIC_CLASSES).optional(),
  transportPolicyOverride: z.enum(TRANSPORT_POLICY_OVERRIDES).nullable().optional(),
  enforcedModel: z.string().min(1).nullable().optional(),
  allowedReasoningEfforts: z.array(z.enum(REASONING_EFFORTS)).min(1).nullable().optional(),
  enforcedReasoningEffort: z.enum(ENFORCED_REASONING_EFFORTS).nullable().optional(),
  enforcedServiceTier: z
    .enum(SERVICE_TIERS)
    .nullable()
    .optional(),
  usageSections: z.string().optional(),
  groupId: z.string().nullable().optional(),
  weeklyTokenLimit: z.number().int().positive().nullable().optional(),
  expiresAt: z.iso.datetime({ offset: true }).nullable().optional(),
  isActive: z.boolean().optional(),
  assignedAccountIds: z.array(z.string()).optional(),
  assignedSourceIds: z.array(z.string()).optional(),
  limits: z.array(LimitRuleCreateSchema).optional(),
  limitOverrides: z.array(LimitRuleCreateSchema).optional(),
  groupAdmin: z.boolean().optional(),
  requestPool: RequestPoolSchema.nullable().optional(),
  resetUsage: z.boolean().optional(),
});

export const ApiKeyListSchema = z.array(ApiKeySchema);

export type LimitRule = z.infer<typeof LimitRuleSchema>;
export type LimitOverride = z.infer<typeof LimitOverrideSchema>;
export type RequestPool = z.infer<typeof RequestPoolSchema>;
export type LimitRuleCreate = z.infer<typeof LimitRuleCreateSchema>;
export type ApiKey = z.infer<typeof ApiKeySchema>;
export type ApiKeyCreateRequest = z.infer<typeof ApiKeyCreateRequestSchema>;
export type ApiKeyCreateResponse = z.infer<typeof ApiKeyCreateResponseSchema>;
export type ApiKeyUpdateRequest = z.infer<typeof ApiKeyUpdateRequestSchema>;

export const ModelItemSchema = z.object({
  id: z.string(),
  name: z.string(),
  sourceOnly: z.boolean().default(false),
  supportedReasoningEfforts: z.array(z.enum(REASONING_EFFORTS)).default([]),
  defaultReasoningEffort: z.enum(REASONING_EFFORTS).nullable().optional(),
});
export const ModelsResponseSchema = z.object({ models: z.array(ModelItemSchema) });
export type ModelItem = z.infer<typeof ModelItemSchema>;
