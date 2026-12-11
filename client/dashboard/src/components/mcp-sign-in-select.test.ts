// @vitest-environment node
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import { describe, expect, it } from "vitest";
import { userSessionIssuerLabel } from "./mcp-sign-in-select.utils";

describe("userSessionIssuerLabel", () => {
  const base = {
    id: "issuer-1",
    slug: "workforce",
    projectId: "",
    authorizationServerMode: "shared",
  } as UserSessionIssuer;

  it("marks an issuer that serves a shared authorization server", () => {
    expect(
      userSessionIssuerLabel({
        ...base,
        issuerUrl: "https://app.example.com/oauth/usi/issuer-1",
      }),
    ).toBe("workforce — Organization · Shared authorization server");
  });

  it("does not mark a shared issuer whose authorization server is not served", () => {
    expect(
      userSessionIssuerLabel({
        ...base,
        authorizationServerUnavailableReason: "host_not_served",
      }),
    ).toBe("workforce — Organization");
  });

  it("names a project issuer's owner", () => {
    expect(
      userSessionIssuerLabel({
        ...base,
        projectId: "project-1",
        authorizationServerMode: "endpoint",
      }),
    ).toBe("workforce — Project");
  });
});
