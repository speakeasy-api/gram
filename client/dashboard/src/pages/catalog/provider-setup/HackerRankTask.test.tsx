import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { connectionFixture } from "./connection-fixture";
import { ProviderTask } from "./ProviderTasks";
import { SetupContext } from "./setup-context";
import { initialState, type Action } from "./state";

describe("HackerRank guided setup", () => {
  it("explains eligibility, DCR, and safe tool discovery", () => {
    const dispatch = vi.fn<(action: Action) => void>();
    render(
      <SetupContext
        value={{
          s: { ...initialState("hackerrank"), step: "access" },
          dispatch,
          live: connectionFixture(dispatch),
        }}
      >
        <ProviderTask serverName="HackerRank" />
      </SetupContext>,
    );

    expect(screen.getByText(/limited availability/i)).toBeDefined();
    expect(screen.getByText(/account manager confirms/i)).toBeDefined();
    expect(screen.getByText(/self-service subscription plans/i)).toBeDefined();
    expect(screen.getByText(/dynamic client registration/i)).toBeDefined();
    expect(screen.getByText(/without running them/i)).toBeDefined();
    expect(screen.getByText(/Review those tools/i)).toBeDefined();
    expect(screen.queryByText(/read-only access/i)).toBeNull();
  });
});
