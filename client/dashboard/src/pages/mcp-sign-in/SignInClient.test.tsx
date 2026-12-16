import { GramCore } from "@gram/client/core.js";
import { HTTPClient, type Fetcher } from "@gram/client/lib/http.js";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import { GramProvider } from "@gram/client/react-query/_context.js";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { SignInClient } from "./SignInClient";

vi.mock("@/components/ui/CopyButton", () => ({
  CopyButton: ({ text }: { text: string }) => (
    <button aria-label="Copy redirect URI" value={text} />
  ),
}));
vi.mock("@/lib/authorization-servers/components/ProviderLink", () => ({
  IssuerLink: () => <span>Provider</span>,
}));
const config = vi.hoisted(() => ({ jwksUri: "https://idp.example/keys" }));
vi.mock("@gram/client/react-query/organizationRemoteSessionIssuer.js", () => ({
  useOrganizationRemoteSessionIssuer: () => ({
    data: {
      id: "provider",
      organizationId: "",
      projectId: "",
      jwksUri: config.jwksUri,
      scopeOverride: ["openid", "email"],
      tokenEndpointAuthMethodsSupported: [],
    },
  }),
}));
vi.mock("./useAllRemoteSessionClients", () => ({
  useAllRemoteSessionClients: () => ({
    isSuccess: true,
    clients: [
      { id: "manual", tokenEndpointAuthMethod: "client_secret_basic" },
      { id: "expired", clientSecretExpiresAt: new Date(0) },
      { id: "managed", identityProviderConnectionId: "connection" },
      {
        id: "signed",
        tokenEndpointAuthMethod: "private_key_jwt",
        jsonWebKeySetId: "keys",
        tokenEndpointAuthAudienceFormat: "token_endpoint",
      },
      { id: "other", organizationId: "other" },
      { id: "wrong", remoteSessionIssuerId: "wrong" },
      { id: "project", projectId: "project" },
      { id: "workload", credentialOwner: "self" },
      { id: "public", tokenEndpointAuthMethod: "none" },
      { id: "missing", scope: ["email"] },
      { id: "no-keys", tokenEndpointAuthMethod: "private_key_jwt" },
    ].map((item) => ({
      clientId: item.id,
      federatedCallbackUrl: `https://api.example/mcp/idp_callback/${item.id}`,
      organizationId: "org",
      projectId: "",
      remoteSessionIssuerId: "provider",
      credentialOwner: "subject",
      scope: ["openid", "email"],
      ...item,
    })),
  }),
}));
afterEach(() => {
  cleanup();
  config.jwksUri = "https://idp.example/keys";
});

function show(
  linked?: string,
  status = "unknown",
  observations: object[] = [],
) {
  const requests: string[] = [];
  const bodies: unknown[] = [];
  const fetcher: Fetcher = async (input) => {
    const request = new Request(input);
    requests.push(new URL(request.url).pathname);
    if (request.url.includes("getDelegationStatus") && status !== "error")
      return Response.json({
        status,
        observations,
        window_start: "2026-01-01T00:00:00Z",
      });
    if (request.method !== "GET") bodies.push(await request.json());
    return Response.json(
      { message: "private provider response" },
      { status: 404 },
    );
  };
  const sdk = new GramCore({
    serverURL: "https://api.example",
    httpClient: new HTTPClient({ fetcher }),
    retryConfig: { strategy: "none" },
  });
  const issuer = {
    id: "issuer",
    organizationId: "org",
    trustedRemoteSessionClientId: linked,
  } as UserSessionIssuer;
  render(
    <QueryClientProvider client={new QueryClient()}>
      <GramProvider client={sdk}>
        <SignInClient issuer={issuer} providerId="provider" />
      </GramProvider>
    </QueryClientProvider>,
  );
  return { requests, bodies };
}

