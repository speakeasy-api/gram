// @vitest-environment node
import { describe, expect, it } from "vitest";
import { pendoConnection, pendoRegions, pendoSelectionForUrl } from "./pendo";

const endpoints = [
  ["us", "https://app.pendo.io/mcp/v0/shttp"],
  ["us1", "https://us1.app.pendo.io/mcp/v0/shttp"],
  ["eu", "https://app.eu.pendo.io/mcp/v0/shttp"],
  ["japan", "https://app.jpn.pendo.io/mcp/v0/shttp"],
  ["australia", "https://app.au.pendo.io/mcp/v0/shttp"],
] as const;

describe("Pendo regional connections", () => {
  it.each(endpoints)(
    "maps %s to its documented endpoint",
    (pendoRegion, url) => {
      expect(pendoConnection({ pendoRegion })).toMatchObject({
        url,
        issuer: new URL(url).origin,
        authorizationEndpoint: `${new URL(url).origin}/oauth/authorize`,
        tokenEndpoint: `${new URL(url).origin}/oauth/v1/token`,
      });
      expect(pendoSelectionForUrl(url)).toEqual({ pendoRegion });
    },
  );

  it("keeps the selector and endpoint map complete", () => {
    expect(pendoRegions.map(({ id }) => id)).toEqual(
      endpoints.map(([region]) => region),
    );
  });

  it.each([
    "http://app.pendo.io/mcp/v0/shttp",
    "https://app.pendo.io/mcp/v0/shttp/",
    "https://app.pendo.io/mcp/v0/shttp?region=us",
    "https://evil.example/app.pendo.io/mcp/v0/shttp",
  ])("rejects unsupported endpoint %s", (url) => {
    expect(pendoSelectionForUrl(url)).toBeNull();
  });
});
