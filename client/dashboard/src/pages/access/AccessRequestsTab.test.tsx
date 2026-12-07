import type { AccessRequest } from "@gram/client/models/components/accessrequest.js";
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

let requestsData: { requests: AccessRequest[] } | undefined;

vi.mock("@gram/client/react-query/accessRequests.js", () => ({
  useAccessRequests: () => ({
    data: requestsData,
    isPending: false,
    isError: false,
    refetch: vi.fn(),
  }),
}));

vi.mock("@/hooks/useScopeCatalogue", () => ({
  useScopeCatalogue: () => ({
    catalogue: new Map([
      ["chat:read", { label: "View agent sessions" }],
      ["mcp:write", { label: "Manage MCP servers" }],
    ]),
  }),
}));

vi.mock("@/components/ui/SkeletonTable", () => ({
  SkeletonTable: () => <div data-testid="skeleton-table" />,
}));

import { AccessRequestsTab } from "./AccessRequestsTab";

afterEach(cleanup);

function makeRequest(overrides: Partial<AccessRequest>): AccessRequest {
  const now = new Date("2026-12-03T12:00:00Z");
  return {
    id: "0194b1a0-0000-7000-8000-000000000001",
    requesterUserId: "user-1",
    requesterName: "Ada Member",
    scope: "chat:read",
    selector: {
      resourceKind: "chat",
      resourceId: "*",
    },
    status: "pending",
    expiresAt: now,
    createdAt: now,
    updatedAt: now,
    ...overrides,
  };
}

describe("AccessRequestsTab", () => {
  it("renders Every resource only for wildcard selectors and falls back to resourceId for unnamed concrete selectors", () => {
    const concreteUnnamedId = "0194b1a0-0000-7000-8000-000000000088";
    requestsData = {
      requests: [
        makeRequest({
          id: "0194b1a0-0000-7000-8000-000000000001",
          selector: { resourceKind: "chat", resourceId: "*" },
          resourceName: "Single chat label",
        }),
        makeRequest({
          id: "0194b1a0-0000-7000-8000-000000000002",
          scope: "mcp:write",
          selector: {
            resourceKind: "mcp",
            resourceId: "0194b1a0-0000-7000-8000-000000000099",
          },
          resourceName: "Linear MCP",
        }),
        makeRequest({
          id: "0194b1a0-0000-7000-8000-000000000003",
          scope: "mcp:write",
          selector: {
            resourceKind: "mcp",
            resourceId: concreteUnnamedId,
          },
          resourceName: undefined,
        }),
      ],
    };

    render(<AccessRequestsTab onReview={() => {}} />);

    expect(screen.getAllByText("Every resource")).toHaveLength(1);
    expect(screen.queryByText("Single chat label")).toBeNull();
    expect(screen.getByText("Linear MCP")).toBeTruthy();
    expect(screen.getByText(concreteUnnamedId)).toBeTruthy();
  });
});
