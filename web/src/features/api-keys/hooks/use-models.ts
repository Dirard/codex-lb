import { useQuery } from "@tanstack/react-query";

import { listModels } from "@/features/api-keys/api";

export type { ModelItem } from "@/features/api-keys/schemas";

/** The administrator's model catalog; disabled where a picker gets its models elsewhere. */
export function useModels(enabled = true) {
  return useQuery({
    queryKey: ["models"],
    queryFn: listModels,
    enabled,
    staleTime: 5 * 60 * 1000,
    select: (data) => data.models,
  });
}
