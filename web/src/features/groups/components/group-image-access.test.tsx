import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it, vi } from "vitest";

import { AccountGroupDialog } from "@/features/account-groups/components/account-group-dialog";
import { AccountGroupCreateRequestSchema } from "@/features/account-groups/schemas";
import { GroupSummaryRowSchema } from "@/features/groups/schemas";
import { createAccountGroup } from "@/test/mocks/factories";
import { createGroupRow } from "@/test/mocks/overview-factories";
import { server } from "@/test/mocks/server";
import { renderWithProviders } from "@/test/utils";

import { GroupDetailSheet } from "./group-detail-sheet";
import { GroupsTable } from "./groups-table";

const weeklyCost = { limitType: "cost_usd", limitWindow: "weekly", maxValue: 5_000_000, modelFilter: null } as const;
const group = createAccountGroup({ imagesOnly: true, accountIds: ["acc_primary"], limits: [weeklyCost] });
const row = GroupSummaryRowSchema.parse({ ...createGroupRow(), ...group, spend30dUsd: null, topKeys7d: [] });
const toggle = () => screen.getByRole("switch", { name: "Images only" });

describe("Group image access", () => {
  it("uses the Images page default alongside account selection and budget", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    renderWithProviders(
      <AccountGroupDialog open busy={false} defaultImagesOnly group={null} onOpenChange={vi.fn()} onSubmit={onSubmit} />,
    );
    expect(toggle()).toBeChecked();
    await user.type(screen.getByLabelText("Name"), "Art");
    await user.click(await screen.findByRole("button", { name: "No accounts selected" }));
    await user.click(screen.getByRole("menuitemcheckbox", { name: /primary@example\.com/ }));
    await user.keyboard("{Escape}");
    await user.type(screen.getByLabelText("Weekly cost limit ($)"), "5");
    await user.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
    expect(AccountGroupCreateRequestSchema.parse(onSubmit.mock.calls[0][0])).toEqual({
      name: "Art", imagesOnly: true, accountIds: group.accountIds, limits: group.limits,
    });
  });

  it("lets the account group dialog clear a stored flag without changing members or limits", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    renderWithProviders(
      <AccountGroupDialog open busy={false} group={group} onOpenChange={vi.fn()} onSubmit={onSubmit} />,
    );
    expect(toggle()).toBeChecked();
    await user.click(toggle());
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onSubmit).toHaveBeenCalledWith({
      name: group.name, imagesOnly: false, accountIds: group.accountIds, limits: group.limits,
    }));
  });

  it("defaults the Groups page to unrestricted and posts an explicit restriction when selected", async () => {
    const user = userEvent.setup();
    const onCreated = vi.fn();
    let payload: unknown;
    server.use(http.post("/api/account-groups/", async ({ request }) => {
      payload = await request.json();
      return HttpResponse.json(group);
    }));
    renderWithProviders(<GroupDetailSheet row={null} accounts={[]} onClose={vi.fn()} onCreated={onCreated} />);
    expect(toggle()).not.toBeChecked();
    await user.type(screen.getByLabelText("Name"), group.name);
    await user.click(toggle());
    await user.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(onCreated).toHaveBeenCalledWith(group.id));
    expect(payload).toEqual({ name: group.name, imagesOnly: true, accountIds: [], limits: [] });
  });

  it("marks the group in the table, saves just a scope change and omits the flag on later edits", async () => {
    const user = userEvent.setup();
    const requests: unknown[] = [];
    server.use(http.put(`/api/account-groups/${group.id}`, async ({ request }) => {
      requests.push(await request.json());
      return HttpResponse.json({ ...group, imagesOnly: false });
    }));
    const { rerender } = renderWithProviders(<GroupsTable rows={[row]} onOpen={vi.fn()} />);
    expect(screen.getByText("Images only")).toBeInTheDocument();
    rerender(<GroupDetailSheet row={row} accounts={[]} onClose={vi.fn()} onCreated={vi.fn()} />);
    const save = screen.getByRole("button", { name: "Save" });
    expect(toggle()).toBeChecked();
    expect(save).toBeDisabled();
    await user.click(toggle());
    expect(save).toBeEnabled();
    await user.click(save);
    await waitFor(() => expect(screen.queryByText("Unsaved changes")).not.toBeInTheDocument());
    expect(requests[0]).toEqual({ name: group.name, imagesOnly: false, accountIds: group.accountIds, limits: group.limits });
    expect(toggle()).not.toBeChecked();
    await user.type(screen.getByLabelText("Name"), " B");
    await user.click(save);
    await waitFor(() => expect(requests).toHaveLength(2));
    expect(requests[1]).toEqual({ name: `${group.name} B`, accountIds: group.accountIds, limits: group.limits });
  });
});
