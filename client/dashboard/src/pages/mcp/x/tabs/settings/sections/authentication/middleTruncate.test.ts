// @vitest-environment node
import { describe, expect, it } from "vitest";
import { middleTruncate } from "./middleTruncate";

describe("middleTruncate", () => {
  it("leaves a short value alone", () => {
    expect(middleTruncate("short-id", 32)).toBe("short-id");
  });

  it("keeps both ends of a long value", () => {
    const shown = middleTruncate(
      "123456789012-abcdefghijklmnop.apps.googleusercontent.com",
      24,
    );
    expect(shown).toHaveLength(24);
    expect(shown.startsWith("123456789012")).toBe(true);
    expect(shown.endsWith("ntent.com")).toBe(true);
    expect(shown).toContain("…");
  });
});
