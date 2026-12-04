import { del, get, post } from "@/lib/api-client";
import { ReportsResponseSchema } from "@/features/reports/schemas";
import { ApiKeySchema } from "@/features/api-keys/schemas";
import { z } from "zod";

export const KeyReportsSchema = ReportsResponseSchema.omit({ byAccount: true }).extend({
  limits: ApiKeySchema.shape.limits,
  group: z.object({
    name: z.string(),
    accountQuota: z.object({
      accountCount: z.number().int().nonnegative(),
      purchasedCredits: z.number().nonnegative().nullable().default(null),
      creditsUnlimited: z.boolean().default(false),
      creditsKnownAccountCount: z.number().int().nonnegative().default(0),
      windows: z.array(z.object({
        window: z.enum(["primary", "secondary", "monthly"]),
        usedPercent: z.number().min(0).max(100),
        accountCount: z.number().int().positive(),
        nextResetAt: z.iso.datetime({ offset: true }).nullable().optional(),
      })),
    }).nullable().default(null),
    keys: z.array(ApiKeySchema.pick({ id: true, name: true, isActive: true, expiresAt: true, limits: true })
      .extend({ isCurrent: z.boolean() })),
  }).nullable().default(null),
});
export type KeyReport = z.infer<typeof KeyReportsSchema>;

/**
 * The report session's state. An authenticated session names the key's role
 * (`owner` or `group_admin`, derived from the key on every read) and, for a
 * group administrator, its group.
 */
const SessionSchema = z.object({
  authenticated: z.boolean(),
  role: z.string().optional(),
  group: z.object({ id: z.string(), name: z.string() }).nullish(),
});
type SessionState = z.infer<typeof SessionSchema>;
const sessionOptions = { credentials: "same-origin", cache: "no-store", suppressUnauthorizedHandler: true } as const;

/** A signed-in key: its own report page, or its group's dashboard. */
export type KeyReportSession =
  | { role: "owner"; group: null }
  | { role: "group_admin"; group: { id: string; name: string } | null };

/** The surface a session state opens; null when signed out. An unknown role reads as the owner's. */
export function keyReportSessionOf(state: SessionState): KeyReportSession | null {
  if (!state.authenticated) return null;
  return state.role === "group_admin" ? { role: "group_admin", group: state.group ?? null } : { role: "owner", group: null };
}

export function getKeyReportSession(signal?: AbortSignal) {
  return get("/api/key-reports/session", SessionSchema, { ...sessionOptions, signal });
}

export function createKeyReportSession(apiKey: string, signal?: AbortSignal) {
  return post("/api/key-reports/session", SessionSchema.extend({ authenticated: z.literal(true) }), {
    ...sessionOptions, headers: { Authorization: `Bearer ${apiKey}` }, signal,
  });
}

/**
 * Exchanges the key for a report session and resolves its role: from the
 * creation response when it names one, otherwise from a session read with
 * the new cookie; without a role the key opens its own report, whose reads
 * end the session if the cookie did not hold. The key is sent only once.
 */
export async function signInWithKey(apiKey: string, signal?: AbortSignal): Promise<KeyReportSession> {
  const created = await createKeyReportSession(apiKey, signal);
  const state = created.role ? created : await getKeyReportSession(signal);
  return keyReportSessionOf(state) ?? { role: "owner", group: null };
}

export function deleteKeyReportSession() {
  return del("/api/key-reports/session", SessionSchema.extend({ authenticated: z.literal(false) }), sessionOptions);
}
