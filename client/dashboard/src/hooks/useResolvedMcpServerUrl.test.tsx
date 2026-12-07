import { renderHook } from "@testing-library/react";
import type { McpEndpoint } from "@gram/client/models/components/mcpendpoint.js";
import { describe, expect, it, vi } from "vitest";
import { useResolvedMcpServerUrl } from "./useToolsetUrl";

vi.mock("@/lib/utils", () => ({
  getServerURL: () => "https://gram.example",
}));

vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ slug: "project" }),
}));

vi.mock("@gram/client/react-query/listDomains.js", () => ({
  useListDomains: () => ({
    data: { domains: [{ id: "domain-1", domain: "mcp.customer.example" }] },
    isLoading: false,
    isError: false,
    refetch: vi.fn(),
  }),
}));

const endpoint = (slug: string, customDomainId?: string) =>
  ({ slug, customDomainId }) as McpEndpoint;

describe("useResolvedMcpServerUrl", () => {
  it("links the install page for the custom-domain endpoint it shows", () => {
    const { result } = renderHook(() =>
      useResolvedMcpServerUrl(
        [endpoint("on-platform"), endpoint("on-custom", "domain-1")],
        false,
      ),
    );

    expect(result.current.mcpUrl).toBe(
      "https://mcp.customer.example/mcp/on-custom",
    );
    expect(result.current.installPageUrl).toBe(
      "https://gram.example/mcp/on-custom/install?domain=domain-1",
    );
  });

  it("links the platform install page when only a platform endpoint exists", () => {
    const { result } = renderHook(() =>
      useResolvedMcpServerUrl([endpoint("on-platform")], false),
    );

    expect(result.current.mcpUrl).toBe("https://gram.example/mcp/on-platform");
    expect(result.current.installPageUrl).toBe(
      "https://gram.example/mcp/on-platform/install",
    );
  });
});
