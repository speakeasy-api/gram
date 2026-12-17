import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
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

afterEach(() => {
  cleanup();
  callback.data.callbackUrl = "https://speakeasy.example/oauth/callback";
  callback.isError = false;
  callback.refetch.mockClear();
});

function Fixture({
  step,
  saved = false,
  callbackUrl,
}: {
  step: string;
  saved?: boolean;
  callbackUrl?: string;
}): JSX.Element {
  const s = { ...initialState("bigquery"), step, saved };
  const dispatch = vi.fn<(action: Action) => void>();
  return (
    <SetupContext
      value={{
        s,
        dispatch,
        live: connectionFixture(dispatch, { callbackUrl }),
      }}
    >
      <ProviderTask serverName="BigQuery" />
    </SetupContext>
  );
}

describe("Google BigQuery guided setup", () => {
  it("explains API and per-user IAM preparation", () => {
    render(<Fixture step="access" />);
    expect(
      screen.getByRole("link", { name: "Open BigQuery API" }),
    ).toBeDefined();
    expect(
      screen.getByDisplayValue("https://bigquery.googleapis.com/mcp"),
    ).toBeDefined();
    expect(screen.getByText("MCP Tool User")).toBeDefined();
    expect(screen.getByText("BigQuery Job User")).toBeDefined();
    expect(screen.getByText("BigQuery Data Viewer")).toBeDefined();
  });

  it("shows the exact BigQuery scope and Google audience requirements", () => {
    render(<Fixture step="consent" />);
    expect(
      screen.getByDisplayValue("https://www.googleapis.com/auth/bigquery"),
    ).toBeDefined();
    expect(
      screen.getByText(/cannot be removed after it is configured/),
    ).toBeDefined();
    expect(screen.getByText("Get Started")).toBeDefined();
    expect(
      screen.getByText(/Google Workspace or Cloud Identity/),
    ).toBeDefined();
    expect(
      screen.getByText(/Testing authorizations expire after seven days/),
    ).toBeDefined();
    expect(screen.getByText(/Publish app/)).toBeDefined();
    expect(screen.getByText(/sensitive-scope verification/)).toBeDefined();
  });

  it("uses the generated redirect URL to create a Web application client", () => {
    render(<Fixture step="app" />);
    expect(
      screen.getByDisplayValue("https://speakeasy.example/oauth/callback"),
    ).toBeDefined();
    expect(screen.getByText("Web application")).toBeDefined();
    expect(
      screen.getByText("Use this client for an AI-powered agent"),
    ).toBeDefined();
  });

  it("shows the new callback URI when replacing saved credentials", () => {
    render(
      <Fixture
        step="app"
        saved
        callbackUrl="https://old.example/oauth/callback"
      />,
    );
    expect(
      screen.getByDisplayValue("https://speakeasy.example/oauth/callback"),
    ).toBeDefined();
    expect(
      screen.queryByDisplayValue("https://old.example/oauth/callback"),
    ).toBeNull();
  });

  it("retries loading the redirect URL", async () => {
    callback.data.callbackUrl = "";
    callback.isError = true;
    const user = userEvent.setup();
    render(<Fixture step="app" />);
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(callback.refetch).toHaveBeenCalledOnce();
  });

  it("requires both Google OAuth client credentials", () => {
    render(<Fixture step="credentials" />);
    expect(screen.getByLabelText("Client ID")).toBeDefined();
    expect(screen.getByLabelText("Client Secret")).toBeDefined();
    expect(screen.getByText(/Google requires both values/)).toBeDefined();
    expect(
      screen.getByDisplayValue("https://www.googleapis.com/auth/bigquery"),
    ).toBeDefined();
  });
});
