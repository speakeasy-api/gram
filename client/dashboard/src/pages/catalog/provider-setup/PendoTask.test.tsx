import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useReducer } from "react";
import { describe, expect, it } from "vitest";
import { connectionFixture } from "./connection-fixture";
import { ProviderTask } from "./ProviderTasks";
import { SetupContext } from "./setup-context";
import { initialState, reduce } from "./state";

function PendoFixture({ step }: { step: "region" | "access" }) {
  const [s, dispatch] = useReducer(reduce, {
    ...initialState("pendo"),
    step,
  });
  return (
    <SetupContext value={{ s, dispatch, live: connectionFixture(dispatch) }}>
      <ProviderTask serverName="Pendo" />
    </SetupContext>
  );
}

describe("Pendo guided setup", () => {
  it("selects each documented region and shows its endpoint", async () => {
    const user = userEvent.setup();
    render(<PendoFixture step="region" />);

    await user.click(screen.getByRole("radio", { name: /EU/ }));
    expect(
      screen.getByText(/https:\/\/app\.eu\.pendo\.io\/mcp\/v0\/shttp/),
    ).toBeDefined();
    expect(
      screen.getByRole("radio", { name: /EU/ }).getAttribute("data-state"),
    ).toBe("checked");
  });

  it("keeps Pendo read-only and explains non-mutating verification", () => {
    render(<PendoFixture step="access" />);

    expect(screen.getByText(/read-only tools/)).toBeDefined();
    expect(screen.getAllByText(/write tools/)).toHaveLength(2);
    expect(
      screen.getByText(/Client ID Metadata Document \(CIMD\)/),
    ).toBeDefined();
    expect(screen.getByText(/without invoking any tool/)).toBeDefined();
  });
});
