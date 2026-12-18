import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { connectionFixture } from "./connection-fixture";
import { ProviderTask } from "./ProviderTasks";
import { SetupContext } from "./setup-context";
import { initialState, type Action } from "./state";

describe("GC AI guided setup", () => {
  it("explains admin enablement, confidential DCR, and safe verification", () => {
    const dispatch = vi.fn<(action: Action) => void>();
    render(
      <SetupContext
        value={{
          s: { ...initialState("gc-ai"), step: "access", saved: true },
          dispatch,
          live: connectionFixture(dispatch),
        }}
      >
        <ProviderTask serverName="GC AI" />
      </SetupContext>,
    );

    expect(
      screen.getByText(/confidential dynamic client registration/i),
    ).toBeDefined();
    expect(screen.getByText(/requires a paid plan/i)).toBeDefined();
    expect(screen.getByText(/upgrade page/i)).toBeDefined();
    expect(screen.getByText(/Settings → API/i)).toBeDefined();
    expect(screen.getByText(/List my GC AI projects/i)).toBeDefined();
    expect(screen.getByText(/get_projects/i)).toBeDefined();
    expect(screen.getByText(/only discovers the tools/i)).toBeDefined();
    expect(screen.getByText(/does not run GC AI tools/i)).toBeDefined();
  });
});
