import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";

import type { ImageSummary } from "@/features/images/api";
import { createAccountGroup, createApiKeyCreateResponse } from "@/test/mocks/factories";
import { server } from "@/test/mocks/server";
import { renderWithProviders } from "@/test/utils";

import { ImagesPage } from "./images-page";

const endpoint = "/api/images/summary";
const idle = { generations: 0, edits: 0, failed: 0, cancelled: 0, costMicrodollars: 0 };
const usage = { generations: 11, edits: 4, failed: 2, cancelled: 1, costMicrodollars: 1_230_000 };
const group = { id: "studio", name: "Studio", imagesOnly: true, keyCount: 1, usage: idle };
const inherited = {
  id: "fork", name: "Studio fork", prefix: "sk-fork", groupId: group.id, groupName: group.name,
  status: "active", imagesOnly: false, effectiveImagesOnly: true, usage: idle,
};
const empty: ImageSummary = {
  generatedAt: "2026-12-13T10:00:00Z", since: "2026-12-06T10:00:00Z", days: 7, totals: idle, groups: [], keys: [], totalKeys: 0,
};
const summary: ImageSummary = {
  ...empty,
  totals: usage,
  groups: [group, { id: null, name: "Ungrouped keys", imagesOnly: false, keyCount: 1, usage }],
  keys: [
    inherited,
    {
      id: "general", name: "Shared key", prefix: "sk-team", groupId: null, groupName: null,
      status: "disabled", imagesOnly: false, effectiveImagesOnly: false, usage,
    },
  ],
  totalKeys: 2,
};

