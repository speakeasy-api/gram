// @vitest-environment node
import { describe, expect, it } from "vitest";
import { initialState } from "./state";
import { taskTitle } from "./provider-data";

describe("guided setup titles", () => {
  it("uses the BambooHR step lookup", () => {
    expect(taskTitle({ ...initialState("bamboohr"), step: "enable" })).toBe(
      "Enable AI Connectors",
    );
  });

  it.each([
    ["access", "Prepare Google Cloud"],
    ["consent", "Configure OAuth consent"],
    ["app", "Create OAuth client"],
  ])("uses the BigQuery title for %s", (step, title) => {
    expect(taskTitle({ ...initialState("bigquery"), step })).toBe(title);
  });

  it("uses the HackerRank access-step title", () => {
    const access = { ...initialState("hackerrank"), step: "access" };
    expect(taskTitle(access)).toBe("Confirm MCP access");
    expect(taskTitle({ ...access, returnToTest: true })).toBe(
      "Confirm MCP access",
    );
  });

  it("uses the GC AI access-step title", () => {
    expect(taskTitle({ ...initialState("gc-ai"), step: "access" })).toBe(
      "Enable MCP",
    );
  });

  describe("Clay setup copy", () => {
    it("uses the current guided-step title", () => {
      expect(taskTitle({ ...initialState("clay"), step: "access" })).toBe(
        "Allow MCP clients",
      );
    });
  });
});

it.each([
  ["prepare", "Prepare NetSuite"],
  ["account", "NetSuite account"],
  ["app", "Create OAuth integration"],
] as const)("uses the NetSuite step heading for %s", (step, heading) => {
  expect(taskTitle({ ...initialState("netsuite"), step })).toBe(heading);
});
