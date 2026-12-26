import { describe, expect, it } from "vitest";

import {
  GroupAdminAccountsSchema,
  GroupAdminSummarySchema,
  GroupKeyCreateRequestSchema,
  GroupKeyUpdateRequestSchema,
} from "@/features/group-admin/schemas";
import { keyReportSessionOf } from "@/features/key-reports/api";
import { createGroupAdminAccounts, createGroupAdminKey, createGroupAdminSummary } from "@/test/mocks/group-admin-factories";

describe("group administrator write bodies (R9)", () => {
  it("accept only the whitelisted fields", () => {
    expect(GroupKeyCreateRequestSchema.parse({ name: " Carol ", requestPool: null })).toEqual({ name: "Carol", requestPool: null });
    expect(GroupKeyUpdateRequestSchema.parse({ isActive: false })).toEqual({ isActive: false });
    for (const field of ["groupId", "groupAdmin", "enforcedModel", "trafficClass", "assignedSourceIds", "usageSections"]) {
      expect(() => GroupKeyCreateRequestSchema.parse({ name: "Carol", [field]: null }), field).toThrow();
      expect(() => GroupKeyUpdateRequestSchema.parse({ [field]: null }), field).toThrow();
    }
    expect(() => GroupKeyCreateRequestSchema.parse({ name: "Carol", isActive: true })).toThrow();
  });

  it("send own limits without counters", () => {
    const parsed = GroupKeyUpdateRequestSchema.parse({
      limitOverrides: [{ limitType: "cost_usd", limitWindow: "weekly", maxValue: 10, modelFilter: null, currentValue: 3 }],
    });
    expect(parsed.limitOverrides).toEqual([{ limitType: "cost_usd", limitWindow: "weekly", maxValue: 10, modelFilter: null }]);
  });
});

describe("group administrator responses", () => {
  it("read Go's null lists as empty", () => {
    const summary = createGroupAdminSummary([createGroupAdminKey("key_a", "A", { allowedModels: null, limitOverrides: null })], {
      overrides: { daily: null, models: null },
    });
    const parsed = GroupAdminSummarySchema.parse(summary);
    expect(parsed.daily).toEqual([]);
    expect(parsed.models).toEqual([]);
    expect(parsed.keys[0].allowedModels).toEqual([]);
    expect(parsed.keys[0].limitOverrides).toEqual([]);
    expect(GroupAdminAccountsSchema.parse({ accounts: null }).accounts).toEqual([]);
  });

  it("read a server without the substituted models as none (R18)", () => {
    const summary = createGroupAdminSummary([]);
    const accounts = createGroupAdminAccounts();
    delete summary.group.substitutedModels;
    for (const account of accounts.accounts ?? []) delete account.substitutedModels;
    expect(GroupAdminSummarySchema.parse(summary).group.substitutedModels).toEqual([]);
    expect(GroupAdminAccountsSchema.parse(accounts).accounts.map((account) => account.substitutedModels)).toEqual([[], []]);
  });
});

describe("keyReportSessionOf", () => {
  it("opens the group dashboard only for the group_admin role", () => {
    expect(keyReportSessionOf({ authenticated: false })).toBeNull();
    expect(keyReportSessionOf({ authenticated: true })).toEqual({ role: "owner", group: null });
    expect(keyReportSessionOf({ authenticated: true, role: "owner" })).toEqual({ role: "owner", group: null });
    expect(keyReportSessionOf({ authenticated: true, role: "something_new" })).toEqual({ role: "owner", group: null });
    expect(keyReportSessionOf({ authenticated: true, role: "group_admin", group: { id: "grp_a", name: "Team A" } })).toEqual({
      role: "group_admin",
      group: { id: "grp_a", name: "Team A" },
    });
  });
});
