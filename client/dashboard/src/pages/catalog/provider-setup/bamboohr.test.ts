import { describe, expect, it } from "vitest";
import {
  bambooHRConnection,
  bambooHREntityScopes,
  bambooHRScopes,
  bambooHRSelectionForUrl,
  bambooHRSubdomain,
} from "./bamboohr";
import { initialState, ready, reduce, validate } from "./state";
import {
  setupProviderForEntry,
  setupProviderForUrl,
} from "../../mcp/x/setup/provider-setup";

describe("BambooHR guided setup", () => {
  it.each(["acme", "acme-hr", "a1"])("accepts subdomain %s", (value) => {
    expect(bambooHRSubdomain(value)).toBe(value);
  });

  it.each([
    "",
    "https://acme.bamboohr.com",
    "acme.bamboohr.com",
    "-acme",
    "acme-",
    "acme.example.com",
    "acme/path",
    "api",
    "www",
  ])("rejects unsafe subdomain %s", (value) => {
    expect(bambooHRSubdomain(value)).toBeNull();
  });

  it("validates, deduplicates, and builds requested scopes", () => {
    expect(bambooHREntityScopes("employees time_off employees")).toEqual([
      "employees",
      "time_off",
    ]);
    expect(bambooHRScopes("employees time_off employees")).toEqual([
      "mcp",
      "offline_access",
      "employees",
      "time_off",
    ]);
    expect(bambooHREntityScopes("")).toBeNull();
    expect(bambooHREntityScopes("employees scope!")).toBeNull();
  });

  it("builds the tenant endpoint and OAuth configuration", () => {
    expect(bambooHRConnection({ bambooHRSubdomain: "acme" })).toEqual({
      name: "BambooHR",
      url: "https://acme.bamboohr.com/api/mcp",
      issuer: "https://acme.bamboohr.com",
      authorizationEndpoint:
        "https://acme.bamboohr.com/authorize.php?request=authorize&v=2",
      tokenEndpoint: "https://acme.bamboohr.com/token.php?request=token",
      authMethod: "client_secret_post",
    });
    expect(
      bambooHRSelectionForUrl("https://acme.bamboohr.com/api/mcp"),
    ).toEqual({ bambooHRSubdomain: "acme" });
  });

  it.each([
    "http://acme.bamboohr.com/api/mcp",
    "https://acme.bamboohr.com/api/mcp?x=1",
    "https://acme.bamboohr.com/other",
    "https://acme.bamboohr.com.evil.test/api/mcp",
    "https://api.bamboohr.com/api/mcp",
    "https://www.bamboohr.com/api/mcp",
  ])("does not route unsafe endpoint %s", (url) => {
    expect(bambooHRSelectionForUrl(url)).toBeNull();
    expect(setupProviderForUrl(url)).toBeNull();
  });

  it("routes catalogue, temporary, and configured endpoints", () => {
    expect(setupProviderForEntry("com.bamboohr/mcp")).toBe("bamboohr");
    expect(
      setupProviderForUrl("https://www.bamboohr.com/speakeasy-mcp-setup"),
    ).toBe("bamboohr");
    expect(setupProviderForUrl("https://acme.bamboohr.com/api/mcp")).toBe(
      "bamboohr",
    );
  });

  it.each(["app", "credentials"])(
    "requires valid entity scopes on the %s step",
    (step) => {
      const s = initialState("bamboohr");
      s.step = step;
      s.values.bambooHREntityScopes = "scope!";
      expect(validate(s).bambooHREntityScopes).toMatch(
        /Enter at least one entity scope/,
      );
    },
  );

  it("requires a valid subdomain and invalidates changed configuration", () => {
    let s = initialState("bamboohr");
    s.step = "organization";
    expect(validate(s).bambooHRSubdomain).toBeTruthy();
    s = reduce(s, {
      type: "field",
      field: "bambooHRSubdomain",
      value: "acme",
    });
    s = reduce(s, {
      type: "connection",
      saved: true,
      authorized: true,
      tested: true,
    });
    expect(ready(s)).toBe(true);
    s = reduce(s, {
      type: "field",
      field: "bambooHRSubdomain",
      value: "other",
    });
    expect(s).toMatchObject({
      saved: false,
      authorized: false,
      tested: false,
      configChanged: true,
    });

    s = reduce(
      {
        ...s,
        saved: true,
        authorized: true,
        tested: true,
        configChanged: false,
      },
      {
        type: "field",
        field: "bambooHREntityScopes",
        value: "employees time_off",
      },
    );
    expect(s).toMatchObject({
      saved: false,
      authorized: false,
      tested: false,
      configChanged: true,
    });
  });
});
