import { act, renderHook } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { useVerifyRemoteMcpUrl } from "./useVerifyRemoteMcpUrl";

const mocks = vi.hoisted(() => ({
  probe: vi.fn(),
}));

vi.mock("@gram/client/react-query/probeRemoteMcpURL.js", () => ({
  useProbeRemoteMcpURLMutation: () => ({
    mutateAsync: mocks.probe,
    isPending: false,
  }),
}));

beforeEach(() => {
  mocks.probe.mockReset();
});

describe("useVerifyRemoteMcpUrl", () => {
  it.each([
    ["mcp_available", true],
    ["authentication_required", true],
    ["invalid_mcp_response", false],
    ["unreachable", false],
  ] as const)(
    "maps %s to creation eligibility %s",
    async (outcome, verified) => {
      mocks.probe.mockResolvedValue({
        outcome,
        reason: outcome === "unreachable" ? "transport_error" : undefined,
        httpStatus: outcome === "invalid_mcp_response" ? 404 : undefined,
      });
      const hook = renderHook(() =>
        useVerifyRemoteMcpUrl(" https://mcp.example.com/mcp "),
      );

      await act(async () => {
        await hook.result.current.trigger();
      });

      expect(hook.result.current.result?.verified).toBe(verified);
      expect(hook.result.current.result?.outcome).toBe(
        verified ? outcome : undefined,
      );
      expect(mocks.probe).toHaveBeenCalledWith({
        request: {
          probeURLForm: { url: "https://mcp.example.com/mcp" },
        },
      });
    },
  );

  it("omits an unknown HTTP status from invalid-response copy", async () => {
    mocks.probe.mockResolvedValue({ outcome: "invalid_mcp_response" });
    const hook = renderHook(() =>
      useVerifyRemoteMcpUrl("https://mcp.example.com/mcp"),
    );

    await act(async () => {
      await hook.result.current.trigger();
    });

    expect(hook.result.current.result).toEqual({
      verified: false,
      message: "MCP endpoint returned an invalid response",
      canSaveAnyway: true,
    });
  });

  it("uses generic copy when an unreachable response omits its reason", async () => {
    mocks.probe.mockResolvedValue({ outcome: "unreachable" });
    const hook = renderHook(() =>
      useVerifyRemoteMcpUrl("https://mcp.example.com/mcp"),
    );

    await act(async () => {
      await hook.result.current.trigger();
    });

    expect(hook.result.current.result).toEqual({
      verified: false,
      message: "Could not connect to the remote server",
      canSaveAnyway: true,
    });
  });
});

it("replaces a successful verdict when the next probe has an unknown outcome", async () => {
  mocks.probe
    .mockResolvedValueOnce({ outcome: "mcp_available" })
    .mockResolvedValueOnce({ outcome: "future_outcome" });
  const hook = renderHook(() =>
    useVerifyRemoteMcpUrl("https://example.com/mcp"),
  );
  await act(async () => {
    await hook.result.current.trigger();
  });
  expect(hook.result.current.result?.verified).toBe(true);
  await act(async () => {
    await hook.result.current.trigger();
  });
  expect(hook.result.current.result).toMatchObject({
    verified: false,
    message: expect.stringContaining("unknown result"),
  });
  expect(hook.result.current.result?.outcome).toBeUndefined();
});

it("passes on the name a reachable server reports for itself", async () => {
  mocks.probe.mockResolvedValue({
    outcome: "mcp_available",
    serverName: "Acme Wiki",
  });
  const hook = renderHook(() =>
    useVerifyRemoteMcpUrl("https://mcp.acme-wiki.example/mcp"),
  );
  await act(async () => {
    await hook.result.current.trigger();
  });
  expect(hook.result.current.result?.serverName).toBe("Acme Wiki");
});

it.each([
  ["transport_error", true],
  ["timeout", true],
  ["tls_error", true],
  ["server_error", true],
  ["guardian_rejected", false],
  ["dns_error", false],
])(
  "lets a server that failed with %s be saved anyway: %s",
  async (reason, canSaveAnyway) => {
    mocks.probe.mockResolvedValue({ outcome: "unreachable", reason });
    const hook = renderHook(() =>
      useVerifyRemoteMcpUrl("https://mcp.example.com/mcp"),
    );
    await act(async () => {
      await hook.result.current.trigger();
    });
    expect(hook.result.current.result).toMatchObject({
      verified: false,
      canSaveAnyway,
    });
  },
);
