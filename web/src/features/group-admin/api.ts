import { del, get, patch, post } from "@/lib/api-client";
import type { KeyPagePeriod } from "@/features/key-page/period";
import {
  GroupAdminAccountsSchema,
  GroupAdminSummarySchema,
  GroupKeyCreateRequestSchema,
  GroupKeySecretSchema,
  GroupKeyUpdateRequestSchema,
  GroupKeyUpdateResponseSchema,
  type GroupKeyCreateRequest,
  type GroupKeyUpdateRequest,
} from "@/features/group-admin/schemas";

/** Every group administrator route lives under the report-session cookie's path. */
export const GROUP_ADMIN_PATH = "/api/key-reports/group";

/** The report-session cookie only, never cached, and no administrator 401 handling. */
const sessionOptions = { credentials: "same-origin", cache: "no-store", suppressUnauthorizedHandler: true } as const;

function keyPath(keyId: string): string {
  return `${GROUP_ADMIN_PATH}/keys/${encodeURIComponent(keyId)}`;
}

export function fetchGroupSummary(period: KeyPagePeriod, timezone: string, signal?: AbortSignal) {
  const params = new URLSearchParams({ start_date: period.from, end_date: period.to, timezone });
  return get(`${GROUP_ADMIN_PATH}?${params}`, GroupAdminSummarySchema, { ...sessionOptions, signal });
}

export function fetchGroupAccounts(signal?: AbortSignal) {
  return get(`${GROUP_ADMIN_PATH}/accounts`, GroupAdminAccountsSchema, { ...sessionOptions, signal });
}

/** Creates a key in the session's group; the response carries its secret once. */
export function createGroupKey(payload: GroupKeyCreateRequest) {
  return post(`${GROUP_ADMIN_PATH}/keys`, GroupKeySecretSchema, {
    ...sessionOptions,
    body: GroupKeyCreateRequestSchema.parse(payload),
  });
}

export function updateGroupKey(keyId: string, payload: GroupKeyUpdateRequest) {
  return patch(keyPath(keyId), GroupKeyUpdateResponseSchema, {
    ...sessionOptions,
    body: GroupKeyUpdateRequestSchema.parse(payload),
  });
}

/** Issues a new secret, shown once; clients with the old one stop working. */
export function regenerateGroupKey(keyId: string) {
  return post(`${keyPath(keyId)}/regenerate`, GroupKeySecretSchema, sessionOptions);
}

export function deleteGroupKey(keyId: string) {
  return del(keyPath(keyId), sessionOptions);
}
