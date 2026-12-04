import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { HttpResponse, http } from "msw";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";

import type { LimitRuleCreate } from "@/features/api-keys/schemas";
import {
  createAccountGroup,
  createAccountSummary,
  createApiKey,
} from "@/test/mocks/factories";
import { server } from "@/test/mocks/server";
import { renderWithProviders } from "@/test/utils";

import { ApiKeyEditDialog } from "./api-key-edit-dialog";
import { hasLimitRuleChanges } from "./limit-rules-utils";

describe("ApiKeyEditDialog", () => {
  function ControlledApiKeyEditDialog({
    apiKey = createApiKey({ allowedModels: [] }),
  }: {
    apiKey?: ReturnType<typeof createApiKey>;
  }) {
    const [open, setOpen] = useState(true);
    return (
      <ApiKeyEditDialog
        open={open}
        busy={false}
        apiKey={apiKey}
        onOpenChange={setOpen}
        onSubmit={vi.fn().mockResolvedValue(undefined)}
      />
    );
  }

  it("labels the reasoning effort trigger with its field and state", () => {
    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={createApiKey({ allowedReasoningEfforts: ["low"] })}
        onOpenChange={vi.fn()}
        onSubmit={vi.fn()}
      />,
    );

    expect(
      screen.getByRole("button", { name: "Allowed efforts: 1 effort selected" }),
    ).toBeInTheDocument();
  });

  it("omits limits from payload when only name changes", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    const apiKey = createApiKey();

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={apiKey}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    const nameInput = screen.getByLabelText("Name");
    await user.clear(nameInput);
    await user.type(nameInput, "Renamed key");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });

    const payload = onSubmit.mock.calls[0][0];
    expect(payload.name).toBe("Renamed key");
    expect(payload.applyToCodexModel).toBe(false);
    expect("assignedAccountIds" in payload).toBe(false);
    expect("limits" in payload).toBe(false);
    expect("groupId" in payload).toBe(false);
  });

  function mockGroupedKeyFixtures() {
    server.use(
      http.get("/api/accounts", () =>
        HttpResponse.json({ accounts: [createAccountSummary()] }),
      ),
      http.get("/api/account-groups/", () =>
        HttpResponse.json([
          createAccountGroup({
            id: "group_1",
            name: "Team pool",
            accountIds: ["acc_primary"],
          }),
          createAccountGroup({ id: "group_2", name: "Pool B" }),
        ]),
      ),
    );
  }

  it("shows inherited group settings and omits group-managed fields on unrelated edits", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    const apiKey = createApiKey({
      groupId: "group_1",
      assignedAccountIds: ["acc_primary"],
      accountAssignmentScopeEnabled: true,
    });
    mockGroupedKeyFixtures();

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={apiKey}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    await waitFor(() => {
      expect(screen.getByRole("combobox", { name: "Group" })).toHaveTextContent("Team pool");
    });
    expect(screen.queryByRole("button", { name: "All accounts" })).not.toBeInTheDocument();
    expect(await screen.findByText("primary@example.com")).toBeInTheDocument();
    expect(screen.getAllByText("Accounts and limits are managed by the selected group.")).toHaveLength(1);
    expect(screen.getByText("Own limits")).toBeInTheDocument();
    expect(screen.getByText(/Tokens \(weekly, all\)/)).toBeInTheDocument();

    const nameInput = screen.getByLabelText("Name");
    await user.clear(nameInput);
    await user.type(nameInput, "Renamed grouped key");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });
    const payload = onSubmit.mock.calls[0][0];
    expect("groupId" in payload).toBe(false);
    expect("assignedAccountIds" in payload).toBe(false);
    expect("limits" in payload).toBe(false);
    expect("groupAdmin" in payload).toBe(false);
    expect("limitOverrides" in payload).toBe(false);
  });

  it("switches a key to another group", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    const apiKey = createApiKey({
      groupId: "group_1",
      assignedAccountIds: ["acc_primary"],
      accountAssignmentScopeEnabled: true,
    });
    mockGroupedKeyFixtures();

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={apiKey}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    await user.click(await screen.findByRole("combobox", { name: "Group" }));
    await user.click(screen.getByRole("option", { name: "Pool B" }));
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });
    const payload = onSubmit.mock.calls[0][0];
    expect(payload.groupId).toBe("group_2");
    expect("assignedAccountIds" in payload).toBe(false);
    expect("limits" in payload).toBe(false);
  });

  it("detaches a group and keeps its last effective settings as the individual draft", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    const apiKey = createApiKey({
      groupId: "group_1",
      assignedAccountIds: ["acc_primary"],
      accountAssignmentScopeEnabled: true,
    });
    mockGroupedKeyFixtures();

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={apiKey}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    await user.click(await screen.findByRole("combobox", { name: "Group" }));
    await user.click(screen.getByRole("option", { name: "No group" }));

    expect(screen.getByRole("button", { name: "1 account selected" })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });
    const payload = onSubmit.mock.calls[0][0];
    expect(payload.groupId).toBeNull();
    expect("assignedAccountIds" in payload).toBe(false);
    expect("limits" in payload).toBe(false);
  });

  it("does not show No group for a selected group while loading or on load error", async () => {
    const apiKey = createApiKey({
      groupId: "group_1",
      assignedAccountIds: ["acc_primary"],
      accountAssignmentScopeEnabled: true,
    });

    server.use(
      http.get("/api/account-groups/", () => new Promise<Response>(() => {})),
    );
    const { unmount } = renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={apiKey}
        onOpenChange={vi.fn()}
        onSubmit={vi.fn()}
      />,
    );
    const pendingTrigger = screen.getByRole("combobox", { name: "Group" });
    expect(pendingTrigger).toBeDisabled();
    expect(pendingTrigger).toHaveTextContent("Loading");
    expect(pendingTrigger).not.toHaveTextContent("No group");
    unmount();

    server.use(
      http.get("/api/account-groups/", () =>
        HttpResponse.json(
          { error: { code: "server_error", message: "Group backend down" } },
          { status: 500 },
        ),
      ),
    );
    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={apiKey}
        onOpenChange={vi.fn()}
        onSubmit={vi.fn()}
      />,
    );
    const errorTrigger = await screen.findByRole("combobox", { name: "Group" });
    await waitFor(() => {
      expect(errorTrigger).toHaveTextContent("Group backend down");
    });
    expect(errorTrigger).toBeDisabled();
    expect(errorTrigger).not.toHaveTextContent("No group");
  });

  it("omits limits from payload when only isActive changes", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    const apiKey = createApiKey();

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={apiKey}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    const activeRow = screen.getByText("Active").closest("div");
    if (!activeRow) throw new Error("Active row not found");
    await user.click(within(activeRow).getByRole("switch"));
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });

    const payload = onSubmit.mock.calls[0][0];
    expect(payload.isActive).toBe(false);
    expect("assignedAccountIds" in payload).toBe(false);
    expect("limits" in payload).toBe(false);
  });

  it("renders and clears the transport policy override", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    const apiKey = createApiKey({ transportPolicyOverride: "always_http" });

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={apiKey}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    expect(screen.getByRole("combobox", { name: "HTTP client routing" })).toHaveTextContent(
      "Prefer request/response",
    );

    await user.click(screen.getByRole("combobox", { name: "HTTP client routing" }));
    await user.click(await screen.findByRole("option", { name: "Follow global default" }));
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });

    expect(onSubmit.mock.calls[0][0].transportPolicyOverride).toBeNull();
  });

  it("includes limits when actual limit values change", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    const apiKey = createApiKey();

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={apiKey}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    const tokenLimitInput = screen.getByDisplayValue(String(apiKey.limits[0].maxValue));
    await user.clear(tokenLimitInput);
    await user.type(tokenLimitInput, "999999");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });

    const payload = onSubmit.mock.calls[0][0];
    expect("assignedAccountIds" in payload).toBe(false);
    expect(payload.limits).toEqual([
      {
        limitType: "total_tokens",
        limitWindow: "weekly",
        maxValue: 999999,
        modelFilter: null,
      },
    ]);
  });

  it("keeps the dialog open when submit fails", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockRejectedValue(new Error("boom update"));
    const onOpenChange = vi.fn();

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={createApiKey()}
        onOpenChange={onOpenChange}
        onSubmit={onSubmit}
      />,
    );

    const nameInput = screen.getByLabelText("Name");
    await user.clear(nameInput);
    await user.type(nameInput, "Renamed key");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });
    expect(onOpenChange).not.toHaveBeenCalled();
    expect(screen.getByRole("dialog", { name: "Edit API key" })).toBeInTheDocument();
    expect(screen.getByLabelText("Name")).toHaveValue("Renamed key");
  });

  it("preserves a malformed fail-closed reasoning policy on unrelated edits", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={createApiKey({ allowedReasoningEfforts: [] })}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    const nameInput = screen.getByLabelText("Name");
    await user.clear(nameInput);
    await user.type(nameInput, "Renamed malformed-policy key");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });

    expect(onSubmit.mock.calls[0][0].name).toBe("Renamed malformed-policy key");
    expect("allowedReasoningEfforts" in onSubmit.mock.calls[0][0]).toBe(false);
  });

  it("submits selected assigned accounts", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    server.use(
      http.get("/api/accounts", () =>
        HttpResponse.json({
          accounts: [
            createAccountSummary(),
            createAccountSummary({
              accountId: "acc_secondary",
              email: "secondary@example.com",
              displayName: "secondary@example.com",
            }),
          ],
        }),
      ),
    );

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={createApiKey()}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    await user.click(await screen.findByRole("button", { name: "All accounts" }));
    await user.click(screen.getByRole("menuitemcheckbox", { name: /primary@example\.com/i }));
    await user.click(screen.getByRole("menuitemcheckbox", { name: /secondary@example\.com/i }));
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });

    const payload = onSubmit.mock.calls[0][0];
    expect(payload.assignedAccountIds).toEqual(["acc_primary", "acc_secondary"]);
  });

  it("keeps the dialog open when selecting portalled model and account menu items", async () => {
    const user = userEvent.setup();
    server.use(
      http.get("/api/accounts", () =>
        HttpResponse.json({
          accounts: [
            createAccountSummary(),
            createAccountSummary({
              accountId: "acc_secondary",
              email: "secondary@example.com",
              displayName: "secondary@example.com",
            }),
          ],
        }),
      ),
    );

    renderWithProviders(<ControlledApiKeyEditDialog />);

    await user.click(await screen.findByRole("button", { name: "All models" }));
    await user.click(await screen.findByRole("menuitemcheckbox", { name: "gpt-5.1" }));
    await user.keyboard("{Escape}");

    expect(await screen.findByRole("dialog", { name: "Edit API key" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "1 model selected" })).toBeInTheDocument();

    await user.click(await screen.findByRole("button", { name: "All accounts" }));
    await user.click(await screen.findByRole("menuitemcheckbox", { name: /primary@example\.com/i }));
    await user.keyboard("{Escape}");

    expect(await screen.findByRole("dialog", { name: "Edit API key" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "1 account selected" })).toBeInTheDocument();
  });

  it("omits assigned accounts when editing an unrelated field", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={createApiKey({ assignedAccountIds: ["acc_primary"] })}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    const nameInput = screen.getByLabelText("Name");
    await user.clear(nameInput);
    await user.type(nameInput, "Renamed key");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });

    const payload = onSubmit.mock.calls[0][0];
    expect(payload.name).toBe("Renamed key");
    expect("assignedAccountIds" in payload).toBe(false);
  });

  it("submits an empty assigned account list when clearing scoped accounts", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={createApiKey({ assignedAccountIds: ["acc_primary"] })}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    await user.click(await screen.findByRole("button", { name: "1 account selected" }));
    await user.click(screen.getByRole("menuitemcheckbox", { name: "All accounts" }));
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });

    const payload = onSubmit.mock.calls[0][0];
    expect(payload.assignedAccountIds).toEqual([]);
  });

  it("submits an empty assigned account list when a scoped key loses its assigned accounts", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={createApiKey({
          accountAssignmentScopeEnabled: true,
          assignedAccountIds: [],
        })}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    const nameInput = screen.getByLabelText("Name");
    await user.clear(nameInput);
    await user.type(nameInput, "Renamed key");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });

    const payload = onSubmit.mock.calls[0][0];
    expect(payload.name).toBe("Renamed key");
    expect(payload.assignedAccountIds).toEqual([]);
  });

  it("keeps a deny-all source scope when editing an unrelated field", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={createApiKey({
          sourceAssignmentScopeEnabled: true,
          assignedSourceIds: [],
        })}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    const nameInput = screen.getByLabelText("Name");
    await user.clear(nameInput);
    await user.type(nameInput, "Renamed key");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });

    const payload = onSubmit.mock.calls[0][0];
    expect(payload.name).toBe("Renamed key");
    expect("assignedSourceIds" in payload).toBe(false);
  });

  it("submits an empty source list when explicitly removing a deny-all source scope", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={createApiKey({
          sourceAssignmentScopeEnabled: true,
          assignedSourceIds: [],
        })}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    await user.click(
      screen.getByRole("checkbox", { name: "Remove source restriction (allow all sources)" }),
    );
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });

    expect(onSubmit.mock.calls[0][0].assignedSourceIds).toEqual([]);
  });

  it("submits the codex /model checkbox value", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={createApiKey()}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    await user.click(screen.getByRole("checkbox", { name: "Apply to codex /model" }));
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });

    expect(onSubmit.mock.calls[0][0].applyToCodexModel).toBe(true);
  });

  it("shows the stored codex /model checkbox value", () => {
    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={createApiKey({ applyToCodexModel: true })}
        onOpenChange={vi.fn()}
        onSubmit={vi.fn()}
      />,
    );

    expect(screen.getByRole("checkbox", { name: "Apply to codex /model" })).toBeChecked();
  });

  it("submits opportunistic traffic class", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);

    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={createApiKey()}
        onOpenChange={vi.fn()}
        onSubmit={onSubmit}
      />,
    );

    await user.click(screen.getByRole("combobox", { name: /traffic class/i }));
    await user.click(await screen.findByRole("option", { name: /opportunistic/i }));
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledTimes(1);
    });

    expect(onSubmit.mock.calls[0][0].trafficClass).toBe("opportunistic");
  });

  it("shows the stored traffic class value", () => {
    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={createApiKey({ trafficClass: "opportunistic" })}
        onOpenChange={vi.fn()}
        onSubmit={vi.fn()}
      />,
    );

    const trafficClassSelect = screen.getByRole("combobox", { name: /traffic class/i });
    expect(trafficClassSelect).toHaveTextContent("Opportunistic");
  });

  it("shows the stored Ultrafast service tier", () => {
    renderWithProviders(
      <ApiKeyEditDialog
        open
        busy={false}
        apiKey={createApiKey({ enforcedServiceTier: "ultrafast" })}
        onOpenChange={vi.fn()}
        onSubmit={vi.fn()}
      />,
    );

    expect(screen.getByRole("combobox", { name: /enforced service tier/i })).toHaveTextContent("Ultrafast");
  });
});

