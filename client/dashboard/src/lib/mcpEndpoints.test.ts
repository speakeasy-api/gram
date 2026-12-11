import { describe, expect, it } from "vitest";
import { gatewaySlugsFromName } from "./mcpEndpoints";

describe("gatewaySlugsFromName", () => {
  it("keeps a name that fits whole", () => {
    expect(gatewaySlugsFromName("Support Gateway", "acme-".length)).toEqual([
      "support-gateway",
    ]);
  });

  it("cuts a long name at a word, not mid-word", () => {
    const prefix = "example-team-".length;
    expect(
      gatewaySlugsFromName("Engineering Platform Tools Gateway", prefix),
    ).toEqual(["engineering-platform-tools"]);
  });

  it("cuts at an underscore too", () => {
    expect(
      gatewaySlugsFromName("engineering_platform_tools_gateway", 11),
    ).toEqual(["engineering_platform_tools", "engineering_platform_tools_ga"]);
  });

  it("offers the full width after the whole word", () => {
    expect(gatewaySlugsFromName("Data Engineering Gateway", 34)).toEqual([
      "data",
      "data-e",
    ]);
  });

  it("keeps a word that ends exactly at the limit", () => {
    expect(gatewaySlugsFromName("abc def", 40 - 3)).toEqual(["abc"]);
  });

  it("cuts mid-word when a word cut would keep too little", () => {
    expect(gatewaySlugsFromName(`a ${"b".repeat(40)}`, 20)).toEqual([
      `a-${"b".repeat(18)}`,
    ]);
  });

  it("measures a word cut after trimming repeated hyphens", () => {
    expect(gatewaySlugsFromName("abc---defghijk", 30)).toEqual(["abc---defg"]);
  });

  it("cuts a single long word where it must", () => {
    expect(gatewaySlugsFromName("a".repeat(50), 10)).toEqual(["a".repeat(30)]);
  });

  it("has none for a name with no slug characters", () => {
    expect(gatewaySlugsFromName("!!", 5)).toEqual([]);
  });
});
