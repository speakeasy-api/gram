import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { connectionFixture } from "./connection-fixture";
import { ProviderTask } from "./ProviderTasks";
import { SetupContext } from "./setup-context";
import { initialState, type Action } from "./state";

const callback = vi.hoisted(() => ({
  data: { callbackUrl: "https://speakeasy.example/oauth/callback" },
  isError: false,
  refetch: vi.fn(),
}));

vi.mock(
  "@gram/client/react-query/newRemoteSessionClientCallbackUrl.js",
  () => ({ useNewRemoteSessionClientCallbackUrl: () => callback }),
);

afterEach(cleanup);

function Fixture({ step }: { step: string }): JSX.Element {
  const s = { ...initialState("compute-engine"), step };
  const dispatch = vi.fn<(action: Action) => void>();
  return (
    <SetupContext value={{ s, dispatch, live: connectionFixture(dispatch) }}>
      <ProviderTask serverName="Compute Engine" />
    </SetupContext>
  );
}

describe("Google Compute Engine guided setup", () => {
  it("explains API enablement and operation-appropriate IAM access", () => {
    render(<Fixture step="access" />);
    expect(screen.getByRole("link", { name: "Verify billing" })).toBeDefined();
    expect(
      screen.getByRole("link", { name: "Open Compute Engine API" }),
    ).toBeDefined();
    expect(
      screen.getByDisplayValue("https://compute.googleapis.com/mcp"),
    ).toBeDefined();
    expect(screen.getByText("MCP Tool User")).toBeDefined();
    expect(
      screen.getByText(/least-privileged Compute Engine IAM roles/),
    ).toBeDefined();
    expect(screen.getByText(/Compute Viewer/)).toBeDefined();
    expect(screen.getByText(/effective IAM permissions/)).toBeDefined();
    expect(screen.getByText(/management OAuth scope/)).toBeDefined();
    expect(screen.getByText(/Service Account User role/)).toBeDefined();
    expect(
      screen.getByRole("link", { name: /Compute Engine IAM guidance/ }),
    ).toBeDefined();
  });

  it("shows the exact scope and Google consent requirements", () => {
    render(<Fixture step="consent" />);
    expect(
      screen.getByDisplayValue("https://www.googleapis.com/auth/compute"),
    ).toBeDefined();
    expect(screen.getByText("Compute Engine API")).toBeDefined();
    expect(
      screen.getByText(/Testing authorizations expire after seven days/),
    ).toBeDefined();
    expect(screen.getByText(/Publish app/)).toBeDefined();
  });

  it("uses the generated callback URL for a Web application client", () => {
    render(<Fixture step="app" />);
    expect(
      screen.getByDisplayValue("https://speakeasy.example/oauth/callback"),
    ).toBeDefined();
    expect(screen.getByText("Web application")).toBeDefined();
  });

  it("collects both Google OAuth credentials with the Compute scope", () => {
    render(<Fixture step="credentials" />);
    expect(screen.getByLabelText("Client ID")).toBeDefined();
    expect(screen.getByLabelText("Client Secret")).toBeDefined();
    expect(
      screen.getByDisplayValue("https://www.googleapis.com/auth/compute"),
    ).toBeDefined();
  });
});
