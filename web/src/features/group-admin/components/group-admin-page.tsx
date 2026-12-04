import { MutationCache, QueryCache, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import i18n from "@/i18n";
import { GroupAdminBadge } from "@/features/api-keys/components/group-admin-badge";
import { GroupAccountsView } from "@/features/group-admin/components/group-accounts-view";
import { GroupKeysView } from "@/features/group-admin/components/group-keys-view";
import { isGroupAdminRequired, isUnauthorized } from "@/features/key-page/hooks/use-key-page";
import { KeyReportSignOut } from "@/features/key-reports/key-report-sign-out";
import { cn } from "@/lib/utils";

type View = "keys" | "accounts";
const VIEWS: View[] = ["keys", "accounts"];

function GroupAdminDashboard({ groupName, onExit }: { groupName: string | null; onExit: (message?: string) => void }) {
  const { t } = useTranslation();
  const [view, setView] = useState<View>("keys");
  const [selectedKeyId, setSelectedKeyId] = useState<string | null>(null);
  // The polled summary's name wins over the sign-in's, so a rename shows
  // without a reload.
  const [liveName, setLiveName] = useState<string | null>(null);
  const name = liveName ?? groupName;
  return (
    <div className="space-y-4">
      <header className="flex flex-wrap items-start justify-between gap-3 border-b pb-4">
        <div className="min-w-0">
          <p className="text-[11px] font-medium uppercase tracking-wider text-muted-foreground">{t("groupAdmin.title")}</p>
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <h1 className="truncate text-2xl font-semibold tracking-tight" title={name ?? undefined}>
              {name ?? t("groupAdmin.unnamedGroup")}
            </h1>
            <GroupAdminBadge />
          </div>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <KeyReportSignOut onExit={onExit} />
        </div>
      </header>
      <div role="tablist" aria-label={t("groupAdmin.views")} className="flex gap-1 border-b">
        {VIEWS.map((value) => (
          <button
            key={value}
            type="button"
            role="tab"
            id={`group-admin-tab-${value}`}
            aria-selected={view === value}
            aria-controls={`group-admin-panel-${value}`}
            className={cn(
              "-mb-px border-b-2 px-3 py-2 text-sm font-medium transition-colors",
              view === value ? "border-primary text-foreground" : "border-transparent text-muted-foreground hover:text-foreground",
            )}
            onClick={() => setView(value)}
          >
            {t(`groupAdmin.tabs.${value}`)}
          </button>
        ))}
      </div>
      <div role="tabpanel" id={`group-admin-panel-${view}`} aria-labelledby={`group-admin-tab-${view}`}>
        {view === "keys" ? (
          <GroupKeysView selectedKeyId={selectedKeyId} onSelect={setSelectedKeyId} onExit={onExit} onGroupName={setLiveName} />
        ) : (
          <GroupAccountsView />
        )}
      </div>
    </div>
  );
}

type SessionHandlers = { exit: (message?: string) => void; roleLost: () => void };

/**
 * One login's query client. Every failed read or write passes its guard: a
 * 401 ends the session and a 403 `group_admin_required` gives up the role,
 * each once, whichever request sees it first.
 */
function createGroupSession() {
  let handlers: SessionHandlers = { exit: () => {}, roleLost: () => {} };
  let ended = false;
  const once = (leave: () => void) => {
    if (ended) return;
    ended = true;
    leave();
  };
  const exit = (message?: string) => once(() => handlers.exit(message));
  const guard = (error: unknown) => {
    if (isUnauthorized(error)) exit(i18n.t("keyReports.invalidKey"));
    else if (isGroupAdminRequired(error)) once(() => handlers.roleLost());
  };
  const client = new QueryClient({
    queryCache: new QueryCache({ onError: guard }),
    mutationCache: new MutationCache({ onError: guard }),
    defaultOptions: { queries: { retry: false, gcTime: 0, staleTime: 30_000 }, mutations: { retry: false } },
  });
  return {
    client,
    exit,
    connect: (next: SessionHandlers) => {
      handlers = next;
    },
  };
}

/**
 * The group administrator's dashboard after key sign-in (group admin R15):
 * the group header with sign-out, the Keys view and the Accounts view,
 * without the administrator navigation. Like the owner page, each login owns
 * a query cache that reads only `/api/key-reports/` and is cancelled and
 * cleared when the session ends. Any 401 ends the session; a 403
 * `group_admin_required` hands the session back to the key's own page.
 */
export function GroupAdminPage({
  group,
  onExit,
  onRoleLost,
}: {
  group: { id: string; name: string } | null;
  onExit: (message?: string) => void;
  onRoleLost: () => void;
}) {
  const [session] = useState(createGroupSession);
  useEffect(() => {
    session.connect({ exit: onExit, roleLost: onRoleLost });
  }, [session, onExit, onRoleLost]);
  useEffect(() => () => {
    void session.client.cancelQueries();
    session.client.clear();
  }, [session]);

  return (
    <QueryClientProvider client={session.client}>
      <main className="mx-auto min-h-screen w-full max-w-[1500px] px-4 py-8 sm:px-6">
        <GroupAdminDashboard groupName={group?.name ?? null} onExit={session.exit} />
      </main>
    </QueryClientProvider>
  );
}
