import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { connectionFixture } from "./connection-fixture";
import { ProviderTask } from "./ProviderTasks";
import { SetupContext } from "./setup-context";
import { initialState, type Action } from "./state";

describe("Airtable guided setup", () => {
  it("shows the DCR client ID and keeps allowlisting separate from data access", () => {
    const dispatch = vi.fn<(action: Action) => void>();
    render(
      <SetupContext
        value={{
          s: { ...initialState("airtable"), step: "access", saved: true },
          dispatch,
          live: connectionFixture(dispatch, {
            savedClientId: "airtable-client-id",
          }),
        }}
      >
        <ProviderTask serverName="Airtable" />
      </SetupContext>,
    );

    expect(screen.getByDisplayValue("airtable-client-id")).toBeDefined();
    expect(
      screen.getByText(/do not need to create an OAuth app/i),
    ).toBeDefined();
    const accessNote = screen.getByText(
      /does not grant access to Airtable data/i,
    );
    expect(accessNote.textContent).toMatch(
      /Third-party integrations.*selected resources/i,
    );
    expect(screen.getByText(/New credentials.*use DCR/i)).toBeDefined();
  });
});
