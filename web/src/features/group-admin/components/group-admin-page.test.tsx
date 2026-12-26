import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import App from "@/App";
import { useAuthStore } from "@/features/auth/hooks/use-auth";
import { useDateDisplayFormatStore } from "@/hooks/use-date-format";
import { createApiKey } from "@/test/mocks/factories";
import {
  createGroupAdminAccounts,
  createGroupAdminKey,
  createGroupAdminSummary,
  createGroupKeyPage,
  createUsageMeasures,
  GROUP_WEEKLY_COST,
} from "@/test/mocks/group-admin-factories";
import { createOwnerKeyPage } from "@/test/mocks/key-page-factories";
import { renderWithProviders } from "@/test/utils";
import { formatDateTimeInline } from "@/utils/formatters";

function response(data: unknown, status = 200) {
  return new Response(data === undefined ? null : JSON.stringify(data), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function refusal(status: number, code: string) {
  return response({ error: { code, message: `Refused: ${code}` } }, status);
}

const initialAuthState = useAuthStore.getState();
const GROUP_SESSION = { authenticated: true, role: "group_admin", group: { id: "grp_a", name: "Team A" } };

function groupKeys() {
  return [
    createGroupAdminKey("key_admin", "Alice", { groupAdmin: true, isCurrent: true, editable: false }),
    createGroupAdminKey("key_bob", "Bob", {
      measures: createUsageMeasures({ requests: 1_234, errors: 3, costUsd: 4.5 }),
      maxLimitPercent: 72,
    }),
    createGroupAdminKey("key_fork", "Bob fork", { parentId: "key_bob", editable: false }),
  ];
}

function keyPageOf(keyId: string) {
  const key = groupKeys().find((entry) => entry.id === keyId);
  return createGroupKeyPage(
    createApiKey({ id: keyId, name: key?.name ?? keyId, groupId: "grp_a", groupAdmin: key?.groupAdmin ?? false }),
    { groupName: "Team A" },
  );
}

type Call = { method: string; path: string; body: unknown; authorization: string | null };

/**
 * The group administrator's portal against a fetch stub: the dashboard
 * session is signed out, the report session is a group administrator of
 * "Team A" unless a route says otherwise, and every request is recorded.
 */
function mockGroupPortal(routes: {
  session?: (method: string) => unknown;
  summary?: () => Response;
  accounts?: () => Response;
  keyPage?: (keyId: string) => Response;
  write?: (method: string, path: string, body: unknown) => Response;
} = {}) {
  const calls: Call[] = [];
  vi.spyOn(globalThis, "fetch").mockImplementation(async (url, options) => {
    const path = String(url);
    const method = options?.method ?? "GET";
    const body = typeof options?.body === "string" ? JSON.parse(options.body) : undefined;
    calls.push({ method, path, body, authorization: new Headers(options?.headers).get("Authorization") });
    if (path === "/api/dashboard-auth/session") {
      return response({ authenticated: false, passwordRequired: true, totpRequiredOnLogin: false, totpConfigured: false });
    }
    if (!path.startsWith("/api/key-reports/")) throw new Error(`Unexpected request outside the report routes: ${method} ${path}`);
    if (path === "/api/key-reports/session") {
      if (method === "DELETE") return response({ authenticated: false });
      return response(routes.session?.(method) ?? GROUP_SESSION);
    }
    if (path.startsWith("/api/key-reports/group?")) return routes.summary?.() ?? response(createGroupAdminSummary(groupKeys()));
    if (path === "/api/key-reports/group/accounts") return routes.accounts?.() ?? response(createGroupAdminAccounts());
    const page = /^\/api\/key-reports\/group\/keys\/([^/?]+)\/page\?/.exec(path);
    if (page) {
      const keyId = decodeURIComponent(page[1]);
      return routes.keyPage?.(keyId) ?? response(keyPageOf(keyId));
    }
    if (path.startsWith("/api/key-reports/group/keys")) return routes.write?.(method, path, body) ?? refusal(500, "server_error");
    if (path.startsWith("/api/key-reports/page?")) return response(createOwnerKeyPage(createApiKey({ id: "key_admin", name: "Alice's own page" })));
    throw new Error(`Unexpected report request ${method} ${path}`);
  });
  return calls;
}

/** Only the public dashboard session read may leave /api/key-reports/ (R15). */
function expectOnlyReportRoutes(calls: Call[]) {
  const outside = calls.map((call) => call.path).filter((path) => path !== "/api/dashboard-auth/session" && !path.startsWith("/api/key-reports/"));
  expect(outside).toEqual([]);
}

function openPage() {
  window.history.pushState({}, "", "/");
  return renderWithProviders(<App />);
}

async function openDashboard() {
  const user = userEvent.setup();
  openPage();
  expect(await screen.findByRole("heading", { name: "Team A" })).toBeInTheDocument();
  await screen.findAllByTestId("group-key-row");
  return user;
}

function row(name: string) {
  const match = screen.getAllByTestId("group-key-row").find((entry) => within(entry).queryByRole("button", { name }));
  if (!match) throw new Error(`No key row ${name}`);
  return match;
}

beforeEach(() => useAuthStore.setState(initialAuthState, true));

afterEach(() => {
  vi.restoreAllMocks();
  window.history.pushState({}, "", "/");
});

describe("key sign-in routes by the session's role (R15)", () => {
  it("restores a group administrator's session into the group dashboard without the administrator navigation", async () => {
    const calls = mockGroupPortal();
    openPage();
    expect(await screen.findByRole("heading", { name: "Team A" })).toBeInTheDocument();
    expect(screen.getByText("Group administration")).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Keys" })).toHaveAttribute("aria-selected", "true");
    expect(screen.queryByRole("navigation")).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Accounts" })).not.toBeInTheDocument();
    await screen.findAllByTestId("group-key-row");
    expectOnlyReportRoutes(calls);
  });

  it("opens the key's own page for an owner session", async () => {
    const calls = mockGroupPortal({ session: () => ({ authenticated: true, role: "owner" }) });
    openPage();
    expect(await screen.findByRole("heading", { name: "Alice's own page" })).toBeInTheDocument();
    expect(screen.queryByText("Group administration")).not.toBeInTheDocument();
    expect(screen.queryByRole("tablist")).not.toBeInTheDocument();
    expect(calls.some((call) => call.path.startsWith("/api/key-reports/group"))).toBe(false);
  });

  it("resolves the role after signing in with a group administrator's key, sending the key once", async () => {
    let signedIn = false;
    const calls = mockGroupPortal({
      session: (method) => {
        if (method === "POST") {
          signedIn = true;
          return { authenticated: true };
        }
        return signedIn ? GROUP_SESSION : { authenticated: false };
      },
    });
    openPage();
    const user = userEvent.setup();
    await user.click(await screen.findByRole("radio", { name: "API key reports" }));
    await user.type(await screen.findByLabelText("API key"), "synthetic-group-admin-key");
    await user.click(screen.getByRole("button", { name: "View reports" }));

    expect(await screen.findByRole("heading", { name: "Team A" })).toBeInTheDocument();
    const withKey = calls.filter((call) => call.authorization !== null);
    expect(withKey).toEqual([expect.objectContaining({ method: "POST", path: "/api/key-reports/session" })]);
    expect(calls.filter((call) => call.path === "/api/key-reports/session" && call.method === "GET")).toHaveLength(2);
    expectOnlyReportRoutes(calls);
  });

  it("ends the session when a group route answers 401", async () => {
    mockGroupPortal({ summary: () => refusal(401, "invalid_api_key") });
    openPage();
    expect(await screen.findByLabelText("API key")).toHaveValue("");
    expect(screen.getByRole("alert")).toHaveTextContent("The API key is invalid, disabled or expired.");
    expect(screen.queryByText("Team A")).not.toBeInTheDocument();
  });

  it("re-reads the session and falls back to the key's own page on 403 group_admin_required", async () => {
    let role = "group_admin";
    const calls = mockGroupPortal({
      session: () => (role === "group_admin" ? GROUP_SESSION : { authenticated: true, role: "owner" }),
      summary: () => {
        role = "owner";
        return refusal(403, "group_admin_required");
      },
    });
    openPage();
    expect(await screen.findByRole("heading", { name: "Alice's own page" })).toBeInTheDocument();
    expect(screen.queryByText("Group administration")).not.toBeInTheDocument();
    expect(calls.filter((call) => call.path === "/api/key-reports/session" && call.method === "GET")).toHaveLength(2);
  });
});

describe("group dashboard", () => {
  it("lists the group's keys with badges, measures and actions only on editable keys", async () => {
    const calls = mockGroupPortal();
    await openDashboard();

    expect(screen.getAllByTestId("group-key-row")).toHaveLength(3);
    const alice = row("Alice");
    expect(within(alice).getByText("Group admin")).toBeInTheDocument();
    expect(within(alice).getByText("You")).toBeInTheDocument();
    expect(within(alice).queryByRole("button", { name: "Actions for Alice" })).not.toBeInTheDocument();
    const bob = row("Bob");
    expect(within(bob).getByText("1,234")).toBeInTheDocument();
    expect(within(bob).getByText("$4.50")).toBeInTheDocument();
    expect(within(bob).getByText("72%")).toBeInTheDocument();
    expect(within(bob).getByRole("button", { name: "Actions for Bob" })).toBeInTheDocument();
    const fork = row("Bob fork");
    expect(within(fork).getByText("Fork")).toBeInTheDocument();
    expect(within(fork).queryByRole("button", { name: "Actions for Bob fork" })).not.toBeInTheDocument();

    const remaining = screen.getByRole("region", { name: "Group limits and remaining" });
    expect(within(remaining).getByText("$50.00 / week")).toBeInTheDocument();
    expect(within(remaining).getByTestId("key-pool-remaining")).toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Period totals" })).toHaveTextContent("1,234");
    expectOnlyReportRoutes(calls);
  });

  it("shows the group's accounts by label with their quotas", async () => {
    const calls = mockGroupPortal();
    const user = await openDashboard();
    await user.click(screen.getByRole("tab", { name: "Accounts" }));

    const accounts = await screen.findAllByTestId("group-account-row");
    expect(accounts).toHaveLength(2);
    expect(within(accounts[0]).getByText("al…@example.com")).toBeInTheDocument();
    expect(within(accounts[0]).getByText("ChatGPT")).toBeInTheDocument();
    expect(within(accounts[0]).getByText("plus")).toBeInTheDocument();
    expect(within(accounts[0]).getByText("35%")).toBeInTheDocument();
    expect(within(accounts[0]).getByText("62%")).toBeInTheDocument();
    expect(within(accounts[1]).getByText("Model source")).toBeInTheDocument();
    expect(within(accounts[1]).getByText("Rate limited")).toBeInTheDocument();
    expectOnlyReportRoutes(calls);
  });

  it("reports the models that accounts of the group get a weaker one for, and marks these accounts (R18)", async () => {
    useDateDisplayFormatStore.setState({ dateDisplayFormat: "iso8601" });
    const summary = createGroupAdminSummary(groupKeys());
    summary.group.substitutedModels = [
      { model: "gpt-6.2-sol", substituted: 1, genuine: 0, unknown: 0 },
      { model: "gpt-6.3-astra", substituted: 2, genuine: 1, unknown: 3 },
    ];
    const since = "2026-12-24T11:00:00Z";
    const checkedAt = "2026-12-25T08:54:00Z";
    const calls = mockGroupPortal({
      summary: () => response(summary),
      accounts: () => response(createGroupAdminAccounts([{ model: "gpt-6.3-astra", since, checkedAt }])),
    });
    const user = await openDashboard();
    const notice = screen.getByRole("region", { name: "Weaker model from ChatGPT" });
    const models = within(notice).getAllByRole("listitem").map((item) => item.textContent);
    expect(models).toEqual([
      "gpt-6.2-solAccounts with the weaker model: 1, with the full model: 0",
      "gpt-6.3-astraAccounts with the weaker model: 2, with the full model: 1 · no recent answer: 3",
    ]);

    await user.click(screen.getByRole("tab", { name: "Accounts" }));
    const accounts = await screen.findAllByTestId("group-account-row");
    expect(within(accounts[0]).getByTestId("substituted-models-mark")).toHaveTextContent(
      `Weaker model:gpt-6.3-astrasince ${formatDateTimeInline(since, "iso8601")}, last seen ${formatDateTimeInline(checkedAt, "iso8601")}`,
    );
    expect(within(accounts[1]).queryByTestId("substituted-models-mark")).not.toBeInTheDocument();
    expectOnlyReportRoutes(calls);
  });

  it("shows neither the notice nor a mark without substitutes", async () => {
    mockGroupPortal();
    const user = await openDashboard();
    expect(screen.queryByRole("region", { name: "Weaker model from ChatGPT" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("tab", { name: "Accounts" }));
    await screen.findAllByTestId("group-account-row");
    expect(screen.queryByTestId("substituted-models-mark")).not.toBeInTheDocument();
  });

  it("opens a key's page in group mode with account labels, cost by account and lifetime", async () => {
    const calls = mockGroupPortal();
    const user = await openDashboard();
    await user.click(within(row("Bob")).getByRole("button", { name: "Bob" }));

    expect(await screen.findByRole("heading", { name: "Bob" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Edit" })).toBeInTheDocument();
    const requests = screen.getByRole("region", { name: "Recent requests" });
    expect(within(requests).getByRole("columnheader", { name: "Account" })).toBeInTheDocument();
    expect(within(requests).getAllByText("al…@example.com").length).toBeGreaterThan(0);
    expect(within(requests).queryByRole("columnheader", { name: "Client IP" })).not.toBeInTheDocument();
    expect(within(requests).queryByRole("button", { name: /details/i })).not.toBeInTheDocument();
    const byAccount = screen.getByRole("region", { name: "Cost by account" });
    expect(within(byAccount).getByText("Other account")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Lifetime" })).toBeInTheDocument();
    expect(calls.some((call) => call.path.startsWith("/api/key-reports/group/keys/key_bob/page?"))).toBe(true);

    await user.click(screen.getByRole("button", { name: "Back to group keys" }));
    await user.click(within(row("Bob fork")).getByRole("button", { name: "Bob fork" }));
    expect(await screen.findByRole("heading", { name: "Bob fork" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Edit" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Disable" })).not.toBeInTheDocument();
    expectOnlyReportRoutes(calls);
  });

  it("creates a key with only the editor's fields, blocks an own limit above the group's and shows the secret once", async () => {
    const calls = mockGroupPortal({
      write: (method, path) =>
        method === "POST" && path === "/api/key-reports/group/keys"
          ? response({ apiKey: { id: "key_carol", name: "Carol" }, key: "sk-synthetic-new-secret" }, 201)
          : refusal(500, "server_error"),
    });
    const user = await openDashboard();
    await user.click(screen.getByRole("button", { name: "Create key" }));
    const dialog = await screen.findByRole("dialog", { name: "Create a key in the group" });
    expect(within(dialog).getByTestId("limit-ceiling")).toHaveTextContent("$50.00 / week");

    await user.type(within(dialog).getByLabelText("Name"), "Carol");
    const cost = within(dialog).getByLabelText("Weekly cost limit ($)");
    await user.type(cost, "80");
    expect(within(dialog).getByText("Above the group's limit of $50.00")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Create" })).toBeDisabled();
    await user.clear(cost);
    await user.type(cost, "20");
    await user.click(within(dialog).getByRole("button", { name: "Create" }));

    const created = await screen.findByRole("dialog", { name: "API key created" });
    expect(within(created).getByText("sk-synthetic-new-secret")).toBeInTheDocument();
    const writes = calls.filter((call) => call.method !== "GET" && call.path.startsWith("/api/key-reports/group"));
    expect(writes).toEqual([
      expect.objectContaining({
        method: "POST",
        path: "/api/key-reports/group/keys",
        body: { name: "Carol", limitOverrides: [{ limitType: "cost_usd", limitWindow: "weekly", maxValue: 20_000_000, modelFilter: null }] },
      }),
    ]);
    expectOnlyReportRoutes(calls);
  });

  it("preserves Persistent when adding a second allowed effort to a group key", async () => {
    const key = createGroupAdminKey("key_bob", "Bob", { allowedReasoningEfforts: ["persistent"] });
    const calls = mockGroupPortal({
      summary: () => response(createGroupAdminSummary([key], { overrides: { models: ["gpt-6.3-astra"] } })),
      write: () => response({ id: "key_bob" }),
    });
    const user = await openDashboard();
    await user.click(within(row("Bob")).getByRole("button", { name: "Actions for Bob" }));
    await user.click(await screen.findByRole("menuitem", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", { name: "Edit Bob" });
    await user.click(within(dialog).getByRole("button", { name: /Allowed efforts/ }));
    expect(screen.getByRole("menuitemcheckbox", { name: "Persistent" })).toBeChecked();
    await user.click(screen.getByRole("menuitemcheckbox", { name: "Low" }));
    await user.keyboard("{Escape}");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(calls.find((call) => call.method === "PATCH")?.body).toEqual({
      allowedReasoningEfforts: ["low", "persistent"],
    });
    expectOnlyReportRoutes(calls);
  });

  it("edits a key with only the changed fields and keeps a refusal in the editor", async () => {
    let refuse = true;
    const calls = mockGroupPortal({
      write: (method) => {
        if (method !== "PATCH") return refusal(500, "server_error");
        if (refuse) return refusal(403, "key_protected");
        return response({ id: "key_bob" });
      },
    });
    const user = await openDashboard();
    await user.click(within(row("Bob")).getByRole("button", { name: "Actions for Bob" }));
    await user.click(await screen.findByRole("menuitem", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", { name: "Edit Bob" });
    const name = within(dialog).getByLabelText("Name");
    await user.clear(name);
    await user.type(name, "Bobby");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(await within(dialog).findByText(/This key is read-only/)).toBeInTheDocument();

    refuse = false;
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Edit Bob" })).not.toBeInTheDocument());
    const patches = calls.filter((call) => call.method === "PATCH");
    expect(patches.map((call) => call.path)).toEqual(["/api/key-reports/group/keys/key_bob", "/api/key-reports/group/keys/key_bob"]);
    expect(patches.map((call) => call.body)).toEqual([{ name: "Bobby" }, { name: "Bobby" }]);
  });

  it("saves a key whose stored own limit is above a group limit lowered since, but not a raised one (R14)", async () => {
    const keys = groupKeys().map((key) =>
      key.id === "key_bob" ? { ...key, limitOverrides: [{ ...GROUP_WEEKLY_COST, maxValue: 80_000_000 }] } : key,
    );
    const calls = mockGroupPortal({
      summary: () => response(createGroupAdminSummary(keys)),
      write: (method) => (method === "PATCH" ? response({ id: "key_bob" }) : refusal(500, "server_error")),
    });
    const user = await openDashboard();
    await user.click(within(row("Bob")).getByRole("button", { name: "Actions for Bob" }));
    await user.click(await screen.findByRole("menuitem", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", { name: "Edit Bob" });
    const cost = within(dialog).getByLabelText("Weekly cost limit ($)");
    expect(cost).toHaveValue(80);
    expect(within(dialog).getByText("Group limit: $50.00")).toBeInTheDocument();
    const save = within(dialog).getByRole("button", { name: "Save" });
    expect(save).toBeEnabled();

    await user.clear(cost);
    await user.type(cost, "90");
    expect(within(dialog).getByText("Above the group's limit of $50.00")).toBeInTheDocument();
    expect(save).toBeDisabled();
    await user.clear(cost);
    await user.type(cost, "80");
    const name = within(dialog).getByLabelText("Name");
    await user.clear(name);
    await user.type(name, "Bobby");
    await user.click(save);

    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Edit Bob" })).not.toBeInTheDocument());
    expect(calls.filter((call) => call.method === "PATCH").map((call) => call.body)).toEqual([{ name: "Bobby" }]);
  });

  it("shows the group's current name from the summary after a rename", async () => {
    const renamed = createGroupAdminSummary(groupKeys());
    renamed.group = { ...renamed.group, name: "Team B" };
    mockGroupPortal({ summary: () => response(renamed) });
    const user = userEvent.setup();
    openPage();
    expect(await screen.findByRole("heading", { name: "Team B" })).toBeInTheDocument();
    await user.click(screen.getByRole("tab", { name: "Accounts" }));
    await screen.findAllByTestId("group-account-row");
    expect(screen.getByRole("heading", { name: "Team B" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Team A" })).not.toBeInTheDocument();
  });

  it("regenerates a key after confirmation and shows the new secret once", async () => {
    const calls = mockGroupPortal({
      write: (method, path) =>
        method === "POST" && path === "/api/key-reports/group/keys/key_bob/regenerate"
          ? response({ apiKey: { id: "key_bob" }, key: "sk-synthetic-rotated" })
          : refusal(500, "server_error"),
    });
    const user = await openDashboard();
    await user.click(within(row("Bob")).getByRole("button", { name: "Actions for Bob" }));
    await user.click(await screen.findByRole("menuitem", { name: "Regenerate" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Regenerate" }));

    const created = await screen.findByRole("dialog", { name: "API key created" });
    expect(within(created).getByText("sk-synthetic-rotated")).toBeInTheDocument();
    expect(calls.filter((call) => call.method === "POST" && call.path.includes("/regenerate"))).toHaveLength(1);
  });

  it("disables and deletes a key from its page, returning to the keys", async () => {
    const calls = mockGroupPortal({
      write: (method) => (method === "PATCH" ? response({ id: "key_bob" }) : method === "DELETE" ? response(undefined, 204) : refusal(500, "server_error")),
    });
    const user = await openDashboard();
    await user.click(within(row("Bob")).getByRole("button", { name: "Bob" }));
    await screen.findByRole("heading", { name: "Bob" });

    await user.click(screen.getByRole("button", { name: "Disable" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Disable" }));
    await waitFor(() => expect(calls.filter((call) => call.method === "PATCH").map((call) => call.body)).toEqual([{ isActive: false }]));

    await user.click(screen.getByRole("button", { name: "More key actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Delete" }));
    await user.click(within(await screen.findByRole("alertdialog", { name: "Delete API key" })).getByRole("button", { name: "Delete" }));
    expect(await screen.findByRole("button", { name: "Create key" })).toBeInTheDocument();
    expect(calls.filter((call) => call.method === "DELETE").map((call) => call.path)).toEqual(["/api/key-reports/group/keys/key_bob"]);
    expectOnlyReportRoutes(calls);
  });
});