it("only offers eligible registrations and submits an explicit choice to the organization API", async () => {
  const { requests, bodies } = show();
  expect(screen.getAllByRole("option").map((o) => o.textContent)).toEqual([
    "Choose a registration",
    "manual",
    "signed",
  ]);
  expect(requests).toEqual([]);
  fireEvent.change(screen.getByRole("combobox", { name: "Sign-in client" }), {
    target: { value: "signed" },
  });
  expect(
    screen.getByText(/Provider authentication methods are unknown/),
  ).toBeTruthy();
  expect(
    screen.getByText(/private_key_jwt · assertion audience: token_endpoint/),
  ).toBeTruthy();
  expect(
    screen.getByText("https://api.example/mcp/idp_callback/signed"),
  ).toBeTruthy();
  await waitFor(() =>
    expect(
      (screen.getByRole("button", { name: "Link client" }) as HTMLButtonElement)
        .disabled,
    ).toBe(false),
  );
  fireEvent.click(screen.getByText("Link client"));
  await screen.findByRole("alert");
  expect(requests).toEqual([
    "/rpc/organizationRemoteSessionClients.getDelegationStatus",
    "/rpc/organizationUserSessionIssuers.update",
  ]);
  expect(bodies).toEqual([
    {
      id: "issuer",
      expected_trusted_remote_session_issuer_id: "provider",
      expected_trusted_remote_session_client_id: "",
      trusted_remote_session_client_id: "signed",
    },
  ]);
  expect(screen.queryByText(/private provider response/)).toBeNull();
});

it("reloads only observations and explicitly confirms unlinking", async () => {
  const { requests, bodies } = show("manual");
  expect(screen.getByRole("status").textContent).toContain("Loading");
  await screen.findByText("Not yet observed");
  expect(screen.getByText(/client_secret_basic/)).toBeTruthy();
  fireEvent.click(screen.getByText("Reload status"));
  await waitFor(() => expect(requests).toHaveLength(2));
  expect(requests).toEqual(
    Array(2).fill("/rpc/organizationRemoteSessionClients.getDelegationStatus"),
  );
  fireEvent.click(screen.getByText("Unlink client"));
  expect(screen.getByText(/disables federated browser sign-in/)).toBeTruthy();
  expect(bodies).toEqual([]);
  fireEvent.click(screen.getByText("Confirm unlink"));
  await waitFor(() =>
    expect(bodies).toEqual([
      {
        id: "issuer",
        expected_trusted_remote_session_issuer_id: "provider",
        expected_trusted_remote_session_client_id: "manual",
        trusted_remote_session_client_id: "",
      },
    ]),
  );
});

it("separates acquisition and renewal in mixed observations", async () => {
  const stamp = "2026-01-15T12:00:00Z";
  show("manual", "observed", [
    {
      status: "durable_credential_present",
      count: 2,
      last_credential_obtained_at: stamp,
      last_refresh_succeeded_at: stamp,
      last_observed_at: stamp,
    },
    { status: "refused", count: 1 },
    { status: "temporary_failure", count: 1 },
    { status: "reauthentication_required", count: 1 },
    { status: "offline_not_requested", count: 1 },
    { status: "offline_unsupported", count: 1 },
  ]);
  await screen.findByText(/mixed outcomes/);
  for (const label of [
    /2 · Refresh credential obtained/,
    /Last successful refresh exchange/,
    /Last observed/,
    /requested but not issued/,
    /Temporary failure/,
    /Reconnect required/,
    /not requested/,
    /unsupported/,
  ])
    expect(screen.getByText(label)).toBeTruthy();
});

it.each([
  ["error", /Could not load delegation/],
  ["configuration_failure", /Current configuration invalid/],
  ["observed", /No successful refresh exchange observed/],
] as const)("renders %s without implying renewal", async (status, label) => {
  show(
    "manual",
    status,
    status === "observed"
      ? [{ status: "durable_credential_present", count: 1 }]
      : [],
  );
  await screen.findByText(label);
  expect(screen.queryByText(/private provider response/)).toBeNull();
});

it("does not link a candidate when the stored credentials or signing keys are unusable", async () => {
  const { requests } = show(undefined, "configuration_failure");
  fireEvent.change(screen.getByRole("combobox"), {
    target: { value: "signed" },
  });
  await screen.findByText(/Cannot confirm this registration/);
  fireEvent.click(screen.getByText("Link client"));
  expect(requests).toEqual([
    "/rpc/organizationRemoteSessionClients.getDelegationStatus",
  ]);
});

it("requires separate confirmation to turn off trust without a stored JWKS URI", async () => {
  config.jwksUri = "";
  const { bodies } = show("manual");
  await screen.findByText("Not yet observed");
  expect(screen.getByText(/Configure a JWKS URI/)).toBeTruthy();
  fireEvent.click(screen.getByText("Unlink and turn off EMA"));
  expect(bodies).toEqual([]);
  fireEvent.click(screen.getByText("Confirm unlink and turn off EMA"));
  await waitFor(() =>
    expect(bodies).toEqual([
      {
        id: "issuer",
        expected_trusted_remote_session_issuer_id: "provider",
        expected_trusted_remote_session_client_id: "manual",
        trusted_remote_session_client_id: "",
        trusted_remote_session_issuer_id: "",
      },
    ]),
  );
});