describe("ImagesPage", () => {
  it("counts failed and cancelled attempts only once and links idle, inherited and general access to the editors", async () => {
    server.use(http.get(endpoint, () => HttpResponse.json(summary)));
    renderWithProviders(<ImagesPage />);

    const groups = await screen.findByRole("table", { name: "Groups" });
    const totals = screen.getByRole("region", { name: "Image requests" });
    expect(totals).toHaveTextContent("Requests15Generations11Edits4Failed2Cancelled1Cost$1.23");
    expect(within(groups).getByRole("link", { name: "Studio" })).toHaveAttribute("href", "/groups?selected=studio");
    expect(within(groups).getByText("Images only")).toBeInTheDocument();
    expect(within(groups).getByText("Ungrouped keys")).toBeInTheDocument();
    expect(within(groups).getByText("$1.23")).toBeInTheDocument();

    const keys = screen.getByRole("table", { name: "Keys" });
    expect(within(keys).getByRole("link", { name: "Studio fork" })).toHaveAttribute("href", "/keys/fork");
    expect(within(keys).getByText("Images only (inherited)")).toBeInTheDocument();
    expect(within(keys).getByText("$0.00")).toBeInTheDocument();
    expect(within(keys).getByText("General")).toBeInTheDocument();
    expect(within(keys).getByText("Disabled")).toBeInTheDocument();
    expect(within(keys).getByText("sk-team")).toBeInTheDocument();
    expect(within(keys).getByText("$1.23")).toBeInTheDocument();
  });

  it("pages by 50 and resets the offset when the period or key filters change", async () => {
    const user = userEvent.setup();
    const requests: URLSearchParams[] = [];
    server.use(http.get(endpoint, ({ request }) => {
      const params = new URL(request.url).searchParams;
      requests.push(params);
      const filtered = params.has("q");
      return HttpResponse.json({
        ...summary,
        days: Number(params.get("days")),
        totalKeys: filtered ? 0 : 51,
        keys: filtered ? [] : params.get("offset") === "50" ? [inherited] : summary.keys,
      });
    }));
    renderWithProviders(<ImagesPage />);

    await user.click(await screen.findByRole("button", { name: "Next" }));
    expect(Object.fromEntries(requests[0])).toEqual({ days: "7", offset: "0" });
    await screen.findByText("Page 2 of 2");
    expect(requests.at(-1)?.get("offset")).toBe("50");
    await user.click(screen.getByRole("button", { name: "Last 24 hours" }));
    await screen.findByText("Page 1 of 2");
    expect(Object.fromEntries(requests.at(-1)!)).toEqual({ days: "1", offset: "0" });
    await user.click(screen.getByRole("button", { name: "Last 30 days" }));
    await user.click(await screen.findByRole("button", { name: "Next" }));
    await screen.findByText("Page 2 of 2");
    await user.click(screen.getByRole("combobox", { name: "Group" }));
    await user.click(await screen.findByRole("option", { name: "Studio" }));
    await screen.findByText("Page 1 of 2");
    expect(Object.fromEntries(requests.at(-1)!)).toEqual({ days: "30", offset: "0", groupId: "studio" });
    await user.type(screen.getByRole("textbox", { name: "Search by name or prefix" }), " sk-a&b ");
    await screen.findByText("No keys match these filters");
    expect(Object.fromEntries(requests.at(-1)!)).toEqual({ days: "30", offset: "0", groupId: "studio", q: "sk-a&b" });
    expect(screen.getByRole("region", { name: "Image requests" })).toHaveTextContent("$1.23");
    expect(screen.getByRole("table", { name: "Groups" })).toHaveTextContent("$1.23");
    await user.click(screen.getByRole("button", { name: "Reset filters" }));
    expect(await screen.findByRole("table", { name: "Keys" })).toBeInTheDocument();
    expect(Object.fromEntries(requests.at(-1)!)).toEqual({ days: "30", offset: "0" });
  });

  it("retries a failed load and keeps the previous data on refresh failure", async () => {
    const user = userEvent.setup();
    let available = false;
    server.use(http.get(endpoint, () => available
      ? HttpResponse.json(empty)
      : HttpResponse.json({ error: { code: "busy", message: "Temporarily unavailable" } }, { status: 503 })));
    renderWithProviders(<ImagesPage />);

    expect(await screen.findByRole("alert")).toHaveTextContent("Temporarily unavailable");
    expect(screen.queryByText("$0.00")).not.toBeInTheDocument();
    available = true;
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText(/No image-only groups/)).toBeInTheDocument();
    expect(screen.getByText(/No image-only keys/)).toBeInTheDocument();
    available = false;
    await user.click(screen.getByRole("button", { name: "Refresh" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(/Showing data from/);
    expect(screen.getByText("$0.00")).toBeInTheDocument();
  });

  it("creates an image-only group and key, refreshes the summary after each write and drops the one-time secret", async () => {
    const user = userEvent.setup();
    const createdGroup = createAccountGroup({ id: group.id, name: group.name, imagesOnly: true });
    const createdKey = createApiKeyCreateResponse({ name: "Drawing", key: "sk-issued-once" });
    let groupBody: unknown;
    let keyBody: unknown;
    server.use(
      http.get(endpoint, () => HttpResponse.json({
        ...empty,
        groups: groupBody ? [{ ...group, keyCount: keyBody ? 1 : 0 }] : [],
        keys: keyBody ? [{ ...inherited, name: createdKey.name, imagesOnly: true }] : [],
        totalKeys: keyBody ? 1 : 0,
      })),
      http.get("/api/account-groups/", () => HttpResponse.json([createdGroup])),
      http.post("/api/account-groups/", async ({ request }) => {
        groupBody = await request.json();
        return HttpResponse.json(createdGroup);
      }),
      http.post("/api/api-keys/", async ({ request }) => {
        keyBody = await request.json();
        return HttpResponse.json(createdKey);
      }),
    );
    const { queryClient } = renderWithProviders(<ImagesPage />);
    await screen.findByText(/No image-only groups/);
    await user.click(screen.getByRole("button", { name: "Create group" }));
    const groupDialog = await screen.findByRole("dialog", { name: "Create account group" });
    expect(within(groupDialog).getByRole("switch", { name: "Images only" })).toBeChecked();
    await user.type(within(groupDialog).getByLabelText("Name"), group.name);
    await user.click(within(groupDialog).getByRole("button", { name: "Create" }));
    await user.click(await screen.findByRole("button", { name: "Create key for Studio" }));
    expect(groupBody).toMatchObject({ name: group.name, imagesOnly: true });

    const keyDialog = await screen.findByRole("dialog", { name: "Create API key" });
    expect(within(keyDialog).getByRole("switch", { name: "Images only" })).toBeChecked();
    await waitFor(() => expect(within(keyDialog).getByRole("combobox", { name: "Group" })).toHaveTextContent("Studio"));
    await user.type(within(keyDialog).getByLabelText("Name"), createdKey.name);
    await user.click(within(keyDialog).getByRole("button", { name: "Create" }));
    expect(await screen.findByText(createdKey.key)).toBeInTheDocument();
    expect(keyBody).toMatchObject({ name: createdKey.name, groupId: group.id, imagesOnly: true });
    await user.keyboard("{Escape}");
    const keys = await screen.findByRole("table", { name: "Keys" });
    expect(within(keys).getByText("Images only")).toBeInTheDocument();
    expect(screen.queryByText(createdKey.key)).not.toBeInTheDocument();
    await waitFor(() => {
      const results = queryClient.getMutationCache().getAll().map((mutation) => mutation.state.data);
      expect(results).not.toContainEqual(expect.objectContaining({ key: createdKey.key }));
    });

    await user.click(screen.getByRole("button", { name: "Create key" }));
    const next = await screen.findByRole("dialog", { name: "Create API key" });
    expect(within(next).getByRole("switch", { name: "Images only" })).toBeChecked();
    expect(within(next).getByRole("combobox", { name: "Group" })).toHaveTextContent("No group");
    expect(screen.queryByText(createdKey.key)).not.toBeInTheDocument();
  });
});
