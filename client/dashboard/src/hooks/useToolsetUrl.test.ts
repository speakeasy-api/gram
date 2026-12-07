// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
import { installPageUrl, platformEndpointSlug } from "./useToolsetUrl";

vi.mock("@/lib/utils", () => ({
  getServerURL: () => "https://gram.example",
}));

describe("platformEndpointSlug", () => {
  it("skips custom-domain endpoints", () => {
    expect(
      platformEndpointSlug([
        { slug: "on-custom-domain", customDomainId: "domain-1" },
        { slug: "on-gram", customDomainId: undefined },
      ]),
    ).toBe("on-gram");
  });

  it("returns undefined when every endpoint is on a custom domain", () => {
    expect(
      platformEndpointSlug([
        { slug: "on-custom-domain", customDomainId: "domain-1" },
      ]),
    ).toBeUndefined();
  });
});

describe("installPageUrl", () => {
  it("links a platform slug on the Speakeasy origin", () => {
    expect(installPageUrl("on-gram")).toBe(
      "https://gram.example/mcp/on-gram/install",
    );
  });

  it("names the custom domain a custom-domain slug lives on", () => {
    expect(
      installPageUrl(
        "on-custom-domain",
        "0b6f7d2e-3c1a-4e5f-9a8b-7c6d5e4f3a2b",
      ),
    ).toBe(
      "https://gram.example/mcp/on-custom-domain/install?domain=0b6f7d2e-3c1a-4e5f-9a8b-7c6d5e4f3a2b",
    );
  });
});
