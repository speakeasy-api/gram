import { CreateRemoteSessionClientFormTokenEndpointAuthMethod as AuthMethod } from "@gram/client/models/components/createremotesessionclientform.js";
import { TooltipProvider } from "@/components/ui/Tooltip";
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  ClientCredentialsFields,
  ClientAssertionAudienceField,
  EndpointsFields,
} from "./IssuerFormFields";

vi.mock(
  "@gram/client/react-query/newRemoteSessionClientCallbackUrl.js",
  () => ({
    useNewRemoteSessionClientCallbackUrl: () => ({
      data: {
        callbackUrl: "https://new.example.com/mcp/remote_login_callback",
      },
    }),
  }),
);

afterEach(cleanup);

function renderFields(method: AuthMethod, callbackURL?: string): void {
  render(
    <TooltipProvider>
      <ClientCredentialsFields
        clientId="client-1"
        clientSecret=""
        tokenEndpointAuthMethod={method}
        callbackURL={callbackURL}
        allowPrivateKeyJwt
        onClientIdChange={vi.fn<(value: string) => void>()}
        onClientSecretChange={vi.fn<(value: string) => void>()}
        onTokenEndpointAuthMethodChange={vi.fn<
          (value: AuthMethod | "") => void
        >()}
      />
    </TooltipProvider>,
  );
}

describe("ClientCredentialsFields", () => {
  it("hides the secret input for private_key_jwt without suggesting its deletion", () => {
    renderFields(AuthMethod.PrivateKeyJwt);

    expect(screen.queryByText("Client Secret (optional)")).toBeNull();
    expect(
      screen.getByText(/existing client secret is retained but not used/),
    ).toBeTruthy();
  });

  it("shows the secret input for secret-based authentication", () => {
    renderFields(AuthMethod.ClientSecretBasic);

    expect(screen.getByText("Client Secret (optional)")).toBeTruthy();
  });

  it("shows the redirect URI a new client will register", () => {
    renderFields(AuthMethod.ClientSecretBasic);

    expect(
      screen.getByText("https://new.example.com/mcp/remote_login_callback"),
    ).toBeTruthy();
  });

  it("shows the redirect URI an existing client registered", () => {
    renderFields(
      AuthMethod.ClientSecretBasic,
      "https://pinned.example.com/mcp/remote_login_callback",
    );

    expect(
      screen.getByText("https://pinned.example.com/mcp/remote_login_callback"),
    ).toBeTruthy();
  });
});

it("shows unsupported assertion audiences instead of an empty select", () => {
  render(
    <ClientAssertionAudienceField
      value="future_audience"
      onChange={vi.fn<(value: string) => void>()}
      disabled
    />,
  );
  expect(screen.getByRole("combobox").textContent).toContain(
    "Unsupported audience format",
  );
  expect(screen.getByRole("combobox")).toHaveProperty("disabled", true);
});

it("shows an unsupported method instead of the default in credential fields", () => {
  render(
    <TooltipProvider>
      <ClientCredentialsFields
        clientId="synthetic-client"
        clientSecret=""
        tokenEndpointAuthMethod=""
        unsupportedAuthMethod
        onClientIdChange={vi.fn<(value: string) => void>()}
        onClientSecretChange={vi.fn<(value: string) => void>()}
        onTokenEndpointAuthMethodChange={vi.fn<
          (method: AuthMethod | "") => void
        >()}
      />
    </TooltipProvider>,
  );
  expect(screen.getByText("Unsupported authentication method")).toBeTruthy();
  expect(screen.queryByText("client_secret_basic (default)")).toBeNull();
  expect(screen.queryByRole("combobox")).toBeNull();
});

describe("EndpointsFields", () => {
  function renderEndpoints(
    state: Partial<Parameters<typeof EndpointsFields>[0]>,
  ) {
    render(
      <EndpointsFields
        authorizationEndpoint="https://idp.example.com/authorize"
        tokenEndpoint="https://idp.example.com/token"
        registrationEndpoint=""
        jwksUri=""
        checking={false}
        fromMetadata={false}
        problem={null}
        onAuthorizationEndpointChange={vi.fn<(value: string) => void>()}
        onTokenEndpointChange={vi.fn<(value: string) => void>()}
        onRegistrationEndpointChange={vi.fn<(value: string) => void>()}
        onJwksUriChange={vi.fn<(value: string) => void>()}
        {...state}
      />,
    );
  }

  it("is disabled when the endpoints come from the issuer", () => {
    renderEndpoints({ fromMetadata: true });
    expect(screen.getByLabelText("Token endpoint")).toHaveProperty(
      "disabled",
      true,
    );
    expect(screen.getByText(/kept up to date automatically/)).toBeTruthy();
  });

  it("is editable and says why when they could not be read", () => {
    const onRetry = vi.fn<() => void>();
    renderEndpoints({ problem: "Not found.", onRetry });
    expect(screen.getByLabelText("Token endpoint")).toHaveProperty(
      "disabled",
      false,
    );
    expect(screen.getByText("Not found.")).toBeTruthy();
    screen.getByRole("button", { name: "Try again" }).click();
    expect(onRetry).toHaveBeenCalled();
  });
});
