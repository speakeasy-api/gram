import { describe, expect, it } from "vitest";

import { reachSummary } from "./candidateLabels";

describe("reachSummary", () => {
  it("mentions a shared sign-in when a platform-wide issuer saw the client", () => {
    expect(
      reachSummary({
        organizationCount: 0,
        issuerCount: 1,
        platformWide: true,
      }),
    ).toBe(
      "Seen by 0 organizations, 1 issuer, including a shared Speakeasy sign-in.",
    );
    expect(
      reachSummary({
        organizationCount: 1,
        issuerCount: 2,
        platformWide: true,
      }),
    ).toBe(
      "Seen by 1 organization, 2 issuers, including a shared Speakeasy sign-in.",
    );
  });

  it("leaves the shared sign-in out when none saw the client", () => {
    expect(
      reachSummary({
        organizationCount: 2,
        issuerCount: 3,
        platformWide: false,
      }),
    ).toBe("Seen by 2 organizations, 3 issuers");
  });

  it("says when only deleted issuers saw the client", () => {
    expect(
      reachSummary({
        organizationCount: 0,
        issuerCount: 0,
        platformWide: false,
      }),
    ).toBe("Only seen by issuers that were deleted.");
  });
});