describe("ApiKeyEditDialog group administrator and own limits (R17)", () => {
  const weeklyCost = { limitType: "cost_usd" as const, limitWindow: "weekly" as const, maxValue: 50_000_000, modelFilter: null };

  function mockGroupsWithLimits() {
    server.use(
      http.get("/api/accounts", () => HttpResponse.json({ accounts: [createAccountSummary()] })),
      http.get("/api/account-groups/", () =>
        HttpResponse.json([
          createAccountGroup({ id: "group_1", name: "Team pool", accountIds: ["acc_primary"], limits: [weeklyCost] }),
          createAccountGroup({ id: "group_2", name: "Pool B" }),
        ]),
      ),
    );
  }

  function renderDialog(apiKey: ReturnType<typeof createApiKey>) {
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    renderWithProviders(
      <ApiKeyEditDialog open busy={false} apiKey={apiKey} onOpenChange={vi.fn()} onSubmit={onSubmit} />,
    );
    return onSubmit;
  }

  it("sends the flag and own limits of a grouped key within the group's ceiling", async () => {
    const user = userEvent.setup();
    mockGroupsWithLimits();
    const onSubmit = renderDialog(createApiKey({ groupId: "group_1" }));

    const ceiling = await screen.findByTestId("limit-ceiling");
    expect(ceiling).toHaveTextContent("$50.00 / week");
    const toggle = screen.getByRole("switch", { name: "Group admin" });
    expect(toggle).not.toBeChecked();
    await user.click(toggle);
    await user.type(screen.getByLabelText("Weekly cost limit ($)"), "10");
    expect(screen.getByText("Group limit: $50.00")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(onSubmit).toHaveBeenCalledTimes(1));
    const payload = onSubmit.mock.calls[0][0];
    expect(payload.groupAdmin).toBe(true);
    expect(payload.limitOverrides).toEqual([
      { limitType: "cost_usd", limitWindow: "weekly", maxValue: 10_000_000, modelFilter: null },
    ]);
    expect("limits" in payload).toBe(false);
  });

  it("blocks saving an own limit above the group's", async () => {
    const user = userEvent.setup();
    mockGroupsWithLimits();
    const onSubmit = renderDialog(createApiKey({ groupId: "group_1" }));

    await user.type(await screen.findByLabelText("Weekly cost limit ($)"), "80");
    expect(screen.getByRole("alert")).toHaveTextContent("Above the group's limit of $50.00");
    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
    expect(onSubmit).not.toHaveBeenCalled();
  });

  it("offers neither the flag nor own limits for an ungrouped key and never sends them", async () => {
    const user = userEvent.setup();
    mockGroupsWithLimits();
    const onSubmit = renderDialog(createApiKey({ groupId: null }));

    expect(screen.queryByRole("switch", { name: "Group admin" })).not.toBeInTheDocument();
    expect(screen.queryByText("Own limits")).not.toBeInTheDocument();
    const nameInput = screen.getByLabelText("Name");
    await user.clear(nameInput);
    await user.type(nameInput, "Renamed");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(onSubmit).toHaveBeenCalledTimes(1));
    const payload = onSubmit.mock.calls[0][0];
    expect("groupAdmin" in payload).toBe(false);
    expect("limitOverrides" in payload).toBe(false);
  });

  it("does not offer the flag for a fork", async () => {
    mockGroupsWithLimits();
    renderDialog(createApiKey({
      groupId: "group_1",
      fork: { parentId: "key_parent", parentName: "Parent", createdBy: "owner", updatedBy: "owner", updatedAt: new Date().toISOString() },
    }));
    // A fork's limits are bound to its parent: no own limits either.
    expect(await screen.findByText("Accounts and limits are managed by the selected group.")).toBeInTheDocument();
    expect(screen.queryByText("Own limits")).not.toBeInTheDocument();
    expect(screen.queryByRole("switch", { name: "Group admin" })).not.toBeInTheDocument();
  });

  it("clears the flag and own limits when the group changes", async () => {
    const user = userEvent.setup();
    mockGroupsWithLimits();
    const onSubmit = renderDialog(createApiKey({
      groupId: "group_1",
      groupAdmin: true,
      limitOverrides: [{ ...weeklyCost, maxValue: 10_000_000 }],
    }));

    expect(await screen.findByRole("switch", { name: "Group admin" })).toBeChecked();
    expect(await screen.findByLabelText("Weekly cost limit ($)")).toHaveValue(10);
    await user.click(screen.getByRole("combobox", { name: "Group" }));
    await user.click(screen.getByRole("option", { name: "Pool B" }));
    expect(screen.getByRole("switch", { name: "Group admin" })).not.toBeChecked();
    expect(screen.getByLabelText("Weekly cost limit ($)")).toHaveValue(null);
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(onSubmit).toHaveBeenCalledTimes(1));
    const payload = onSubmit.mock.calls[0][0];
    expect(payload.groupId).toBe("group_2");
    expect("groupAdmin" in payload).toBe(false);
    expect("limitOverrides" in payload).toBe(false);
  });

  it("keeps Save for a stored own limit above a group limit lowered since, and blocks raising it (R14)", async () => {
    const user = userEvent.setup();
    mockGroupsWithLimits();
    const onSubmit = renderDialog(createApiKey({
      groupId: "group_1",
      limitOverrides: [{ ...weeklyCost, maxValue: 80_000_000 }],
    }));

    const cost = await screen.findByLabelText("Weekly cost limit ($)");
    expect(cost).toHaveValue(80);
    expect(screen.getByText("Group limit: $50.00")).toBeInTheDocument();
    expect(screen.queryByText("Above the group's limit of $50.00")).not.toBeInTheDocument();
    const nameInput = screen.getByLabelText("Name");
    await user.clear(nameInput);
    await user.type(nameInput, "Renamed");
    const save = screen.getByRole("button", { name: "Save" });
    expect(save).toBeEnabled();

    await user.clear(cost);
    await user.type(cost, "90");
    expect(screen.getByText("Above the group's limit of $50.00")).toBeInTheDocument();
    expect(save).toBeDisabled();
    await user.clear(cost);
    await user.type(cost, "80");
    expect(save).toBeEnabled();
    await user.click(save);

    await waitFor(() => expect(onSubmit).toHaveBeenCalledTimes(1));
    const payload = onSubmit.mock.calls[0][0];
    expect(payload.name).toBe("Renamed");
    expect("limitOverrides" in payload).toBe(false);
  });

  it("clears the flag of a key that stays in its group", async () => {
    const user = userEvent.setup();
    mockGroupsWithLimits();
    const onSubmit = renderDialog(createApiKey({ groupId: "group_1", groupAdmin: true }));

    await user.click(await screen.findByRole("switch", { name: "Group admin" }));
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(onSubmit).toHaveBeenCalledTimes(1));
    expect(onSubmit.mock.calls[0][0].groupAdmin).toBe(false);
    expect("limitOverrides" in onSubmit.mock.calls[0][0]).toBe(false);
  });
});

describe("hasLimitRuleChanges", () => {
  it("treats reordered identical rule sets as unchanged", () => {
    const initial: LimitRuleCreate[] = [
      { limitType: "total_tokens", limitWindow: "weekly", maxValue: 1000, modelFilter: null },
      { limitType: "cost_usd", limitWindow: "monthly", maxValue: 1_500_000, modelFilter: "gpt-5.1" },
    ];
    const reordered: LimitRuleCreate[] = [initial[1], initial[0]];

    expect(hasLimitRuleChanges(initial, reordered)).toBe(false);
  });
});
