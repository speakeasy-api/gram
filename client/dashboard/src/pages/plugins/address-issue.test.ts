// @vitest-environment node
import { describe, expect, it } from "vitest";
import { addressIssueMessage } from "./address-issue";

describe("addressIssueMessage", () => {
  it("points a missing private network at network setup", () => {
    expect(addressIssueMessage("private_network_not_set_up")).toMatch(
      /private network/,
    );
  });

  it("sends an unknown network mode to support", () => {
    expect(addressIssueMessage("unknown_network_mode")).toMatch(
      /Contact support/,
    );
  });

  it("tells an unproxied server to use Public only", () => {
    expect(addressIssueMessage("unproxied_requires_public_only")).toMatch(
      /Public only/,
    );
  });

  it("ignores inherited object keys", () => {
    for (const key of ["constructor", "toString", "__proto__"]) {
      expect(addressIssueMessage(key)).toBe(
        "This server has no usable address.",
      );
    }
  });

  it("falls back for a code from a newer server", () => {
    expect(addressIssueMessage("some_future_code")).toBe(
      "This server has no usable address.",
    );
  });
});
