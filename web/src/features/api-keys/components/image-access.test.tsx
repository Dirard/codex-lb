import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it, vi } from "vitest";

import { ApiKeyCreateRequestSchema, ApiKeyUpdateRequestSchema } from "@/features/api-keys/schemas";
import { createAccountGroup, createApiKey } from "@/test/mocks/factories";
import { server } from "@/test/mocks/server";
import { renderWithProviders } from "@/test/utils";

import { ApiKeyCreateDialog } from "./api-key-create-dialog";
import { ApiKeyEditDialog } from "./api-key-edit-dialog";

const inherited = "Inherited from the group or parent key";
const toggle = () => screen.getByRole("switch", { name: "Images only" });

function mockGroups() {
  server.use(http.get("/api/account-groups/", () => HttpResponse.json([
    createAccountGroup({ id: "art", name: "Art", imagesOnly: true }),
    createAccountGroup({ id: "team", name: "Team" }),
  ])));
}

describe("Image access in the administrator's key forms", () => {
  it("preselects the Images page group and restriction, keeping expiry and the group's limits", async () => {
    mockGroups();
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    renderWithProviders(
      <ApiKeyCreateDialog open busy={false} defaultImagesOnly defaultGroupId="team" onOpenChange={vi.fn()} onSubmit={onSubmit} />,
    );
    expect(toggle()).toBeChecked();
    await waitFor(() => expect(screen.getByLabelText("Group")).toHaveTextContent("Team"));
    expect(screen.queryByText(inherited)).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Enforced Effort")).not.toBeInTheDocument();
    expect(screen.queryByText("Assigned model sources")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Apply to codex /model")).not.toBeInTheDocument();
    expect(screen.getAllByText("Accounts and limits are managed by the selected group.")).toHaveLength(2);
    await user.type(screen.getByLabelText("Name"), "Design");
    await user.click(screen.getByRole("button", { name: "No expiration" }));
    await user.click(screen.getByRole("button", { name: /^7 days/ }));
    await user.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
    const payload = ApiKeyCreateRequestSchema.parse(onSubmit.mock.calls[0][0]);
    expect(payload).toMatchObject({ name: "Design", imagesOnly: true, groupId: "team", expiresAt: expect.any(String) });
    for (const field of ["limits", "assignedAccountIds", "enforcedModel", "enforcedReasoningEffort", "transportPolicyOverride"]) {
      expect(payload).not.toHaveProperty(field);
    }
  });

  it("keeps the ordinary creation default off even when the selected group restricts the key", async () => {
    mockGroups();
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    renderWithProviders(<ApiKeyCreateDialog open busy={false} onOpenChange={vi.fn()} onSubmit={onSubmit} />);
    expect(toggle()).not.toBeChecked();
    await user.type(screen.getByLabelText("Name"), "Poster");
    await user.click(screen.getByLabelText("Group"));
    await user.click(screen.getByRole("option", { name: "Art" }));
    expect(screen.getByText(inherited)).toBeInTheDocument();
    expect(toggle()).not.toBeChecked();
    expect(screen.queryByLabelText("Enforced Effort")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
    expect(onSubmit.mock.calls[0][0]).toMatchObject({ groupId: "art" });
    expect(onSubmit.mock.calls[0][0]).not.toHaveProperty("imagesOnly");
  });

  it("keeps account selection and budget when switching a standalone key to image access", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    renderWithProviders(<ApiKeyCreateDialog open busy={false} onOpenChange={vi.fn()} onSubmit={onSubmit} />);
    await user.type(screen.getByLabelText("Name"), "Art");
    await user.click(await screen.findByRole("button", { name: "All accounts" }));
    await user.click(screen.getByRole("menuitemcheckbox", { name: /primary@example\.com/ }));
    await user.keyboard("{Escape}");
    await user.type(screen.getByLabelText("Weekly cost limit ($)"), "4");
    await user.click(toggle());
    await user.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
    expect(onSubmit.mock.calls[0][0]).toMatchObject({
      imagesOnly: true,
      assignedAccountIds: ["acc_primary"],
      limits: [{ limitType: "cost_usd", limitWindow: "weekly", maxValue: 4_000_000 }],
    });
  });

  it("warns about a text-only allowlist and offers the default image model without changing existing settings", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    const apiKey = createApiKey({ allowedModels: ["gpt-5.1"], enforcedReasoningEffort: "high" });
    renderWithProviders(<ApiKeyEditDialog open busy={false} apiKey={apiKey} onOpenChange={vi.fn()} onSubmit={onSubmit} />);
    await user.click(toggle());
    expect(screen.getByRole("alert")).toHaveTextContent("The model list excludes image models");
    await user.click(await screen.findByRole("button", { name: "1 model selected" }));
    await user.click(screen.getByRole("menuitemcheckbox", { name: "gpt-image-2" }));
    await user.keyboard("{Escape}");
    expect(screen.queryByText(/The model list excludes/)).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
    expect(ApiKeyUpdateRequestSchema.parse(onSubmit.mock.calls[0][0])).toMatchObject({
      imagesOnly: true, allowedModels: ["gpt-5.1", "gpt-image-2"], enforcedReasoningEffort: "high",
    });
  });

  it("removes group inheritance when moving a key without making the inherited flag its own", async () => {
    mockGroups();
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    const apiKey = createApiKey({ groupId: "art", effectiveImagesOnly: true, allowedModels: null });
    renderWithProviders(<ApiKeyEditDialog open busy={false} apiKey={apiKey} onOpenChange={vi.fn()} onSubmit={onSubmit} />);
    expect(toggle()).not.toBeChecked();
    expect(screen.getByText(inherited)).toBeInTheDocument();
    expect(await screen.findByRole("button", { name: "All image models" })).toBeInTheDocument();
    expect(screen.getByText("Group administration is unavailable while image-only access is active.")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByLabelText("Group")).toHaveTextContent("Art"));
    await user.click(screen.getByLabelText("Group"));
    await user.click(screen.getByRole("option", { name: "Team" }));
    expect(screen.queryByText(inherited)).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
    const payload = onSubmit.mock.calls[0][0];
    expect(payload).toMatchObject({ groupId: "team" });
    expect(payload).not.toHaveProperty("imagesOnly");
    expect(payload).not.toHaveProperty("effectiveImagesOnly");
  });

  it("never clears a restriction learned from a refetch during an unrelated edit", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    const props = { open: true, busy: false, onOpenChange: vi.fn(), onSubmit };
    const apiKey = createApiKey({ name: "Design", allowedModels: null });
    const { rerender } = renderWithProviders(<ApiKeyEditDialog {...props} apiKey={apiKey} />);
    await user.type(screen.getByLabelText("Name"), " team");
    rerender(<ApiKeyEditDialog {...props} apiKey={{ ...apiKey, imagesOnly: true, effectiveImagesOnly: true }} />);
    expect(toggle()).toBeChecked();
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
    expect(onSubmit.mock.calls[0][0]).toMatchObject({ name: "Design team" });
    expect(onSubmit.mock.calls[0][0]).not.toHaveProperty("imagesOnly");
  });

  it("allows clearing a fork's own restriction while showing the parent's remaining restriction", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    const parent = createApiKey({ id: "parent", name: "Project", effectiveImagesOnly: true });
    server.use(http.get("/api/api-keys/parent", () => HttpResponse.json(parent)));
    const apiKey = createApiKey({
      imagesOnly: true, effectiveImagesOnly: true, allowedModels: null,
      fork: { parentId: parent.id, parentName: parent.name, createdBy: "owner", updatedBy: "owner", updatedAt: parent.createdAt },
    });
    renderWithProviders(<ApiKeyEditDialog open busy={false} apiKey={apiKey} onOpenChange={vi.fn()} onSubmit={onSubmit} />);
    expect(toggle()).toBeChecked();
    expect(await screen.findByText(inherited)).toBeInTheDocument();
    await user.click(toggle());
    expect(screen.getByText(inherited)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
    expect(ApiKeyUpdateRequestSchema.parse(onSubmit.mock.calls[0][0])).toMatchObject({ imagesOnly: false });
    expect(onSubmit.mock.calls[0][0]).not.toHaveProperty("effectiveImagesOnly");
  });
});
