import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { initialState, type Action } from "./state";
import { SetupContext } from "./setup-context";
import { connectionFixture } from "./connection-fixture";
import { ProviderTask } from "./ProviderTasks";

describe("Omni setup task", () => {
  it("guides an Organization Admin through both required settings", () => {
    const dispatch = vi.fn<(action: Action) => void>();
    render(
      <SetupContext
        value={{
          s: { ...initialState("omni"), step: "access" },
          dispatch,
          live: connectionFixture(dispatch),
        }}
      >
        <ProviderTask serverName="Omni" />
      </SetupContext>,
    );

    expect(screen.getByText(/Settings → General/)).toBeTruthy();
    expect(screen.getByText(/Settings → AI → MCP/)).toBeTruthy();
    expect(
      screen.getByText(/Settings → AI → AI Settings → Features/),
    ).toBeTruthy();
    expect(screen.getByText(/Omni Agent/)).toBeTruthy();
    expect(screen.getByText(/multiple Omni organizations/)).toBeTruthy();
    expect(screen.getByText(/intended organization/)).toBeTruthy();
    expect(screen.getByText(/open Inspect/)).toBeTruthy();
    expect(screen.queryByText(/dynamic client registration/)).toBeNull();
    expect(
      screen
        .getByRole("link", { name: "Omni tool availability settings ↗" })
        .getAttribute("href"),
    ).toBe("https://docs.omni.co/ai/mcp/tools#tool-availability");
    expect(
      screen
        .getByRole("link", { name: "Open Omni MCP guide" })
        .getAttribute("href"),
    ).toBe("https://docs.omni.co/ai/mcp");
  });
});
