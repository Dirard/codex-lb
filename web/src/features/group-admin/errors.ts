import type { TFunction } from "i18next";

import { ApiError } from "@/lib/api-client";

/** The refusals of the group administrator routes, each with its own message. */
const KNOWN_CODES = new Set([
  "group_admin_required",
  "key_protected",
  "key_not_found",
  "invalid_request",
  "limit_above_group",
  "invalid_limit",
  "invalid_request_pool",
]);

/** A refusal as a sentence: known codes are translated, any other keeps the server's message. */
export function groupAdminErrorMessage(t: TFunction, error: unknown, fallback: string): string {
  if (error instanceof ApiError && KNOWN_CODES.has(error.code)) return t(`groupAdmin.errors.${error.code}`);
  if (error instanceof Error && error.message) return error.message;
  return fallback;
}
