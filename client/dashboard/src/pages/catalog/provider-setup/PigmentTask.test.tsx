import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { connectionFixture } from "./connection-fixture";
import { ProviderTask } from "./ProviderTasks";
import { SetupContext } from "./setup-context";
import { initialState, type Action, type State } from "./state";

const callback = "https://app.speakeasy.com/remote-session/callback";
vi.mock(
  "@gram/client/react-query/newRemoteSessionClientCallbackUrl.js",
  () => ({
    useNewRemoteSessionClientCallbackUrl: () => ({
      data: { callbackUrl: callback },
      isError: false,
      refetch: vi.fn(),
    }),
  }),
);

function renderTask(step: string, override: Partial<State> = {}) {
  const dispatch = vi.fn<(action: Action) => void>();
  render(
    <SetupContext
      value={{
        s: { ...initialState("pigment"), ...override, step },
        dispatch,
        live: connectionFixture(dispatch),
      }}
    >
      <ProviderTask serverName="Pigment" />
    </SetupContext>,
  );
  return dispatch;
}

describe("Pigment guided setup", () => {
  it("uses Pigment's official guide and administrator enablement steps", () => {
    renderTask("enable");
    expect(
      screen
        .getByRole("link", { name: "Open Pigment MCP documentation" })
        .getAttribute("href"),
    ).toBe("https://kb.pigment.com/docs/mcp-server-1");
    expect(screen.getByText(/Security Administrator/)).toBeDefined();
    expect(screen.getByText(/Settings → Integrations → MCP/)).toBeDefined();
  });

  it("collects the generated workspace URL", () => {
    renderTask("workspace");
    expect(screen.getByLabelText("Generated Pigment MCP URL")).toBeDefined();
    expect(screen.getByText(/unique MCP endpoint/)).toBeDefined();
  });

  it("returns to callback confirmation when the callback URL changes", () => {
    const initial = initialState("pigment");
    const dispatch = renderTask("test", {
      values: {
        ...initial.values,
        pigmentCallbackUrl: "https://old.example/callback",
        pigmentCallbackAllowed: "confirmed",
      },
    });

    expect(dispatch).toHaveBeenCalledWith({
      type: "field",
      field: "pigmentCallbackUrl",
      value: callback,
    });
    expect(dispatch).toHaveBeenCalledWith({ type: "goto", step: "client" });
  });

  it("shows the generated callback and requires allowlist confirmation", () => {
    renderTask("client");
    expect(screen.getByDisplayValue(callback)).toBeDefined();
    expect(
      screen.getByText(/before automatic OAuth registration/),
    ).toBeDefined();
    expect(screen.getByText("Callback URL added")).toBeDefined();
  });
});
