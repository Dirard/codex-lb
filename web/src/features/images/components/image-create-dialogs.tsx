import { useMutation, useQueryClient } from "@tanstack/react-query";
import { lazy, Suspense } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";

import { SpinnerBlock } from "@/components/ui/spinner";
import { useAccountGroupMutations } from "@/features/account-groups/hooks/use-account-groups";
import { createApiKey } from "@/features/api-keys/api";
import { ApiKeyCreatedDialog } from "@/features/api-keys/components/api-key-created-dialog";
import type { ApiKeyCreateRequest } from "@/features/api-keys/schemas";
import { invalidateKeyViews } from "@/features/key-page/api";

const AccountGroupDialog = lazy(() =>
  import("@/features/account-groups/components/account-group-dialog").then((m) => ({ default: m.AccountGroupDialog })),
);
const ApiKeyCreateDialog = lazy(() =>
  import("@/features/api-keys/components/api-key-create-dialog").then((m) => ({ default: m.ApiKeyCreateDialog })),
);

export type ImageCreation = "group" | { groupId: string | null } | null;

export function ImageCreateDialogs({ creating, onClose }: { creating: ImageCreation; onClose: () => void }) {
  const { t } = useTranslation();
  const client = useQueryClient();
  const { createMutation: createGroup } = useAccountGroupMutations();
  const createKey = useMutation({
    mutationFn: (payload: ApiKeyCreateRequest) => createApiKey(payload),
    // Drop the one-time secret as soon as the dialog releases the mutation.
    gcTime: 0,
    onSuccess: () => {
      toast.success(t("apiKeys.toasts.created"));
      void invalidateKeyViews(client);
    },
    onError: (error: Error) => toast.error(error.message || t("apiKeys.toasts.createFailed")),
  });

  return (
    <Suspense fallback={<SpinnerBlock />}>
      {creating === "group" ? (
        <AccountGroupDialog
          open
          group={null}
          defaultImagesOnly
          busy={createGroup.isPending}
          onOpenChange={(open) => { if (!open && !createGroup.isPending) onClose(); }}
          onSubmit={async (payload) => { await createGroup.mutateAsync(payload); }}
        />
      ) : creating ? (
        <ApiKeyCreateDialog
          open
          defaultImagesOnly
          defaultGroupId={creating.groupId}
          busy={createKey.isPending}
          onOpenChange={(open) => { if (!open && !createKey.isPending) onClose(); }}
          onSubmit={async (payload) => { await createKey.mutateAsync(payload); }}
        />
      ) : null}
      <ApiKeyCreatedDialog
        open={createKey.isSuccess}
        apiKey={createKey.data?.key ?? null}
        onOpenChange={(open) => { if (!open) createKey.reset(); }}
      />
    </Suspense>
  );
}
