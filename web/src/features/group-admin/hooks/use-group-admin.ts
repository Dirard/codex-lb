import { keepPreviousData, useMutation, useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";

import {
  createGroupKey,
  deleteGroupKey,
  fetchGroupAccounts,
  fetchGroupSummary,
  regenerateGroupKey,
  updateGroupKey,
} from "@/features/group-admin/api";
import type { GroupKeyCreateRequest, GroupKeyUpdateRequest } from "@/features/group-admin/schemas";
import { KEY_PAGE_QUERY_KEY } from "@/features/key-page/api";
import { KEY_PAGE_POLL_MS } from "@/features/key-page/hooks/use-key-page";
import { includesToday, type KeyPagePeriod } from "@/features/key-page/period";

export const GROUP_ADMIN_QUERY_KEY = ["group-admin"] as const;

/**
 * The group's period summary: polled every 60 s while visible and the period
 * includes today, like the key page, otherwise read once. Previous data
 * stays visible while a refetch runs or fails.
 */
export function useGroupSummary(period: KeyPagePeriod, timezone: string) {
  const live = includesToday(period);
  return useQuery({
    queryKey: [...GROUP_ADMIN_QUERY_KEY, "summary", period.from, period.to, timezone],
    queryFn: ({ signal }) => fetchGroupSummary(period, timezone, signal),
    refetchInterval: live ? KEY_PAGE_POLL_MS : false,
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: live,
    placeholderData: keepPreviousData,
    staleTime: live ? 10_000 : 5 * 60_000,
    retry: false,
  });
}

/** The group's accounts with their current quotas, polled every 60 s while visible. */
export function useGroupAccounts() {
  return useQuery({
    queryKey: [...GROUP_ADMIN_QUERY_KEY, "accounts"],
    queryFn: ({ signal }) => fetchGroupAccounts(signal),
    refetchInterval: KEY_PAGE_POLL_MS,
    refetchIntervalInBackground: false,
    staleTime: 10_000,
    retry: false,
  });
}

/** After a key write: the summary and every key page of the group. */
export function invalidateGroupViews(queryClient: QueryClient): Promise<unknown> {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: GROUP_ADMIN_QUERY_KEY }),
    queryClient.invalidateQueries({ queryKey: KEY_PAGE_QUERY_KEY }),
  ]);
}

/**
 * The four key writes of a group administrator (R9). Each refreshes the
 * group's views; callers report the outcome where the action was taken.
 */
export function useGroupKeyMutations() {
  const queryClient = useQueryClient();
  const onSuccess = () => void invalidateGroupViews(queryClient);
  const create = useMutation({
    mutationFn: (payload: GroupKeyCreateRequest) => createGroupKey(payload),
    onSuccess,
  });
  const update = useMutation({
    mutationFn: ({ keyId, payload }: { keyId: string; payload: GroupKeyUpdateRequest }) => updateGroupKey(keyId, payload),
    onSuccess,
  });
  const regenerate = useMutation({
    mutationFn: (keyId: string) => regenerateGroupKey(keyId),
    onSuccess,
  });
  const remove = useMutation({
    mutationFn: (keyId: string) => deleteGroupKey(keyId),
    onSuccess: (_result, keyId) => {
      queryClient.removeQueries({ queryKey: [...KEY_PAGE_QUERY_KEY, "group", keyId] });
      onSuccess();
    },
  });
  return { create, update, regenerate, remove };
}
