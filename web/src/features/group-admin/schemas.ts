import { z } from "zod";

import { SubstitutedModelSchema } from "@/features/accounts/schemas";
import {
  LimitOverridesSchema,
  LimitRuleCreateSchema,
  REASONING_EFFORTS,
  RequestPoolSchema,
} from "@/features/api-keys/schemas";
import { KeyPagePoolSchema } from "@/features/key-page/schemas";
import { KeyReportPeriodSchema, UsageMeasuresSchema } from "@/features/reports/schemas";

/**
 * The group administrator's contract (`/api/key-reports/group`, group admin
 * use case 2). Go encodes empty slices as null, which the lists read as
 * empty; the group is always the session key's, never one the client names.
 */
const Time = z.iso.datetime({ offset: true });

function list<T extends z.ZodType>(item: T) {
  return z.array(item).nullish().transform((value) => value ?? []);
}

export const GROUP_KEY_STATUSES = ["active", "disabled", "expired"] as const;

/** A key of the group as a write returns it: properties without period measures. */
export const GroupAdminKeyRowSchema = z.object({
  id: z.string(),
  name: z.string(),
  prefix: z.string(),
  status: z.enum(GROUP_KEY_STATUSES),
  parentId: z.string().nullable().default(null),
  groupAdmin: z.boolean().default(false),
  isCurrent: z.boolean().default(false),
  /** Neither a fork, a group-admin key nor the caller's own key (R10). */
  editable: z.boolean().default(false),
  expiresAt: Time.nullable().default(null),
  lastUsedAt: Time.nullable().default(null),
  createdAt: Time,
  allowedModels: list(z.string()),
  allowedReasoningEfforts: list(z.string()),
  limitOverrides: LimitOverridesSchema,
  requestPool: RequestPoolSchema.nullable().default(null),
});

/** One row of the summary's keys: the key with its period measures. */
export const GroupAdminKeySchema = GroupAdminKeyRowSchema.extend({
  measures: UsageMeasuresSchema,
  maxLimitPercent: z.number().nullable().default(null),
});

const GroupAdminDaySchema = z.object({
  date: z.iso.date(),
  total: UsageMeasuresSchema,
});

/** The group's ChatGPT accounts by the model they currently get for one name (R18). */
const GroupSubstitutedModelSchema = z.object({
  model: z.string(),
  substituted: z.number().int().nonnegative(),
  genuine: z.number().int().nonnegative(),
  unknown: z.number().int().nonnegative(),
});

/** GET /api/key-reports/group: the group's period, keys and remaining pool in one snapshot (R5). */
export const GroupAdminSummarySchema = z.object({
  generatedAt: z.string(),
  group: z.object({
    id: z.string(),
    name: z.string(),
    /** Each key's limits; a key's own limits may only be lower (R13). */
    limits: LimitOverridesSchema,
    accountCount: z.number().int().nonnegative(),
    /** Models that accounts of the group get a weaker one for. */
    substitutedModels: list(GroupSubstitutedModelSchema),
  }),
  period: KeyReportPeriodSchema,
  summary: UsageMeasuresSchema,
  previous: UsageMeasuresSchema.nullable(),
  daily: list(GroupAdminDaySchema),
  keys: list(GroupAdminKeySchema),
  pool: KeyPagePoolSchema.nullable(),
  /** The model ids the key editor offers. */
  models: list(z.string()),
});

const QuotaWindowSchema = z.object({
  usedPercent: z.number().nullable(),
  resetAt: Time.nullable().default(null),
});

/** One account of the group, by label only: no ids, e-mails or tokens (R6, R8). */
export const GroupAdminAccountSchema = z.object({
  label: z.string(),
  kind: z.string(),
  planType: z.string().nullish().transform((value) => value || null),
  status: z.string(),
  primary: QuotaWindowSchema.nullish().transform((value) => value ?? null),
  secondary: QuotaWindowSchema.nullish().transform((value) => value ?? null),
  substitutedModels: list(SubstitutedModelSchema),
});

export const GroupAdminAccountsSchema = z.object({
  accounts: list(GroupAdminAccountSchema),
});

/**
 * The write bodies accept only these fields (R9); a strict schema keeps any
 * other field from reaching the server, which would refuse it.
 */
const writeFields = {
  name: z.string().trim().min(1).max(128),
  expiresAt: Time.nullable().optional(),
  allowedModels: z.array(z.string()).nullable().optional(),
  allowedReasoningEfforts: z.array(z.enum(REASONING_EFFORTS)).min(1).nullable().optional(),
  limitOverrides: z.array(LimitRuleCreateSchema).optional(),
  requestPool: RequestPoolSchema.nullable().optional(),
};

export const GroupKeyCreateRequestSchema = z.strictObject(writeFields);

export const GroupKeyUpdateRequestSchema = z.strictObject({
  ...writeFields,
  name: writeFields.name.optional(),
  isActive: z.boolean().optional(),
});

/**
 * Create and regenerate: the plaintext key, shown once. Only the secret is
 * required, so a row shape the dashboard does not know never loses it.
 */
export const GroupKeySecretSchema = z.object({
  apiKey: z.object({ id: z.string() }).loose().optional(),
  key: z.string(),
});

export const GroupKeyUpdateResponseSchema = z.object({ id: z.string() }).loose();

export type GroupAdminKeyRow = z.infer<typeof GroupAdminKeyRowSchema>;
export type GroupAdminKey = z.infer<typeof GroupAdminKeySchema>;
export type GroupAdminSummary = z.infer<typeof GroupAdminSummarySchema>;
export type GroupSubstitutedModel = z.infer<typeof GroupSubstitutedModelSchema>;
export type GroupAdminAccount = z.infer<typeof GroupAdminAccountSchema>;
export type GroupAdminAccounts = z.infer<typeof GroupAdminAccountsSchema>;
export type GroupKeyCreateRequest = z.infer<typeof GroupKeyCreateRequestSchema>;
export type GroupKeyUpdateRequest = z.infer<typeof GroupKeyUpdateRequestSchema>;
/** The JSON the server sends, before null lists are read as empty. */
export type GroupAdminSummaryJson = z.input<typeof GroupAdminSummarySchema>;
export type GroupAdminAccountsJson = z.input<typeof GroupAdminAccountsSchema>;
