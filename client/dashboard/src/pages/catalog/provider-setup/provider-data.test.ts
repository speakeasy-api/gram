// @vitest-environment node
import { describe, expect, it } from "vitest";
import { initialState } from "./state";
import { taskTitle } from "./provider-data";

describe("Clay setup copy", () => {
  it("uses the current guided-step title", () => {
    expect(taskTitle({ ...initialState("clay"), step: "access" })).toBe(
      "Allow MCP clients",
    );
  });
});
