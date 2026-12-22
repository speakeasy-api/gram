// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
import {
  ProxyRegistrationError,
  proxyRegisterOutboundClient,
  type AuthedFetch,
} from "@/lib/proxyRegisterOutboundClient";

function jsonResponse(body: unknown, init?: ResponseInit): Response {
  return new Response(JSON.stringify(body), {
    headers: { "Content-Type": "application/json" },
    ...init,
  });
}

describe("proxyRegisterOutboundClient", () => {
  it("returns the registered client on success", async () => {
    const authedFetch: AuthedFetch = vi.fn(async () =>
      jsonResponse({
        client_id: "abc",
        client_secret: "shh",
        token_endpoint_auth_method: "client_secret_basic",
        client_id_issued_at: "2026-06-10T22:27:12Z",
        client_secret_expires_at: "2026-09-08T22:27:12Z",
      }),
    );

    const result = await proxyRegisterOutboundClient(authedFetch, {
      registrationEndpoint: "https://idp.example/register",
    });

    expect(result).toEqual({
      clientId: "abc",
      clientSecret: "shh",
      tokenEndpointAuthMethod: "client_secret_basic",
      clientIdIssuedAt: "2026-06-10T22:27:12Z",
      clientSecretExpiresAt: "2026-09-08T22:27:12Z",
    });
  });

  it("reports no stamps when the issuer reports none", async () => {
    const authedFetch: AuthedFetch = vi.fn(async () =>
      jsonResponse({
        client_id: "abc",
        token_endpoint_auth_method: "none",
      }),
    );

    const result = await proxyRegisterOutboundClient(authedFetch, {
      registrationEndpoint: "https://idp.example/register",
    });

    expect(result).toEqual({
      clientId: "abc",
      clientSecret: "",
      tokenEndpointAuthMethod: "none",
      clientIdIssuedAt: null,
      clientSecretExpiresAt: null,
    });
  });

  it("selects the saved project issuer without sending its secrets", async () => {
    const authedFetch: AuthedFetch = vi.fn(async () =>
      jsonResponse({ client_id: "abc" }),
    );
    const registrationEndpoint = "https://idp.example/register";
    await proxyRegisterOutboundClient(authedFetch, {
      registrationEndpoint,
      remoteSessionIssuerId: "issuer-1",
      projectSlug: "project-one",
    });

    const [, init] = vi.mocked(authedFetch).mock.calls[0]!;
    if (typeof init.body !== "string") {
      throw new Error("expected a JSON request body");
    }
    expect(JSON.parse(init.body)).toEqual({
      registration_endpoint: registrationEndpoint,
      remote_session_issuer_id: "issuer-1",
    });
    expect(init.headers).toMatchObject({ "gram-project": "project-one" });
  });

  it("forwards the issuer tunnel binding for registration", async () => {
    const authedFetch: AuthedFetch = vi.fn(async () =>
      jsonResponse({ client_id: "abc" }),
    );

    await proxyRegisterOutboundClient(authedFetch, {
      registrationEndpoint: "https://idp.example/register",
      remoteSessionIssuerId: "issuer-1",
      tunneledMcpServerId: "019c001e-b43d-7000-8000-000000000001",
      projectSlug: "private-network",
    });

    const call = vi.mocked(authedFetch).mock.calls[0];
    expect(call).toBeDefined();
    const [, init] = call!;
    if (typeof init.body !== "string") {
      throw new Error("expected a JSON request body");
    }
    expect(JSON.parse(init.body)).toEqual({
      registration_endpoint: "https://idp.example/register",
      tunneled_mcp_server_id: "019c001e-b43d-7000-8000-000000000001",
    });
    expect(init.headers).toMatchObject({
      "gram-project": "private-network",
    });
  });

  it("surfaces the passed-through upstream message on a 4xx", async () => {
    const authedFetch: AuthedFetch = vi.fn(async () =>
      jsonResponse(
        {
          Message:
            "identity provider rejected the client registration: invalid_client_metadata: redirect_uris must be loopback",
          Name: "bad_request",
        },
        { status: 400 },
      ),
    );

    const result = proxyRegisterOutboundClient(authedFetch, {
      registrationEndpoint: "https://idp.example/register",
    });

    await expect(result).rejects.toBeInstanceOf(ProxyRegistrationError);
    await expect(result).rejects.toMatchObject({
      title: "Registration failed (HTTP 400)",
      message:
        "identity provider rejected the client registration: invalid_client_metadata: redirect_uris must be loopback",
    });
  });

  it("falls back to error_description when no message field is present", async () => {
    const authedFetch: AuthedFetch = vi.fn(async () =>
      jsonResponse(
        { error: "invalid_scope", error_description: "scope not supported" },
        { status: 400 },
      ),
    );

    await expect(
      proxyRegisterOutboundClient(authedFetch, {
        registrationEndpoint: "https://idp.example/register",
      }),
    ).rejects.toThrow("scope not supported");
  });

  it("preserves the status fallback when no details are returned", async () => {
    const authedFetch: AuthedFetch = vi.fn(
      async () => new Response("gateway boom", { status: 502 }),
    );

    const result = proxyRegisterOutboundClient(authedFetch, {
      registrationEndpoint: "https://idp.example/register",
    });

    await expect(result).rejects.toMatchObject({
      title: "Registration failed (HTTP 502)",
      message: "Registration failed (HTTP 502)",
    });
  });
});
