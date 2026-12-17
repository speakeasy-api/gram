// @vitest-environment node
import { describe, expect, it } from "vitest";
import {
  COMPUTE_ENGINE_CATALOGUE_ENTRY,
  COMPUTE_ENGINE_MCP_URL,
  COMPUTE_ENGINE_SCOPE,
  computeEngineOAuth,
} from "./compute-engine";

describe("Google Compute Engine provider contract", () => {
  it("uses the approved catalogue entry and fixed endpoint", () => {
    expect(COMPUTE_ENGINE_CATALOGUE_ENTRY).toBe("com.googleapis.compute/mcp");
    expect(COMPUTE_ENGINE_MCP_URL).toBe("https://compute.googleapis.com/mcp");
  });

  it("uses Google's OAuth endpoints and exact Compute Engine scope", () => {
    expect(computeEngineOAuth).toEqual({
      name: "Google",
      issuer: "https://accounts.google.com",
      authorizationEndpoint: "https://accounts.google.com/o/oauth2/v2/auth",
      tokenEndpoint: "https://oauth2.googleapis.com/token",
      scopes: ["https://www.googleapis.com/auth/compute"],
    });
    expect(COMPUTE_ENGINE_SCOPE).toBe(
      "https://www.googleapis.com/auth/compute",
    );
  });
});
