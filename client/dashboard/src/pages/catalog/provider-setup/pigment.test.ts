// @vitest-environment node
import { describe, expect, it } from "vitest";
import { initialState, ready, steps, validate } from "./state";
import {
  pigmentConnection,
  pigmentRemoteTemplate,
  pigmentSelectionForUrl,
  pigmentWorkspaceUrl,
} from "./pigment";

describe("Pigment workspace endpoint", () => {
  const valid = "https://pigment.app/api/mcp/public/workspace-id";

  it("uses the exact catalogue endpoint template", () => {
    expect(pigmentRemoteTemplate).toBe(
      "https://pigment.app/api/mcp/public/{id}",
    );
  });

  it("accepts an exact generated workspace URL", () => {
    expect(pigmentWorkspaceUrl(valid)).toBe(valid);
    expect(pigmentSelectionForUrl(valid)).toEqual({
      pigmentWorkspaceUrl: valid,
    });
    expect(pigmentConnection({ pigmentWorkspaceUrl: valid })?.url).toBe(valid);
  });

  it("requires a valid URL and callback confirmation before readiness", () => {
    const state = initialState("pigment");
    expect(steps(state).map(({ id }) => id)).toEqual([
      "begin",
      "enable",
      "workspace",
      "client",
      "test",
    ]);
    state.step = "client";
    expect(validate(state)).toMatchObject({
      pigmentWorkspaceUrl: expect.any(String),
      pigmentCallbackAllowed: expect.any(String),
    });
    state.values.pigmentWorkspaceUrl = valid;
    state.values.pigmentCallbackAllowed = "confirmed";
    state.saved = true;
    expect(validate(state)).toEqual({});
    expect(ready(state)).toBe(true);
  });

  it("routes the catalogue, pending install, and configured URL into setup", async () => {
    const { setupProviderForEntry, setupProviderForUrl } =
      await import("../../mcp/x/setup/provider-setup");
    const { accountCatalogProvider, pendingAccountProvider } =
      await import("../account-provider");
    expect(setupProviderForEntry("com.pigment/mcp")).toBe("pigment");
    expect(
      pendingAccountProvider("https://pigment.app/speakeasy-mcp-setup"),
    ).toBe("pigment");
    expect(setupProviderForUrl(valid)).toBe("pigment");
    expect(
      accountCatalogProvider({
        registrySpecifier: "com.pigment/mcp",
        remotes: [
          { url: pigmentRemoteTemplate, transportType: "streamable-http" },
        ],
      }),
    ).toBe("pigment");
  });

  it.each([
    "",
    "workspace-id",
    "http://pigment.app/api/mcp/public/workspace-id",
    "https://example.pigment.app/api/mcp/public/workspace-id",
    "https://pigment.app.evil.test/api/mcp/public/workspace-id",
    "https://pigment.app:443/api/mcp/public/workspace-id",
    "https://user@pigment.app/api/mcp/public/workspace-id",
    "https://pigment.app/api/mcp/public/",
    "https://pigment.app/api/mcp/public/{id}",
    "https://pigment.app/api/mcp/public/%7Bid%7D",
    "https://pigment.app/api/mcp/public/%7bid%7d",
    "https://pigment.app/api/mcp/public/workspace-id/extra",
    "https://pigment.app/api/mcp/public/workspace-id?x=1",
    "https://pigment.app/api/mcp/public/workspace-id#x",
    " https://pigment.app/api/mcp/public/workspace-id",
  ])("rejects invalid or lookalike URL %s", (value) => {
    expect(pigmentWorkspaceUrl(value)).toBeNull();
    expect(pigmentSelectionForUrl(value)).toBeNull();
  });
});
