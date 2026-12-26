/// <reference types="node" />

import { VideoAccountsResponseSchema, VideoJobsResponseSchema, VideoKeysResponseSchema, VideoSummarySchema } from "@/features/video/schemas";
import { spawn, type ChildProcess } from "node:child_process";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { createServer } from "node:http";
import path from "node:path";
import { afterAll, beforeAll, describe, expect, it } from "vitest";

import { server as mocks } from "@/test/mocks/server";
import { AuthSessionSchema } from "@/features/auth/schemas";
import { AccountsResponseSchema, RuntimeConnectAddressResponseSchema } from "@/features/accounts/schemas";
import { AccountGroupListSchema, AccountGroupSchema } from "@/features/account-groups/schemas";
import { ApiKeyCreateResponseSchema, ApiKeyListSchema, ApiKeySchema, ModelsResponseSchema } from "@/features/api-keys/schemas";
import { DashboardSettingsSchema } from "@/features/settings/schemas";
import { buildSettingsUpdateRequest } from "@/features/settings/payload";
import { ConversationsResponseSchema, DashboardOverviewSchema, DashboardProjectionsSchema, DashboardStatusSchema, RequestLogsResponseSchema } from "@/features/dashboard/schemas";
import { KeyUsageReportSchema, ReportsResponseSchema } from "@/features/reports/schemas";
import { KEY_USAGE_CSV_HEADER } from "@/test/mocks/key-usage-report-factories";
import { ModelSourceSchema, ModelSourcesResponseSchema } from "@/features/model-sources/schemas";
import { ModelPriceDeleteSchema, ModelPriceSaveSchema, ModelPricesSchema } from "@/features/model-prices/model-price";
import { ConversationArchiveFileSchema, ConversationArchiveRecordsResponseSchema } from "@/features/conversation-archive/schemas";
import { StickySessionsDeleteResponseSchema, StickySessionsListResponseSchema } from "@/features/sticky-sessions/schemas";
import { KeyReportsSchema } from "@/features/key-reports/api";
import { KeyPageResponseSchema, KeyRequestsResponseSchema } from "@/features/key-page/schemas";
import { ShellStatusSchema } from "@/components/layout/shell-status";
import { OverviewResponseSchema } from "@/features/overview/schemas";
import { DirectorySchema } from "@/features/search/api";
import { GroupsSummarySchema } from "@/features/groups/schemas";
import { ImageSummarySchema } from "@/features/images/api";
import { KeyBulkResponseSchema, KeyIdsSchema, KeysPageSchema } from "@/features/keys/schemas";
import { GroupAdminAccountsSchema, GroupAdminSummarySchema, GroupKeySecretSchema } from "@/features/group-admin/schemas";

// Exercise the dashboard's real parsers against a freshly built binary rather
// than teaching mocks the same contract mistake as the server. No ChatGPT
// accounts or real provider requests are created by this offline contract test.
const binary = process.env.CODEX_LB_TEST_BINARY;

