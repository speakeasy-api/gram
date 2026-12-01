import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { AddressIssue } from "@gram/client/models/components/pluginserver.js";
import { PluginServerCard } from "./PluginDetail";

vi.mock("@/contexts/Sdk", () => ({ useSdkClient: () => ({}) }));
vi.mock("@/routes", () => ({ useRoutes: () => ({}) }));
vi.mock("@/components/sources/SourceCard", () => ({
  SourceMcpIcon: () => null,
}));

afterEach(cleanup);

const reason =
  "Add a private endpoint for this private-only server, or allow public access.";

function renderCard(addressIssue?: AddressIssue) {
  render(
    <PluginServerCard
      server={{
        id: "11111111-1111-1111-1111-111111111111",
        mcpServerId: "22222222-2222-2222-2222-222222222222",
        displayName: "Private API",
        policy: "required",
        sortOrder: 0,
        createdAt: new Date("2026-01-01T00:00:00Z"),
        addressIssue,
      }}
      toolset={undefined}
      mcpServer={undefined}
      isLoading={false}
      metadataUnavailable={false}
      lastPublishedAt={new Date("2026-02-01T00:00:00Z")}
    />,
  );
}

describe("PluginServerCard address issue", () => {
  it("marks a server with no usable address and shows why", () => {
    renderCard("no_private_endpoint");

    expect(screen.getByText("Private API")).toBeTruthy();
    expect(screen.getByText("No address")).toBeTruthy();
    expect(screen.getByText(reason)).toBeTruthy();
    expect(screen.queryByText("Published")).toBeNull();
  });

  it("keeps the publish badge when the address resolves", () => {
    renderCard();

    expect(screen.getByText("Published")).toBeTruthy();
    expect(screen.queryByText("No address")).toBeNull();
  });
});
