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