describe.skipIf(!binary)("Go runtime dashboard contracts", () => {
  let child: ChildProcess | undefined;
  let directory = "";
  let base = "";
  let cookie = "";

  beforeAll(async () => {
    mocks.close();
    directory = await mkdtemp(path.join(tmpdir(), "codex-lb-contract-"));
    await startRuntime();
    const initial = AuthSessionSchema.parse(await request("/api/dashboard-auth/session"));
    // First-run setup always needs the one-time token the server writes to its data directory.
    expect(initial).toMatchObject({ authenticated: false, bootstrapRequired: true, bootstrapTokenRequired: true, bootstrapTokenSource: "file" });
    const bootstrapToken = (await readFile(path.join(directory, "dashboard-bootstrap-token"), "utf8")).trim();
    const session = AuthSessionSchema.parse(await request("/api/dashboard-auth/password/setup", "POST", { password: "synthetic-test-password", bootstrapToken }));
    expect(session.authenticated).toBe(true);
    expect(session.bootstrapTokenRequired).toBe(false);
  });

  async function startRuntime() {
    // Offline model sources are loopback stubs, which need the private-source opt-in.
    child = spawn(binary!, ["serve", "--listen", "127.0.0.1:0", "--data-dir", directory, "--shutdown-grace", "0s", "--allow-private-model-sources"], {
      env: { PATH: process.env.PATH },
      stdio: ["ignore", "ignore", "pipe"],
    });
    base = await new Promise<string>((resolve, reject) => {
      let pending = "";
      const timeout = setTimeout(() => reject(new Error("Go server did not become ready")), 5_000);
      child!.once("error", () => { clearTimeout(timeout); reject(new Error("Cannot start Go test binary")); });
      child!.once("exit", () => { clearTimeout(timeout); reject(new Error("Go test binary exited before readiness")); });
      child!.stderr!.on("data", (chunk: Buffer) => {
        pending += chunk.toString("utf8");
        const lines = pending.split("\n");
        pending = lines.pop() ?? "";
        for (const line of lines) {
          let record: { msg?: string; address?: string };
          try { record = JSON.parse(line); } catch { continue; }
          if (record.msg === "codex-lb ready" && record.address?.startsWith("127.0.0.1:")) {
            clearTimeout(timeout);
            resolve(`http://${record.address}`);
          }
        }
      });
    });
  }

  afterAll(async () => {
    await stopRuntime();
    if (directory) await rm(directory, { recursive: true, force: true });
  });

  async function stopRuntime() {
    if (child && child.exitCode === null && child.signalCode === null) {
      await new Promise<void>((resolve) => {
        const timeout = setTimeout(() => child?.kill("SIGKILL"), 3_000);
        child!.once("exit", () => { clearTimeout(timeout); resolve(); });
        child!.kill("SIGTERM");
      });
    }
    child = undefined;
  }

  async function request(route: string, method = "GET", body?: unknown): Promise<unknown> {
    const response = await fetch(base + route, {
      method,
      headers: { ...(cookie ? { Cookie: cookie } : {}), ...(body !== undefined ? { "Content-Type": "application/json" } : {}) },
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: AbortSignal.timeout(4_000),
    });
    const nextCookie = response.headers.get("set-cookie");
    if (nextCookie) cookie = nextCookie.split(";")[0];
    expect(response.status, `${method} ${route}`).toBeLessThan(300);
    if (response.status === 204) return null;
    return response.json();
  }

  it("returns parseable empty dashboard, report, model and account pages", async () => {
    AccountsResponseSchema.parse(await request("/api/accounts"));
    expect(RuntimeConnectAddressResponseSchema.parse(await request("/api/settings/runtime/connect-address")).connectAddress).toBe("<codex-lb-ip-or-dns>");
    AccountGroupListSchema.parse(await request("/api/account-groups/"));
    ApiKeyListSchema.parse(await request("/api/api-keys/"));
    ModelsResponseSchema.parse(await request("/api/models"));
    ModelSourcesResponseSchema.parse(await request("/api/model-sources"));
    ModelPricesSchema.parse(await request("/api/model-prices"));
    VideoAccountsResponseSchema.parse(await request("/api/video/accounts"));
    VideoKeysResponseSchema.parse(await request("/api/video/keys"));
    VideoJobsResponseSchema.parse(await request("/api/video/jobs"));
    VideoSummarySchema.parse(await request("/api/video/summary"));
    DashboardSettingsSchema.parse(await request("/api/settings"));
    DashboardOverviewSchema.parse(await request("/api/dashboard/overview"));
    DashboardProjectionsSchema.parse(await request("/api/dashboard/projections"));
    expect(DashboardStatusSchema.parse(await request("/api/dashboard/status")).lastSyncAt).toBeNull();
    RequestLogsResponseSchema.parse(await request("/api/request-logs"));
    ConversationsResponseSchema.parse(await request("/api/conversations"));
    ReportsResponseSchema.parse(await request("/api/reports"));
    const shell = ShellStatusSchema.parse(await request("/api/dashboard/status"));
    expect(shell).toMatchObject({ ready: true, lastSyncAt: null, reauthRequiredAccounts: 0 });
    const overview = OverviewResponseSchema.parse(await request("/api/overview?timezone=Europe/Prague"));
    expect(overview.timezone).toBe("Europe/Prague");
    expect(overview.groups.map((row) => row.id)).toEqual([null]);
    DirectorySchema.parse(await request("/api/directory"));
    RequestLogsResponseSchema.parse(await request("/api/request-logs?timeframe=30d"));
    ConversationsResponseSchema.parse(await request("/api/conversations?timeframe=1h"));
    ConversationsResponseSchema.parse(await request("/api/conversations?timeframe=24h"));
  });

  it("serves the key usage report and its CSV export to an administrator", async () => {
    const report = KeyUsageReportSchema.parse(await request("/api/reports/keys?timezone=Europe/Prague"));
    expect(report.period).toMatchObject({ timezone: "Europe/Prague", days: 7 });
    expect(report.selection).toMatchObject({ allKeys: true, groupIds: [], keyIds: [], ungrouped: false });
    expect(report.daily).toHaveLength(7);
    const anonymous = await fetch(base + "/api/reports/keys", { signal: AbortSignal.timeout(4_000) });
    expect(anonymous.status).toBe(401);
    const csv = await fetch(base + "/api/reports/keys/export.csv?timezone=Europe/Prague", {
      headers: { Cookie: cookie },
      signal: AbortSignal.timeout(4_000),
    });
    expect(csv.status).toBe(200);
    expect(csv.headers.get("content-type")).toMatch(/^text\/csv/);
    expect(csv.headers.get("content-disposition")).toMatch(/^attachment/);
    expect((await csv.text()).split(/\r?\n/)[0]).toBe(KEY_USAGE_CSV_HEADER);
  });

  it("serves the overview pages only to an administrator, with Server-Timing", async () => {
    for (const route of ["/api/overview", "/api/directory", "/api/dashboard/status"]) {
      const anonymous = await fetch(base + route, { signal: AbortSignal.timeout(4_000) });
      expect(anonymous.status, route).toBe(401);
      const signedIn = await fetch(base + route, { headers: { Cookie: cookie }, signal: AbortSignal.timeout(4_000) });
      expect(signedIn.status, route).toBe(200);
      expect(signedIn.headers.get("server-timing"), route).toMatch(/^app;dur=\d+(\.\d)?$/);
    }
    const unknownZone = await fetch(`${base}/api/overview?timezone=Mars/Olympus`, { headers: { Cookie: cookie }, signal: AbortSignal.timeout(4_000) });
    expect(unknownZone.status).toBe(400);
    const created = ApiKeyCreateResponseSchema.parse(await request("/api/api-keys/", "POST", { name: "contract single key" }));
    const one = ApiKeySchema.parse(await request(`/api/api-keys/${created.id}`));
    expect(one.id).toBe(created.id);
    const directory = DirectorySchema.parse(await request("/api/directory"));
    expect(directory.keys.find((key) => key.id === created.id)).toMatchObject({ status: "active", prefix: created.keyPrefix });
    await request(`/api/api-keys/${created.id}`, "DELETE");
    expect(DirectorySchema.parse(await request("/api/directory")).keys.some((key) => key.id === created.id)).toBe(false);
  });

  it("serves the accounts list with the shell status and Server-Timing to an administrator only", async () => {
    const anonymous = await fetch(`${base}/api/accounts`, { signal: AbortSignal.timeout(4_000) });
    expect(anonymous.status).toBe(401);
    const signedIn = await fetch(`${base}/api/accounts`, { headers: { Cookie: cookie }, signal: AbortSignal.timeout(4_000) });
    expect(signedIn.status).toBe(200);
    expect(signedIn.headers.get("server-timing")).toMatch(/^app;dur=\d+(\.\d)?$/);
    const list = AccountsResponseSchema.parse(await signedIn.json());
    expect(list.accounts).toEqual([]);
    expect(list.shell).toMatchObject({ ready: true, reauthRequiredAccounts: 0, availableResetCredits: 0 });
  });

  it("serves the key page to the administrator and, redacted, to the key owner", async () => {
    const created = ApiKeyCreateResponseSchema.parse(await request("/api/api-keys/", "POST", { name: "contract key page" }));
    for (const route of [`/api/api-keys/${created.id}/page`, `/api/api-keys/${created.id}/requests`]) {
      const anonymous = await fetch(base + route, { signal: AbortSignal.timeout(4_000) });
      expect(anonymous.status, route).toBe(401);
      const signedIn = await fetch(base + route, { headers: { Cookie: cookie }, signal: AbortSignal.timeout(4_000) });
      expect(signedIn.status, route).toBe(200);
      expect(signedIn.headers.get("server-timing"), route).toMatch(/^app;dur=\d+(\.\d)?$/);
    }
    const admin = KeyPageResponseSchema.parse(await request(`/api/api-keys/${created.id}/page?timezone=Europe/Prague`));
    expect(admin).toMatchObject({ scope: "admin", key: { id: created.id, status: "active" }, period: { days: 7, includesToday: true } });
    expect(admin.shell).toBeDefined();
    expect(admin.lifetime).toBeDefined();
    KeyRequestsResponseSchema.parse(await request(`/api/api-keys/${created.id}/requests?limit=10&errors_only=true`));
    const login = await fetch(`${base}/api/key-reports/session`, {
      method: "POST", headers: { Authorization: `Bearer ${created.key}` }, signal: AbortSignal.timeout(4_000),
    });
    expect(login.status).toBe(200);
    const ownerCookie = (login.headers.get("set-cookie") ?? "").split(";")[0];
    const owner = (route: string) => fetch(base + route, { headers: { Cookie: ownerCookie }, signal: AbortSignal.timeout(4_000) });
    const page = await owner("/api/key-reports/page?timezone=UTC");
    expect(page.status).toBe(200);
    expect(page.headers.get("cache-control")).toBe("no-store");
    expect(page.headers.get("vary") ?? "").toContain("Cookie");
    expect(page.headers.get("content-encoding")).toBe("gzip");
    expect(page.headers.get("server-timing")).toMatch(/^app;dur=\d+(\.\d)?$/);
    const body = await page.json();
    expect(KeyPageResponseSchema.parse(body)).toMatchObject({ scope: "owner", key: { id: created.id } });
    for (const field of ["shell", "byAccount", "lifetime"]) expect(body).not.toHaveProperty(field);
    expect(body.key).not.toHaveProperty("assignedAccounts");
    KeyRequestsResponseSchema.parse(await (await owner("/api/key-reports/requests?limit=5&errors_only=false")).json());
    expect((await owner(`/api/key-reports/page?api_key_id=${created.id}`)).status).toBe(400);
    await request(`/api/api-keys/${created.id}`, "DELETE");
    expect((await owner("/api/key-reports/page")).status).toBe(401);
  });

  it("lets a group administrator key read its group and manage the group's plain keys", async () => {
    const team = AccountGroupSchema.parse(await request("/api/account-groups/", "POST", {
      name: "Contract admin group", accountIds: [], limits: [{ limitType: "cost_usd", limitWindow: "daily", maxValue: 50_000_000 }],
    }));
    const lead = ApiKeyCreateResponseSchema.parse(await request("/api/api-keys/", "POST", { name: "contract lead", groupId: team.id }));
    const member = ApiKeyCreateResponseSchema.parse(await request("/api/api-keys/", "POST", { name: "contract member", groupId: team.id }));
    const marked = ApiKeySchema.parse(await request(`/api/api-keys/${lead.id}`, "PATCH", { groupAdmin: true }));
    expect(marked.groupAdmin).toBe(true);
    const signIn = async (secret: string) => {
      const login = await fetch(`${base}/api/key-reports/session`, {
        method: "POST", headers: { Authorization: `Bearer ${secret}` }, signal: AbortSignal.timeout(4_000),
      });
      expect(login.status).toBe(200);
      return { cookie: (login.headers.get("set-cookie") ?? "").split(";")[0], state: await login.json() };
    };
    const leadSession = await signIn(lead.key);
    expect(leadSession.state).toEqual({ authenticated: true, role: "group_admin", group: { id: team.id, name: "Contract admin group" } });
    const call = (route: string, method = "GET", body?: unknown, sessionCookie = leadSession.cookie) => fetch(base + route, {
      method, signal: AbortSignal.timeout(4_000),
      headers: { Cookie: sessionCookie, ...(body !== undefined ? { "Content-Type": "application/json" } : {}) },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const summaryResponse = await call("/api/key-reports/group?timezone=UTC");
    expect(summaryResponse.status).toBe(200);
    expect(summaryResponse.headers.get("cache-control")).toBe("no-store");
    const summaryBody = await summaryResponse.json();
    expect(summaryBody.group.substitutedModels).toEqual([]);
    const summary = GroupAdminSummarySchema.parse(summaryBody);
    expect(summary.group).toMatchObject({ id: team.id, accountCount: 0 });
    expect(summary.keys.find((key) => key.id === lead.id)).toMatchObject({ isCurrent: true, groupAdmin: true, editable: false });
    expect(summary.keys.find((key) => key.id === member.id)).toMatchObject({ isCurrent: false, editable: true });
    expect(GroupAdminAccountsSchema.parse(await (await call("/api/key-reports/group/accounts")).json()).accounts).toEqual([]);
    const page = await (await call(`/api/key-reports/group/keys/${member.id}/page?timezone=UTC`)).json();
    expect(KeyPageResponseSchema.parse(page)).toMatchObject({ scope: "group_admin", key: { id: member.id } });
    expect(page).toHaveProperty("lifetime");
    expect(page).toHaveProperty("byAccount");
    expect(page).not.toHaveProperty("shell");
    KeyRequestsResponseSchema.parse(await (await call(`/api/key-reports/group/keys/${member.id}/requests?limit=5`)).json());
    const created = await call("/api/key-reports/group/keys", "POST", {
      name: "contract created", limitOverrides: [{ limitType: "cost_usd", limitWindow: "daily", maxValue: 10_000_000, modelFilter: null }],
    });
    expect(created.status).toBe(201);
    const secret = GroupKeySecretSchema.parse(await created.json());
    expect(secret.key).toMatch(/^sk-clb-/);
    const above = await call("/api/key-reports/group/keys", "POST", {
      name: "contract above", limitOverrides: [{ limitType: "cost_usd", limitWindow: "daily", maxValue: 90_000_000, modelFilter: null }],
    });
    expect(above.status).toBe(400);
    expect((await above.json()).error.code).toBe("limit_above_group");
    expect((await call(`/api/key-reports/group/keys/${lead.id}`, "PATCH", { isActive: false })).status).toBe(403);
    expect((await call(`/api/key-reports/group/keys/${member.id}`, "PATCH", { isActive: false })).status).toBe(200);
    expect((await call(`/api/key-reports/group/keys/${secret.apiKey?.id}`, "DELETE")).status).toBe(204);
    const disabledLogin = await fetch(`${base}/api/key-reports/session`, {
      method: "POST", headers: { Authorization: `Bearer ${member.key}` }, signal: AbortSignal.timeout(4_000),
    });
    expect(disabledLogin.status).toBe(401);
    await request(`/api/api-keys/${member.id}`, "PATCH", { isActive: true });
    const owner = await signIn(member.key);
    expect(owner.state).toMatchObject({ authenticated: true, role: "owner" });
    expect((await call("/api/key-reports/group", "GET", undefined, owner.cookie)).status).toBe(403);
    for (const id of [lead.id, member.id]) await request(`/api/api-keys/${id}`, "DELETE");
  });

  it("saves a key's request pool, shows it on the key page and gates model requests with it", async () => {
    const pool = { requestsPerMinute: 1, maxWaitSeconds: 0 };
    const created = ApiKeyCreateResponseSchema.parse(await request("/api/api-keys/", "POST", { name: "contract pool", requestPool: pool }));
    expect(created.requestPool).toEqual(pool);
    const page = KeyPageResponseSchema.parse(await request(`/api/api-keys/${created.id}/page`));
    expect(page.key.requestPool).toEqual(pool);
    const model = () => fetch(`${base}/v1/responses`, {
      method: "POST", headers: { Authorization: `Bearer ${created.key}`, "Content-Type": "application/json" },
      body: JSON.stringify({ model: "gpt-6-sol", input: "hi" }), signal: AbortSignal.timeout(4_000),
    });
    // No account serves the installation: the first request fails after taking the only slot.
    const first = await model();
    expect(first.status).not.toBe(429);
    expect(first.headers.get("x-ratelimit-limit-requests")).toBe("1");
    expect(first.headers.get("x-ratelimit-remaining-requests")).toBe("0");
    const refused = await model();
    expect(refused.status).toBe(429);
    expect(refused.headers.get("retry-after")).toBe("60");
    expect(refused.headers.get("x-ratelimit-reset-requests")).toMatch(/^(\d+(\.\d+)?m?s|1m0s)$/);
    expect((await refused.json()).error).toMatchObject({ type: "requests", code: "rate_limit_exceeded" });
    const cleared = ApiKeySchema.parse(await request(`/api/api-keys/${created.id}`, "PATCH", { requestPool: null }));
    expect(cleared.requestPool).toBeNull();
    const unpooled = await model();
    expect(unpooled.status).not.toBe(429);
    expect(unpooled.headers.get("x-ratelimit-limit-requests")).toBeNull();
    await request(`/api/api-keys/${created.id}`, "DELETE");
  });

  it("lets a key holder fork their key and shows the fork under its parent", async () => {
    const team = AccountGroupSchema.parse(await request("/api/account-groups/", "POST", { name: "Contract fork group", accountIds: [], limits: [] }));
    const parent = ApiKeyCreateResponseSchema.parse(await request("/api/api-keys/", "POST", {
      name: "contract parent", groupId: team.id, allowedModels: ["gpt-6-sol", "gpt-6-luna"], requestPool: { requestsPerMinute: 2, maxWaitSeconds: 0 },
    }));
    const keyApi = (path: string, method = "GET", body?: unknown, secret = parent.key) => fetch(`${base}/v1/key/forks${path}`, {
      method, headers: { Authorization: `Bearer ${secret}`, "Content-Type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body), signal: AbortSignal.timeout(4_000),
    });
    const created = await keyApi("", "POST", { name: "contract fork", allowedModels: ["gpt-6-luna"] });
    expect(created.status).toBe(201);
    const fork = await created.json();
    expect(fork).toMatchObject({ object: "api_key.fork", createdBy: "owner", allowedModels: ["gpt-6-luna"] });
    expect(fork.key).toMatch(/^sk-clb-fork-/);
    const wider = await keyApi("", "POST", { name: "too wide", allowedModels: ["gpt-6-terra"] });
    expect(wider.status).toBe(422);
    expect((await wider.json()).error).toMatchObject({ code: "fork_exceeds_parent", param: "allowedModels" });
    expect((await keyApi("", "GET", undefined, fork.key)).status).toBe(403);
    // The fork takes a slot of its parent's pool and reports its share.
    const answer = await fetch(`${base}/v1/responses`, {
      method: "POST", headers: { Authorization: `Bearer ${fork.key}`, "Content-Type": "application/json" },
      body: JSON.stringify({ model: "gpt-6-luna", input: "hi" }), signal: AbortSignal.timeout(4_000),
    });
    expect(answer.status).not.toBe(429);
    expect(answer.headers.get("x-ratelimit-limit-requests")).toBe("2");
    expect(answer.headers.get("x-ratelimit-remaining-requests")).toBe("1");
    expect(answer.headers.get("x-ratelimit-fork-used-requests")).toBe("1");
    const page = KeyPageResponseSchema.parse(await request(`/api/api-keys/${parent.id}/page`));
    expect(page.key.forks.map((item) => item.id)).toEqual([fork.id]);
    // A fork belongs to its parent's group, never to the ungrouped keys.
    const summary = GroupsSummarySchema.parse(await request("/api/groups/summary"));
    expect(summary.groups.find((row) => row.id === team.id)?.topKeys7d.find((key) => key.id === fork.id))
      .toMatchObject({ parentId: parent.id, parentName: "contract parent" });
    expect(summary.groups.find((row) => row.id === null)?.topKeys7d.some((key) => key.id === fork.id)).toBe(false);
    const grouped = KeysPageSchema.parse(await request(`/api/keys?group=${team.id}`));
    expect(grouped.rows.find((row) => row.id === fork.id)).toMatchObject({ groupId: team.id, groupName: "Contract fork group", parentId: parent.id });
    const forkPage = KeyPageResponseSchema.parse(await request(`/api/api-keys/${fork.id}/page`));
    expect(forkPage.key.parent).toEqual({ id: parent.id, name: "contract parent" });
    const edited = ApiKeySchema.parse(await request(`/api/api-keys/${fork.id}`));
    expect(edited.fork).toMatchObject({ parentId: parent.id, parentName: "contract parent", createdBy: "owner" });
    expect((await keyApi(`/${fork.id}`, "DELETE")).status).toBe(204);
    expect(((await (await keyApi("")).json()).data as unknown[]).length).toBe(0);
    await request(`/api/api-keys/${parent.id}`, "DELETE");
  });

  it("serves the keys list, its matching ids and bulk key actions to an administrator", async () => {
    for (const route of ["/api/keys", "/api/keys/ids"]) {
      const anonymous = await fetch(base + route, { signal: AbortSignal.timeout(4_000) });
      expect(anonymous.status, route).toBe(401);
      const signedIn = await fetch(base + route, { headers: { Cookie: cookie, "Accept-Encoding": "gzip" }, signal: AbortSignal.timeout(4_000) });
      expect(signedIn.status, route).toBe(200);
      expect(signedIn.headers.get("server-timing"), route).toMatch(/^app;dur=\d+(\.\d)?$/);
    }
    const anonymousBulk = await fetch(base + "/api/keys/bulk", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ ids: ["x"], action: "disable" }),
      signal: AbortSignal.timeout(4_000),
    });
    expect(anonymousBulk.status).toBe(401);
    const limits = [{ limitType: "cost_usd", limitWindow: "daily", maxValue: 3_000_000 }];
    const group = AccountGroupSchema.parse(await request("/api/account-groups/", "POST", { name: "Contract bulk group", accountIds: [], limits }));
    const keys = [];
    for (const name of ["contract bulk a", "contract bulk b"]) {
      keys.push(ApiKeyCreateResponseSchema.parse(await request("/api/api-keys/", "POST", { name })));
    }
    const ids = keys.map((key) => key.id);
    const moved = KeyBulkResponseSchema.parse(await request("/api/keys/bulk", "POST", { ids: [...ids, "key_missing"], action: "move_group", groupId: group.id }));
    expect(moved.results).toEqual([{ id: ids[0], ok: true }, { id: ids[1], ok: true }, { id: "key_missing", ok: false, code: "not_found" }]);
    const page = KeysPageSchema.parse(await request(`/api/keys?group=${group.id}&sort=spend_30d&timezone=Europe/Prague`));
    expect(page).toMatchObject({ total: 2, offset: 0, limit: 50, timezone: "Europe/Prague" });
    expect(page.rows.map((row) => row.id).sort()).toEqual([...ids].sort());
    expect(page.rows[0]).toMatchObject({ groupId: group.id, groupName: "Contract bulk group", status: "active",
      limitsSummary: [{ type: "cost_usd", window: "daily", modelFilter: null, maxValue: 3_000_000 }] });
    const refused = KeyBulkResponseSchema.parse(await request("/api/keys/bulk", "POST", { ids: [ids[0]], action: "set_limits", limits: [] }));
    expect(refused.results).toEqual([{ id: ids[0], ok: false, code: "key_in_group" }]);
    KeyBulkResponseSchema.parse(await request("/api/keys/bulk", "POST", { ids, action: "disable" }));
    const matching = KeyIdsSchema.parse(await request(`/api/keys/ids?status=disabled&q=contract%20bulk`));
    expect(matching.total).toBe(2);
    expect(matching.ids.sort()).toEqual([...ids].sort());
    const invalid = await fetch(`${base}/api/keys?limit=500`, { headers: { Cookie: cookie }, signal: AbortSignal.timeout(4_000) });
    expect(invalid.status).toBe(400);
    expect(((await invalid.json()) as { error: { code: string } }).error.code).toBe("invalid_key_filters");
    KeyBulkResponseSchema.parse(await request("/api/keys/bulk", "POST", { ids, action: "move_group", groupId: null }));
    for (const id of ids) await request(`/api/api-keys/${id}`, "DELETE");
    await request(`/api/account-groups/${group.id}`, "DELETE");
  });

  it("saves real UI setting patches without materializing unrelated defaults", async () => {
    const before = DashboardSettingsSchema.parse(await request("/api/settings"));
    const payload = buildSettingsUpdateRequest(before, { prohibitFastMode: !before.prohibitFastMode });
    expect(Object.keys(payload).sort()).toEqual(["expectedVersion", "prohibitFastMode"]);
    const after = DashboardSettingsSchema.parse(await request("/api/settings", "PUT", payload));
    expect(after.prohibitFastMode).toBe(!before.prohibitFastMode);
    expect(after.limitWarmupModel).toBe(before.limitWarmupModel);
    expect(after.routingStrategy).toBe(before.routingStrategy);
    await request("/api/settings", "PUT", buildSettingsUpdateRequest(after, { prohibitFastMode: before.prohibitFastMode }));
  });

  it("preserves group-limit replacement and detachment through actual CRUD responses", async () => {
    const limits = [{ limitType: "total_tokens", limitWindow: "weekly", maxValue: 10000 }];
    const group = AccountGroupSchema.parse(await request("/api/account-groups/", "POST", { name: "Synthetic group", accountIds: [], limits }));
    const key = ApiKeyCreateResponseSchema.parse(await request("/api/api-keys/", "POST", { name: "Synthetic key", groupId: group.id }));
    expect(key.limits[0].maxValue).toBe(10000);
    limits[0].maxValue = 20000;
    AccountGroupSchema.parse(await request(`/api/account-groups/${group.id}`, "PUT", { name: group.name, accountIds: [], limits }));
    const keys = ApiKeyListSchema.parse(await request("/api/api-keys/"));
    expect(keys.find((item) => item.id === key.id)?.limits[0].maxValue).toBe(20000);
    const priorReset = keys.find((item) => item.id === key.id)!.limits[0].resetAt;
    await request(`/api/account-groups/${group.id}/reset-usage`, "POST");
    const resetKeys = ApiKeyListSchema.parse(await request("/api/api-keys/"));
    const resetKey = resetKeys.find((item) => item.id === key.id)!;
    expect(resetKey.limits[0]).toMatchObject({ currentValue: 0, maxValue: 20000 });
    expect(Date.parse(resetKey.limits[0].resetAt)).toBeGreaterThan(Date.parse(priorReset));
    const detached = ApiKeySchema.parse(await request(`/api/api-keys/${key.id}`, "PATCH", { groupId: null, usageSections: "" }));
    expect(detached.limits[0].maxValue).toBe(20000);
    expect(detached.usageSections).toBe("");
    await request(`/api/api-keys/${key.id}`, "DELETE");
    await request(`/api/account-groups/${group.id}`, "DELETE");
  });

  it("issues image-only access and keeps group inheritance separate from key settings", async () => {
    const config = { name: "Image access", accountIds: [], limits: [], imagesOnly: true };
    const group = AccountGroupSchema.parse(await request("/api/account-groups/", "POST", config));
    expect(group.imagesOnly).toBe(true);
    const key = ApiKeyCreateResponseSchema.parse(await request("/api/api-keys/", "POST", { name: "Artist", groupId: group.id }));
    expect(key).toMatchObject({ imagesOnly: false, effectiveImagesOnly: true });

    const images = ImageSummarySchema.parse(await request(`/api/images/summary?days=30&groupId=${group.id}`));
    expect(images.keys).toMatchObject([{ id: key.id, effectiveImagesOnly: true, usage: { edits: 0, generations: 0 } }]);
    expect(images.groups.find((row) => row.id === group.id)).toMatchObject({ imagesOnly: true, keyCount: 1 });
    const groups = GroupsSummarySchema.parse(await request("/api/groups/summary"));
    expect(groups.groups.find((row) => row.id === group.id)?.imagesOnly).toBe(true);
    const keys = KeysPageSchema.parse(await request(`/api/keys?group=${group.id}`));
    expect(keys.rows).toMatchObject([{ id: key.id, effectiveImagesOnly: true }]);
    const headers = { Authorization: `Bearer ${key.key}`, "Content-Type": "application/json" };
    const denied = await fetch(base + "/v1/responses", {
      method: "POST", headers, body: JSON.stringify({ model: "gpt-image-2", input: "hello" }), signal: AbortSignal.timeout(4_000),
    });
    expect(denied.status).toBe(403);
    expect(await denied.json()).toMatchObject({ error: { code: "images_only" } });
    await request(`/api/api-keys/${key.id}`, "PATCH", { imagesOnly: true });
    await request(`/api/account-groups/${group.id}`, "PUT", { ...config, imagesOnly: false });
    const own = ApiKeySchema.parse(await request(`/api/api-keys/${key.id}`));
    expect(own).toMatchObject({ imagesOnly: true, effectiveImagesOnly: true });
    const detached = ApiKeySchema.parse(await request(`/api/api-keys/${key.id}`, "PATCH", { groupId: null }));
    expect(detached).toMatchObject({ groupId: null, imagesOnly: true, effectiveImagesOnly: true });
    await request(`/api/api-keys/${key.id}`, "DELETE");
    await request(`/api/account-groups/${group.id}`, "DELETE");
  });

  it("serves the groups summary to an administrator with templates, members and keys (R40)", async () => {
    const anonymous = await fetch(base + "/api/groups/summary", { signal: AbortSignal.timeout(4_000) });
    expect(anonymous.status).toBe(401);
    const unknownZone = await fetch(`${base}/api/groups/summary?timezone=Mars/Olympus`, { headers: { Cookie: cookie }, signal: AbortSignal.timeout(4_000) });
    expect(unknownZone.status).toBe(400);
    const limits = [{ limitType: "cost_usd", limitWindow: "weekly", maxValue: 50_000_000 }];
    const group = AccountGroupSchema.parse(await request("/api/account-groups/", "POST", { name: "Summary group", accountIds: [], limits }));
    const key = ApiKeyCreateResponseSchema.parse(await request("/api/api-keys/", "POST", { name: "Summary key", groupId: group.id }));
    const signedIn = await fetch(`${base}/api/groups/summary?timezone=Europe/Prague`, { headers: { Cookie: cookie }, signal: AbortSignal.timeout(4_000) });
    expect(signedIn.status).toBe(200);
    expect(signedIn.headers.get("server-timing")).toMatch(/^app;dur=\d+(\.\d)?$/);
    const summary = GroupsSummarySchema.parse(await signedIn.json());
    expect(summary.timezone).toBe("Europe/Prague");
    const row = summary.groups.find((item) => item.id === group.id);
    expect(row).toMatchObject({ name: "Summary group", accountIds: [], keys: { active: 1, total: 1 }, spend30dUsd: 0,
      limits: [{ limitType: "cost_usd", limitWindow: "weekly", modelFilter: null, maxValue: 50_000_000 }] });
    expect(row?.topKeys7d.map((item) => item.id)).toEqual([key.id]);
    expect(summary.groups.some((item) => item.id === null)).toBe(true);
    expect(summary.pool).toMatchObject({ id: null, topKeys7d: [], limits: [], accountIds: [] });
    const overview = OverviewResponseSchema.parse(await request("/api/overview?timezone=Europe/Prague"));
    expect(summary.groups.map((item) => item.id)).toEqual(overview.groups.map((item) => item.id));
    // A group that a key references cannot be deleted.
    const refused = await fetch(`${base}/api/account-groups/${group.id}`, { method: "DELETE", headers: { Cookie: cookie }, signal: AbortSignal.timeout(4_000) });
    expect(refused.status).toBe(409);
    await request(`/api/api-keys/${key.id}`, "PATCH", { groupId: null });
    await request(`/api/api-keys/${key.id}`, "DELETE");
    await request(`/api/account-groups/${group.id}`, "DELETE");
  });

  it("round-trips weekly pace and account capacity through real UI patches", async () => {
    const before = DashboardSettingsSchema.parse(await request("/api/settings"));
    const after = DashboardSettingsSchema.parse(await request("/api/settings", "PUT", buildSettingsUpdateRequest(before, {
      weeklyPaceWorkingDays: "0,2,4", weeklyPaceSmoothingMinutes: 120,
      proxyAccountResponseCreateLimit: 2, proxyAccountStreamLimit: 0,
    })));
    expect(after).toMatchObject({
      weeklyPaceWorkingDays: "0,2,4", weeklyPaceSmoothingMinutes: 120,
      proxyAccountResponseCreateLimit: 2, proxyAccountResponseCreateLimitOverride: 2,
      proxyAccountStreamLimit: 0, proxyAccountStreamLimitOverride: 0,
    });
    const restored = DashboardSettingsSchema.parse(await request("/api/settings", "PUT", buildSettingsUpdateRequest(after, {
      weeklyPaceWorkingDays: before.weeklyPaceWorkingDays, weeklyPaceSmoothingMinutes: before.weeklyPaceSmoothingMinutes,
      proxyAccountResponseCreateLimit: null, proxyAccountStreamLimit: null,
    })));
    expect(restored.proxyAccountResponseCreateLimit).toBe(restored.proxyAccountResponseCreateLimitEnvironmentValue);
    expect(restored.proxyAccountStreamLimit).toBe(restored.proxyAccountStreamLimitEnvironmentValue);
  });

  it("round-trips external model sources without contacting them", async () => {
    const source = ModelSourceSchema.parse(await request("/api/model-sources", "POST", {
      name: "Synthetic external source", baseUrl: "http://127.0.0.1:1/v1", models: [{ model: "synthetic-model", inputPer1M: 1, outputPer1M: 2 }],
    }));
    const page = ModelSourcesResponseSchema.parse(await request("/api/model-sources"));
    expect(page.sources[0].id).toBe(source.id);
    await request(`/api/model-sources/${source.id}`, "DELETE");
  });

  it("routes Z.AI native Responses JSON and SSE and accounts both requests", async () => {
    const observed: { path: string; body: Record<string, unknown> }[] = [];
    const upstream = createServer(async (req, res) => {
      let wire = "";
      for await (const chunk of req) wire += chunk.toString();
      const body = JSON.parse(wire) as Record<string, unknown>;
      observed.push({ path: req.url ?? "", body });
      const response = {
        id: `resp_zai_${observed.length}`, object: "response", status: "completed", model: "synthetic-zai-model",
        output: [{ type: "function_call", id: "fc_native", call_id: "call_native", name: "lookup", arguments: "{}", status: "completed" }],
        usage: { input_tokens: 10, output_tokens: 5, total_tokens: 15, input_tokens_details: { cached_tokens: 4 } },
      };
      if (body.stream) {
        res.setHeader("Content-Type", "text/event-stream");
        res.end(`data: ${JSON.stringify({ type: "response.completed", response })}\n\ndata: [DONE]\n\n`);
      } else {
        res.setHeader("Content-Type", "application/json");
        res.end(JSON.stringify(response));
      }
    });
    await new Promise<void>((resolve) => upstream.listen(0, "127.0.0.1", resolve));
    try {
      const address = upstream.address();
      if (!address || typeof address === "string") throw new Error("No offline Z.AI address");
      const source = ModelSourceSchema.parse(await request("/api/model-sources", "POST", {
        kind: "zai", name: "Offline native Z.AI", baseUrl: `http://127.0.0.1:${address.port}/api/v1`,
        apiKey: "synthetic-zai-key", supportsChatCompletions: false, supportsResponses: true,
        models: [{ model: "synthetic-zai-model", supportsTools: true, supportsStreaming: true,
          rawMetadataJson: JSON.stringify({ supports_reasoning: true, supported_reasoning_levels: ["high"] }),
          inputPer1M: 1, outputPer1M: 2 }],
      }));
      expect(source).toMatchObject({ kind: "zai", supportsChatCompletions: false, supportsResponses: true });
      const key = ApiKeyCreateResponseSchema.parse(await request("/api/api-keys/", "POST", {
        name: "Offline Z.AI key", assignedSourceIds: [source.id], weeklyTokenLimit: 100000,
      }));
      const tools = [{ type: "function", name: "lookup", parameters: { type: "object", properties: {} } }];
      for (const stream of [false, true]) {
        const response = await fetch(`${base}/v1/responses`, {
          method: "POST", headers: { "Content-Type": "application/json", Authorization: `Bearer ${key.key}` },
          body: JSON.stringify({ model: "synthetic-zai-model", input: "Synthetic prompt", tools, reasoning: { effort: "high" }, stream }),
          signal: AbortSignal.timeout(4000),
        });
        expect(response.status).toBe(200);
        const result = await response.text();
        expect(result).toContain('"call_id":"call_native"');
        if (stream) expect(result).toContain('"type":"response.completed"');
      }
      expect(observed).toHaveLength(2);
      for (const entry of observed) {
        expect(entry.path).toBe("/api/v1/responses");
        expect(entry.body).toMatchObject({ tools, reasoning: { effort: "high" } });
        for (const field of ["messages", "thinking", "reasoning_effort", "stream_options"]) {
          expect(entry.body).not.toHaveProperty(field);
        }
      }
      const summary = ApiKeyListSchema.parse(await request("/api/api-keys/")).find((item) => item.id === key.id)?.usageSummary;
      expect(summary).toMatchObject({ requestCount: 2, totalTokens: 30 });
      expect(summary?.totalCostUsd).toBeCloseTo(0.00004, 8);
      const otherKey = ApiKeyCreateResponseSchema.parse(await request("/api/api-keys/", "POST", {
        name: "Other offline key", assignedSourceIds: [source.id],
      }));
      for (const [credential, expectedRequests] of [[key.key, 2], [otherKey.key, 0]] as const) {
        const response = await fetch(`${base}/v1/usage/reports/`, {
          headers: { Authorization: `Bearer ${credential}` }, signal: AbortSignal.timeout(4000),
        });
        expect(response.status).toBe(200);
        expect(response.headers.get("cache-control")).toBe("no-store");
        const body = await response.json();
        expect(KeyReportsSchema.parse(body).summary.totalRequests).toBe(expectedRequests);
        expect(body).not.toHaveProperty("byAccount");
      }
      expect((await fetch(`${base}/v1/usage/reports?api_key_id=${otherKey.id}`, {
        headers: { Authorization: `Bearer ${key.key}` }, signal: AbortSignal.timeout(4000),
      })).status).toBe(400);
      expect((await fetch(`${base}/v1/usage/reports`, { signal: AbortSignal.timeout(4000) })).status).toBe(401);
      await request(`/api/api-keys/${otherKey.id}`, "DELETE");
      await request(`/api/api-keys/${key.id}`, "DELETE");
      await request(`/api/model-sources/${source.id}`, "DELETE");
    } finally {
      await new Promise<void>((resolve, reject) => upstream.close((err) => err ? reject(err) : resolve()));
    }
  });

  it("round-trips cache TTL and split pressure thresholds through real UI patches", async () => {
    const before = DashboardSettingsSchema.parse(await request("/api/settings"));
    const after = DashboardSettingsSchema.parse(await request("/api/settings", "PUT", buildSettingsUpdateRequest(before, {
      stickyThreadsEnabled: false, openaiCacheAffinityMaxAgeSeconds: 90,
      stickyReallocationPrimaryBudgetThresholdPct: 80, stickyReallocationSecondaryBudgetThresholdPct: 95,
    })));
    expect(after).toMatchObject({
      stickyThreadsEnabled: false, openaiCacheAffinityMaxAgeSeconds: 90,
      stickyReallocationPrimaryBudgetThresholdPct: 80, stickyReallocationSecondaryBudgetThresholdPct: 95,
      stickyReallocationBudgetThresholdPct: 80,
    });
    await request("/api/settings", "PUT", buildSettingsUpdateRequest(after, {
      stickyThreadsEnabled: before.stickyThreadsEnabled, openaiCacheAffinityMaxAgeSeconds: before.openaiCacheAffinityMaxAgeSeconds,
      stickyReallocationPrimaryBudgetThresholdPct: before.stickyReallocationPrimaryBudgetThresholdPct,
      stickyReallocationSecondaryBudgetThresholdPct: before.stickyReallocationSecondaryBudgetThresholdPct,
    }));
  });

  it("persists custom model prices across restart and restores bundled prices", async () => {
    const price = { standard: { inputMicrodollarsPerMillion: 3000000, cachedMicrodollarsPerMillion: 200000, outputMicrodollarsPerMillion: 7000000 } };
    const saved = ModelPriceSaveSchema.parse(await request("/api/model-prices/synthetic-new-model", "PUT", { price }));
    expect(saved.price).toEqual(price);
    expect(saved.reprice).toMatchObject({ applied: true, recomputedRequests: 0, costDeltaMicrodollars: 0 });
    await stopRuntime();
    cookie = "";
    await startRuntime();
    AuthSessionSchema.parse(await request("/api/dashboard-auth/password/login", "POST", { password: "synthetic-test-password" }));
    const prices = ModelPricesSchema.parse(await request("/api/model-prices")).prices;
    expect(prices.find((item) => item.model === saved.model)?.price).toEqual(price);
    const builtin = prices.find((item) => item.source === "builtin")!;
    ModelPriceSaveSchema.parse(await request(`/api/model-prices/${encodeURIComponent(builtin.model)}`, "PUT", { price }));
    expect(ModelPriceDeleteSchema.parse(await request(`/api/model-prices/${encodeURIComponent(builtin.model)}`, "DELETE")).reprice.applied).toBe(true);
    const restored = ModelPricesSchema.parse(await request("/api/model-prices")).prices.find((item) => item.model === builtin.model);
    expect(restored).toEqual(builtin);
    expect(ModelPriceDeleteSchema.parse(await request("/api/model-prices/synthetic-new-model", "DELETE")).reprice.applied).toBe(false);
  });

  it("accounts translated Responses and archives only the failing attempt", async () => {
    let fail = false;
    let calls = 0;
    const upstream = createServer((req, res) => {
      req.resume();
      calls++;
      res.setHeader("Content-Type", "application/json");
      if (fail) {
        res.writeHead(503);
        res.end(JSON.stringify({ error: { code: "synthetic_failure", message: "synthetic failure" } }));
      } else {
        res.end(JSON.stringify({ choices: [{ index: 0, message: { role: "assistant", content: "synthetic answer" } }], usage: { prompt_tokens: 12, completion_tokens: 8, total_tokens: 20 } }));
      }
    });
    await new Promise<void>((resolve) => upstream.listen(0, "127.0.0.1", resolve));
    try {
      const address = upstream.address();
      if (!address || typeof address === "string") throw new Error("No offline upstream address");
      const source = ModelSourceSchema.parse(await request("/api/model-sources", "POST", {
        name: "Offline provider", baseUrl: `http://127.0.0.1:${address.port}/v1`, apiKey: "synthetic-provider-secret", models: [{ model: "synthetic-model", inputPer1M: 1, outputPer1M: 2 }],
      }));
      const key = ApiKeyCreateResponseSchema.parse(await request("/api/api-keys/", "POST", { name: "Metered offline key", assignedSourceIds: [source.id], weeklyTokenLimit: 100000 }));
      await request("/api/settings", "PUT", { apiKeyAuthEnabled: true });
      const respond = () => fetch(`${base}/v1/responses`, { method: "POST", headers: { "Content-Type": "application/json", Authorization: `Bearer ${key.key}` }, body: JSON.stringify({ model: "synthetic-model", input: "synthetic prompt", stream: false }), signal: AbortSignal.timeout(4000) });
      const success = await respond();
      expect(success.status).toBe(200);
      await success.json();
      const affinities = StickySessionsListResponseSchema.parse(await request("/api/sticky-sessions?sortBy=updated_at&sortDir=desc&limit=10&offset=0"));
      expect(affinities.total).toBe(1);
      expect(affinities.entries[0].kind).toBe("prompt_cache");
      expect(affinities.entries[0].key).not.toContain("synthetic prompt");
      expect(ConversationArchiveFileSchema.array().parse(await request("/api/conversation-archive/files"))).toHaveLength(0);
      fail = true;
      const failed = await respond();
      expect(failed.status).toBe(503);
      await failed.json();
      const days = ConversationArchiveFileSchema.array().parse(await request("/api/conversation-archive/files"));
      expect(days).toHaveLength(1);
      const archives = ConversationArchiveRecordsResponseSchema.parse(await request(`/api/conversation-archive/records?file=${days[0].name}`));
      expect(archives.total).toBe(1);
      expect(JSON.stringify(archives.records)).not.toContain("synthetic-provider-secret");
      const keys = ApiKeyListSchema.parse(await request("/api/api-keys/"));
      const summary = keys.find((item) => item.id === key.id)?.usageSummary;
      expect(summary?.requestCount).toBe(1);
      expect(summary?.totalTokens).toBe(20);
      expect(summary?.totalCostUsd).toBeCloseTo(0.000028, 8);
      const globalPrice = ModelPriceSaveSchema.parse(await request("/api/model-prices/synthetic-model", "PUT", {
        price: { standard: { inputMicrodollarsPerMillion: 900000000, cachedMicrodollarsPerMillion: 100000000, outputMicrodollarsPerMillion: 900000000 } },
      }));
      expect(globalPrice.reprice).toMatchObject({ recomputedRequests: 0, costDeltaMicrodollars: 0 });
      const afterReprice = ApiKeyListSchema.parse(await request("/api/api-keys/")).find((item) => item.id === key.id)?.usageSummary;
      expect(afterReprice).toEqual(summary);
      ModelPriceDeleteSchema.parse(await request("/api/model-prices/synthetic-model", "DELETE"));
      expect(calls).toBe(2);
      const usage = await fetch(`${base}/v1/usage`, { headers: { Authorization: `Bearer ${key.key}` }, signal: AbortSignal.timeout(4000) });
      expect(usage.status).toBe(200);
      expect(await usage.json()).toMatchObject({ request_count: 1, total_tokens: 20 });
      expect((await fetch(`${base}/v1/usage`, { signal: AbortSignal.timeout(4000) })).status).toBe(401);
      const codexUsage = await fetch(`${base}/api/codex/usage`, { headers: { Authorization: `Bearer ${key.key}` }, signal: AbortSignal.timeout(4000) });
      expect(codexUsage.status).toBe(200);
      expect(codexUsage.headers.get("cache-control")).toBe("no-store");
      await codexUsage.json();
      DashboardOverviewSchema.parse(await request("/api/dashboard/overview"));
      RequestLogsResponseSchema.parse(await request("/api/request-logs"));
      ReportsResponseSchema.parse(await request("/api/reports"));
      const cleared = StickySessionsDeleteResponseSchema.parse(await request("/api/sticky-sessions/delete", "POST", {
        sessions: affinities.entries.map(({ key, kind }) => ({ key, kind })),
      }));
      expect(cleared.deletedCount).toBe(1);
      expect(StickySessionsListResponseSchema.parse(await request("/api/sticky-sessions")).total).toBe(0);
      await request(`/api/api-keys/${key.id}`, "DELETE");
      await request(`/api/model-sources/${source.id}`, "DELETE");
    } finally {
      await new Promise<void>((resolve, reject) => upstream.close((err) => err ? reject(err) : resolve()));
    }
  });

  it("streams large startup events through the real runtime and settles actual usage", async () => {
    const events = ["response.created", "response.in_progress"].map((type) => ({ type,
      response: { id: "resp_large_prelude", status: "in_progress", instructions: "a".repeat(98304) },
    }));
    const completed = { type: "response.completed", response: { id: "resp_large_prelude", status: "completed", output: [],
      usage: { input_tokens: 10, output_tokens: 2, total_tokens: 12 },
    } };
    let calls = 0;
    const upstream = createServer((req, res) => {
      req.resume();
      calls++;
      res.setHeader("Content-Type", "text/event-stream");
      res.end([...events, completed].map((event) => `data: ${JSON.stringify(event)}\n\n`).join(""));
    });
    await new Promise<void>((resolve) => upstream.listen(0, "127.0.0.1", resolve));
    try {
      const address = upstream.address();
      if (!address || typeof address === "string") throw new Error("No offline upstream address");
      const source = ModelSourceSchema.parse(await request("/api/model-sources", "POST", {
        name: "Offline large prelude", baseUrl: `http://127.0.0.1:${address.port}/v1`,
        apiKey: "synthetic-provider-secret", supportsResponses: true, supportsChatCompletions: false,
        models: [{ model: "synthetic-large-prelude", supportsStreaming: true, inputPer1M: 1, outputPer1M: 2 }],
      }));
      const key = ApiKeyCreateResponseSchema.parse(await request("/api/api-keys/", "POST", { name: "Large prelude key", assignedSourceIds: [source.id], weeklyTokenLimit: 10000 }));
      const result = await fetch(`${base}/backend-api/codex/responses`, { method: "POST", headers: { "Content-Type": "application/json", Authorization: `Bearer ${key.key}` },
        body: JSON.stringify({ model: "synthetic-large-prelude", input: "synthetic prompt", stream: true }), signal: AbortSignal.timeout(4000) });
      expect(result.status).toBe(200);
      const stream = await result.text();
      for (const event of [...events, completed]) expect(stream).toContain(JSON.stringify(event));
      expect(calls).toBe(1);
      const pending = RequestLogsResponseSchema.parse(await request(`/api/request-logs?apiKeyId=${key.id}&status=reconciliation_required`));
      expect(pending.total).toBe(0);
      const keys = ApiKeyListSchema.parse(await request("/api/api-keys/"));
      expect(keys.find((item) => item.id === key.id)?.usageSummary?.totalTokens).toBe(12);
      await request(`/api/api-keys/${key.id}`, "DELETE");
      await request(`/api/model-sources/${source.id}`, "DELETE");
    } finally {
      await new Promise<void>((resolve, reject) => upstream.close((err) => err ? reject(err) : resolve()));
    }
  });

  it("returns pending accounting as nullable request logs without fabricating totals", async () => {
    let calls = 0;
    const upstream = createServer((req, res) => {
      req.resume();
      calls++;
      res.setHeader("Content-Type", "application/json");
      res.end(JSON.stringify({ id: "synthetic-unknown", object: "chat.completion", choices: [{ index: 0, message: { role: "assistant", content: "answer without usage" }, finish_reason: "stop" }] }));
    });
    await new Promise<void>((resolve) => upstream.listen(0, "127.0.0.1", resolve));
    try {
      const address = upstream.address();
      if (!address || typeof address === "string") throw new Error("No offline upstream address");
      const source = ModelSourceSchema.parse(await request("/api/model-sources", "POST", {
        name: "Pending accounting provider", baseUrl: `http://127.0.0.1:${address.port}/v1`, apiKey: "synthetic-only-key",
        models: [{ model: "pending-model", inputPer1M: 1, outputPer1M: 2 }],
      }));
      const key = ApiKeyCreateResponseSchema.parse(await request("/api/api-keys/", "POST", { name: "Pending accounting key", assignedSourceIds: [source.id], weeklyTokenLimit: 1 }));
      const response = await fetch(`${base}/v1/chat/completions`, {
        method: "POST", headers: { "Content-Type": "application/json", Authorization: `Bearer ${key.key}` },
        body: JSON.stringify({ model: "pending-model", messages: [{ role: "user", content: "synthetic prompt" }] }), signal: AbortSignal.timeout(4000),
      });
      expect(response.status).toBe(502);
      await response.json();
      const page = RequestLogsResponseSchema.parse(await request(`/api/request-logs?status=reconciliation_required&apiKeyId=${key.id}`));
      expect(page.total).toBe(1);
      expect(page.requests[0]).toMatchObject({ requestKind: "unknown", status: "reconciliation_required", model: "pending-model", apiKeyId: key.id, accountId: source.id, costUsd: null, inputTokens: null, outputTokens: null, cachedInputTokens: null, tokens: null, latencyMs: null });
      const summary = ApiKeyListSchema.parse(await request("/api/api-keys/")).find((item) => item.id === key.id)?.usageSummary;
      expect(summary?.requestCount ?? 0).toBe(0);
      expect(calls).toBe(1);
      expect((await fetch(`${base}/api/request-logs`, { signal: AbortSignal.timeout(4000) })).status).toBe(401);
    } finally {
      await new Promise<void>((resolve, reject) => upstream.close((err) => err ? reject(err) : resolve()));
    }
  });
});
