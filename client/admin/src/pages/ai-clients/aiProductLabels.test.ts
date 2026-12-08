import { expect, it } from "vitest";

import {
  categoryLabel,
  checkFailureLabel,
  formatTimestamp,
  verificationState,
} from "./aiProductLabels";

it("labels known check failures", () => {
  expect(checkFailureLabel("contains_secret")).toBe(
    "CIMD contains client_secret or client_secret_expires_at, which are not allowed",
  );
  // Also a 200 whose body could not be read in full, so no status is named.
  expect(checkFailureLabel("unreachable")).toBe(
    "Could not retrieve the complete CIMD",
  );
});

it("has no label for a code it does not know", () => {
  expect(checkFailureLabel("something_new")).toBeUndefined();
  expect(checkFailureLabel("__proto__")).toBeUndefined();
});

it("keeps the raw code apart from the reason", () => {
  expect(verificationState({ verificationError: "jwks_invalid" })).toEqual(
    expect.objectContaining({
      label: "Check failed",
      reason: "jwks is not a valid JWK Set",
      code: "jwks_invalid",
    }),
  );
  expect(verificationState({ verificationError: "something_new" })).toEqual(
    expect.objectContaining({
      label: "Check failed",
      reason: undefined,
      code: "something_new",
    }),
  );
});

it("formats timestamps in UTC", () => {
  expect(formatTimestamp(new Date("2026-02-01T23:30:00Z"))).toBe(
    "Feb 1, 2026, 11:30 PM UTC",
  );
  expect(formatTimestamp(new Date("nope"))).toBe("-");
});

it("labels categories", () => {
  expect(categoryLabel("harness")).toBe("Coding agent");
  expect(categoryLabel(undefined)).toBe("None (MCP sign-in only)");
  expect(categoryLabel("__proto__")).toBe("__proto__");
  expect(categoryLabel("toString")).toBe("toString");
});

it("keeps the time a failed check ran", () => {
  const checkedAt = new Date("2026-02-01T00:00:00Z");
  expect(
    verificationState({
      verificationError: "jwks_invalid",
      verifiedAt: checkedAt,
    }).checkedAt,
  ).toEqual(checkedAt);
});
