import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { SubstitutedModels, SubstitutedModelsMark } from "@/features/accounts/components/substituted-models";
import { useDateDisplayFormatStore } from "@/hooks/use-date-format";
import { renderWithProviders } from "@/test/utils";
import { formatDateTimeInline } from "@/utils/formatters";

const models = [
  { model: "gpt-6.2-sol", since: "2026-12-24T14:06:00Z", checkedAt: "2026-12-24T16:00:00Z" },
  { model: "gpt-6.3-astra", since: "2026-12-23T10:00:00Z", checkedAt: "2026-12-24T17:30:00Z" },
];

describe("substituted models", () => {
  it("marks the account and explains since when each model is weaker", () => {
    useDateDisplayFormatStore.setState({ dateDisplayFormat: "iso8601" });
    renderWithProviders(
      <>
        <SubstitutedModelsMark models={models} />
        <SubstitutedModels models={models} />
      </>,
    );
    expect(screen.getByTestId("substituted-models-mark")).toHaveTextContent("Weaker model:gpt-6.2-solgpt-6.3-astra");
    const details = screen.getByRole("region", { name: "Weaker model from ChatGPT" });
    for (const entry of models) {
      expect(within(details).getByText(entry.model).parentElement).toHaveTextContent(
        `since ${formatDateTimeInline(entry.since, "iso8601")}, last seen ${formatDateTimeInline(entry.checkedAt, "iso8601")}`,
      );
    }
  });

  it("shows nothing for an account with the real models", () => {
    renderWithProviders(
      <>
        <SubstitutedModelsMark models={[]} />
        <SubstitutedModels models={[]} />
      </>,
    );
    expect(screen.queryByTestId("substituted-models-mark")).not.toBeInTheDocument();
    expect(screen.queryByRole("region")).not.toBeInTheDocument();
  });
});
