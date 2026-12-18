import { describe, expect, it } from "vitest";
import { isThoughtSpotRemote } from "./thoughtspot";

describe("isThoughtSpotRemote", () => {
  it("matches catalogue identity or the exact hosted endpoint", () => {
    expect(
      isThoughtSpotRemote({
        catalogueEntry: "com.thoughtspot/mcp",
        url: "https://unrelated.example/mcp",
      }),
    ).toBe(true);
    expect(
      isThoughtSpotRemote({
        catalogueEntry: undefined,
        url: "https://agent.thoughtspot.app/mcp/",
      }),
    ).toBe(true);
    for (const url of [
      "https://agent.thoughtspot.app/other",
      "https://agent.thoughtspot.app/mcp?x=1",
      "http://agent.thoughtspot.app/mcp",
      "not a URL",
    ])
      expect(isThoughtSpotRemote({ catalogueEntry: undefined, url })).toBe(
        false,
      );
  });
});
