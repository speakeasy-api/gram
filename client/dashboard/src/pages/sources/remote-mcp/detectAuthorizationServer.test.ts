// @vitest-environment node
import type { Gram } from "@gram/client";
import type { RemoteSessionIssuer } from "@gram/client/models/components/remotesessionissuer.js";
import type { RemoteSessionIssuerDraft } from "@gram/client/models/components/remotesessionissuerdraft.js";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { detectAuthorizationServer } from "./detectAuthorizationServer";

const mocks = vi.hoisted(() => ({
  discover: vi.fn(),
  fetchMetadata: vi.fn(),
  get: vi.fn(),
  refreshMetadata: vi.fn(),
}));

const client = {
  remoteMcp: {
    discoverProtectedResourceMetadata: mocks.discover,
  },
  remoteSessionIssuers: {
    fetchMetadata: mocks.fetchMetadata,
    get: mocks.get,
    refreshMetadata: mocks.refreshMetadata,
  },
} as unknown as Gram; // brand-ok: SDK class name

const issuer = (
  url: string,
  registrationEndpoint?: string,
): RemoteSessionIssuer =>
  ({
    id: `issuer-${url}`,
    issuer: url,
    authorizationEndpoint: `${url}/authorize`,
    tokenEndpoint: `${url}/token`,
    registrationEndpoint,
  }) as RemoteSessionIssuer;

const draft = (
  url: string,
  registrationEndpoint?: string,
): RemoteSessionIssuerDraft =>
  ({
    issuer: url,
    authorizationEndpoint: `${url}/authorize`,
    tokenEndpoint: `${url}/token`,
    registrationEndpoint,
  }) as RemoteSessionIssuerDraft;

const notFound = () =>
  Object.assign(new Error("not found"), { statusCode: 404 });

beforeEach(() => {
  vi.clearAllMocks();
});

describe("detectAuthorizationServer capability requirements", () => {
  it("refreshes and persists stale existing metadata when DCR is required", async () => {
    const url = "https://auth.example.com";
    const saved = issuer(url);
    const refreshed = issuer(url, `${url}/register`);
    mocks.discover.mockResolvedValue({
      available: true,
      metadata: { authorizationServers: [url] },
    });
    mocks.get.mockResolvedValue(saved);
    mocks.refreshMetadata.mockResolvedValue({
      issuer: refreshed,
      discoveryWarnings: [],
    });

    await expect(
      detectAuthorizationServer(client, "remote-1", {
        requireRegistrationEndpoint: true,
      }),
    ).resolves.toEqual({ kind: "existing", issuer: refreshed });
    expect(mocks.refreshMetadata).toHaveBeenCalledWith(
      { riskIDRequestBody: { id: saved.id } },
      undefined,
      {},
    );
    expect(mocks.fetchMetadata).not.toHaveBeenCalled();
  });

  it("skips an issuer without DCR and tries the next advertised issuer", async () => {
    const first = "https://first.example.com";
    const second = "https://second.example.com";
    const selected = draft(second, `${second}/register`);
    mocks.discover.mockResolvedValue({
      available: true,
      metadata: { authorizationServers: [first, second] },
    });
    mocks.get.mockRejectedValue(notFound());
    mocks.fetchMetadata.mockImplementation(
      async ({ fetchIssuerMetadataRequestBody: { issuer: url } }) =>
        url === first ? draft(first) : selected,
    );

    await expect(
      detectAuthorizationServer(client, "remote-1", {
        requireRegistrationEndpoint: true,
      }),
    ).resolves.toEqual({ kind: "new", draft: selected });
    expect(mocks.fetchMetadata).toHaveBeenCalledTimes(2);
  });

  it("keeps the generic first-usable issuer behavior", async () => {
    const first = "https://first.example.com";
    const second = "https://second.example.com";
    const saved = issuer(first);
    mocks.discover.mockResolvedValue({
      available: true,
      metadata: { authorizationServers: [first, second] },
    });
    mocks.get.mockResolvedValue(saved);

    await expect(
      detectAuthorizationServer(client, "remote-1"),
    ).resolves.toEqual({ kind: "existing", issuer: saved });
    expect(mocks.get).toHaveBeenCalledTimes(1);
    expect(mocks.refreshMetadata).not.toHaveBeenCalled();
    expect(mocks.fetchMetadata).not.toHaveBeenCalled();
  });
});
