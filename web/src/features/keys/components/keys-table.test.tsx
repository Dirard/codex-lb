import { screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { KeysTable } from "@/features/keys/components/keys-table";
import { KeyRowSchema } from "@/features/keys/schemas";
import { createApiKey } from "@/test/mocks/factories";
import { keyRowFromApiKey } from "@/test/mocks/keys-factories";
import { renderWithProviders } from "@/test/utils";

describe("KeysTable", () => {
  it("shows effective image-only access even if the group admin flag is stored", () => {
    const row = KeyRowSchema.parse({
      ...keyRowFromApiKey(createApiKey({ groupAdmin: true, groupId: "art" }), []),
      effectiveImagesOnly: true,
    });
    renderWithProviders(
      <KeysTable rows={[row]} loading={false} sort="name" order="asc" selected={new Set()} onSelect={vi.fn()} onSort={vi.fn()} />,
    );
    expect(screen.getByText("Images only")).toBeInTheDocument();
    expect(screen.queryByText("Group admin")).not.toBeInTheDocument();
  });

  it("marks the keys that administer their group (R17)", () => {
    const rows = [
      keyRowFromApiKey(createApiKey({ id: "key_admin", name: "Group lead", groupId: "group_1", groupAdmin: true }), []),
      keyRowFromApiKey(createApiKey({ id: "key_member", name: "Member", groupId: "group_1" }), []),
    ];
    renderWithProviders(
      <KeysTable rows={rows} loading={false} sort="name" order="asc" selected={new Set()} onSelect={vi.fn()} onSort={vi.fn()} />,
    );
    const [lead, member] = screen.getAllByTestId("keys-row");
    expect(within(lead).getByText("Group admin")).toBeInTheDocument();
    expect(within(member).queryByText("Group admin")).not.toBeInTheDocument();
  });
});
