import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  useAutomaticIssuerDiscovery,
  useIssuerDiscovery,
} from "./useIssuerDiscovery";

const sdk = vi.hoisted(() => ({
  remoteSessionIssuers: { fetchMetadata: vi.fn().mockResolvedValue({}) },
  organizationRemoteSessionIssuers: {
    fetchMetadata: vi.fn().mockResolvedValue({}),
  },
  adminRemoteSessions: {
    fetchGlobalIssuerMetadata: vi.fn().mockResolvedValue({}),
  },
}));
vi.mock("@/contexts/Sdk", () => ({ useSdkClient: () => sdk }));

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

it.each(["project", "organization", "platform"] as const)(
  "scopes draft metadata headers to tenant discovery (%s)",
  async (scope) => {
    const client = new QueryClient();
    const { result } = renderHook(() => useIssuerDiscovery(null, { scope }), {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    const issuer = "https://issuer.example";
    const staticHeaders = { "X-Workspace": "example" };
    act(() => result.current.runDiscover(issuer, staticHeaders));
    if (scope === "platform") {
      await waitFor(() =>
        expect(
          sdk.adminRemoteSessions.fetchGlobalIssuerMetadata,
        ).toHaveBeenCalledWith({
          fetchGlobalIssuerMetadataRequestBody: { issuer },
        }),
      );
      return;
    }
    const service =
      scope === "project"
        ? sdk.remoteSessionIssuers
        : sdk.organizationRemoteSessionIssuers;
    await waitFor(() =>
      expect(service.fetchMetadata).toHaveBeenCalledWith({
        fetchIssuerMetadataRequestBody: { issuer, staticHeaders },
      }),
    );
    act(() => result.current.runDiscover("https://other.example"));
    await waitFor(() =>
      expect(service.fetchMetadata).toHaveBeenLastCalledWith({
        fetchIssuerMetadataRequestBody: { issuer: "https://other.example" },
      }),
    );
  },
);

it("invalidates accepted and outstanding discovery after header edits at the same URL", async () => {
  const client = new QueryClient();
  const { result } = renderHook(() => useIssuerDiscovery(null), {
    wrapper: ({ children }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  const issuer = "https://issuer.example";
  const metadata = {
    authorizationEndpoint: `${issuer}/authorize`,
    tokenEndpoint: `${issuer}/token`,
    scopesSupported: ["read"],
  };
  const fetch = sdk.remoteSessionIssuers.fetchMetadata;
  fetch.mockResolvedValueOnce(metadata);
  act(() => result.current.setIssuerUrl(issuer));
  act(() => result.current.runDiscover(issuer, { "X-Access": "first" }));
  await waitFor(() => expect(result.current.discoveredSnapshot).not.toBeNull());
  act(() => result.current.invalidateHeaderDiscovery());
  expect(result.current.discoveredSnapshot).toBeNull();
  expect(result.current.tokenEndpoint).toBe("");
  expect(result.current.endpointsDiscovered).toBe(false);

  const deferred = Promise.withResolvers<typeof metadata>();
  fetch.mockReturnValueOnce(deferred.promise);
  act(() => result.current.runDiscover(issuer, { "X-Access": "second" }));
  await waitFor(() => expect(fetch).toHaveBeenCalledTimes(2));
  act(() => result.current.invalidateHeaderDiscovery());
  deferred.resolve(metadata);
  await waitFor(() => expect(client.isMutating()).toBe(0));
  expect(result.current.discoveredSnapshot).toBeNull();
  expect(result.current.authorizationEndpoint).toBe("");
  expect(result.current.endpointsDiscovered).toBe(false);
});

describe("automatic discovery", () => {
  const issuer = "https://issuer.example";
  const published = {
    authorizationEndpoint: `${issuer}/authorize`,
    tokenEndpoint: `${issuer}/token`,
  };
  const fetch = sdk.remoteSessionIssuers.fetchMetadata;
  type Options = Parameters<typeof useAutomaticIssuerDiscovery>[1];

  function renderAutomatic(initial: Partial<Options> = {}) {
    const client = new QueryClient();
    return renderHook(
      (options: Partial<Options>) => {
        const discovery = useIssuerDiscovery(null);
        const endpoints = useAutomaticIssuerDiscovery(discovery, {
          enabled: true,
          headersValid: true,
          ...options,
        });
        return { discovery, endpoints };
      },
      {
        initialProps: initial,
        wrapper: ({ children }: { children: ReactNode }) => (
          <QueryClientProvider client={client}>{children}</QueryClientProvider>
        ),
      },
    );
  }

  function advance(ms: number) {
    act(() => {
      vi.advanceTimersByTime(ms);
    });
  }

  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("reads the metadata once the URL settles and locks the endpoints", async () => {
    fetch.mockResolvedValueOnce(published);
    const { result } = renderAutomatic();
    act(() => result.current.discovery.setIssuerUrl("https://issuer.exam"));
    advance(300);
    act(() => result.current.discovery.setIssuerUrl(issuer));
    expect(result.current.endpoints.checking).toBe(true);
    advance(600);
    await waitFor(() =>
      expect(result.current.endpoints.fromMetadata).toBe(true),
    );
    expect(result.current.endpoints.checking).toBe(false);
    expect(result.current.discovery.tokenEndpoint).toBe(`${issuer}/token`);
    expect(fetch).toHaveBeenCalledTimes(1);
  });

  it("leaves the endpoints editable when nothing can be read, and can retry", async () => {
    fetch.mockRejectedValueOnce(new Error("no metadata"));
    const { result } = renderAutomatic();
    act(() => result.current.discovery.setIssuerUrl(issuer));
    advance(600);
    await waitFor(() =>
      expect(result.current.endpoints.problem).toBe("no metadata"),
    );
    expect(result.current.endpoints).toMatchObject({
      checking: false,
      fromMetadata: false,
    });
    fetch.mockResolvedValueOnce(published);
    act(() => result.current.endpoints.retry?.());
    await waitFor(() =>
      expect(result.current.endpoints.fromMetadata).toBe(true),
    );
  });

  it("leaves the endpoints editable when the metadata lists only one", async () => {
    fetch.mockResolvedValueOnce({ tokenEndpoint: `${issuer}/token` });
    const { result } = renderAutomatic();
    act(() => result.current.discovery.setIssuerUrl(issuer));
    advance(600);
    await waitFor(() =>
      expect(result.current.endpoints.problem).toMatch(/doesn't list both/),
    );
    expect(result.current.endpoints.fromMetadata).toBe(false);
  });

  it("asks again after an edit that clears the answer but not the URL", async () => {
    fetch.mockRejectedValue(new Error("no metadata"));
    const { result } = renderAutomatic();
    act(() => result.current.discovery.setIssuerUrl(issuer));
    advance(600);
    await waitFor(() =>
      expect(result.current.endpoints.problem).toBe("no metadata"),
    );
    act(() => {
      result.current.discovery.setIssuerUrl(`${issuer} `);
      result.current.discovery.clearDiscoverError();
    });
    await waitFor(() => expect(result.current.endpoints.checking).toBe(true));
    advance(600);
    await waitFor(() =>
      expect(result.current.endpoints.problem).toBe("no metadata"),
    );
    expect(fetch).toHaveBeenCalledTimes(2);
    fetch.mockReset();
  });

  it("reads again when a header changes, but not while one is incomplete", async () => {
    fetch.mockResolvedValue({});
    const { result, rerender } = renderAutomatic({ headersValid: false });
    act(() => result.current.discovery.setIssuerUrl(issuer));
    advance(600);
    expect(fetch).not.toHaveBeenCalled();
    rerender({ headers: { "X-Access": "one" } });
    // Same content in a new object is not a change.
    rerender({ headers: { "X-Access": "one" } });
    advance(600);
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
    act(() => result.current.discovery.invalidateHeaderDiscovery());
    rerender({ headers: { "X-Access": "two" } });
    advance(600);
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(2));
    expect(fetch).toHaveBeenLastCalledWith({
      fetchIssuerMetadataRequestBody: {
        issuer,
        staticHeaders: { "X-Access": "two" },
      },
    });
  });

  it("goes by the saved record while the URL is the saved one", () => {
    const { result, rerender } = renderAutomatic({
      saved: { issuerUrl: issuer, endpointsFromMetadata: true },
    });
    act(() => result.current.discovery.setIssuerUrl(issuer));
    advance(600);
    expect(fetch).not.toHaveBeenCalled();
    expect(result.current.endpoints.fromMetadata).toBe(true);
    rerender({ saved: { issuerUrl: issuer, metadataLastError: "gone" } });
    expect(result.current.endpoints).toMatchObject({
      checking: false,
      fromMetadata: false,
      problem: "gone",
    });
  });
});
