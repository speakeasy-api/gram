import { describe, expect, it } from "vitest";
import {
  netSuiteAccountId,
  netSuiteConnection,
  netSuiteMcpPath,
  netSuiteSelectionForUrl,
} from "./netsuite";
import { initialState, ready, reduce, validate } from "./state";

describe("NetSuite setup", () => {
  it.each([
    ["123456", "123456"],
    ["123456-SB1", "123456-sb1"],
    ["123456_SB12", "123456-sb12"],
    ["123456_RP", "123456-rp"],
    ["TD12345678", "td12345678"],
    ["TD12345678_SB", "td12345678-sb"],
  ])("normalizes supported account ID %s", (value, expected) => {
    expect(netSuiteAccountId(value)).toBe(expected);
  });

  it.each([
    "",
    "account id",
    "123456--sb",
    "123456-rp1",
    "123456-production",
    "123456.suitetalk.api.netsuite.com",
    "https://123456.suitetalk.api.netsuite.com",
    "123456/other",
    "123456?x=1",
  ])("rejects unsupported account ID %s", (value) => {
    expect(netSuiteAccountId(value)).toBeNull();
  });

  it("builds the fixed MCP and public PKCE OAuth endpoints", () => {
    expect(netSuiteConnection({ netSuiteAccountId: "123456_SB1" })).toEqual({
      name: "NetSuite",
      url: `https://123456-sb1.suitetalk.api.netsuite.com${netSuiteMcpPath}`,
      issuer: "https://123456-sb1.suitetalk.api.netsuite.com",
      authorizationEndpoint:
        "https://123456-sb1.app.netsuite.com/app/login/oauth2/authorize.nl",
      tokenEndpoint:
        "https://123456-sb1.suitetalk.api.netsuite.com/services/rest/auth/oauth2/v1/token",
      authMethod: "none",
    });
  });

  it("retains an alphanumeric account and unnumbered sandbox host with the fixed path", () => {
    expect(
      netSuiteConnection({ netSuiteAccountId: "TD12345678_SB" })?.url,
    ).toBe(
      `https://td12345678-sb.suitetalk.api.netsuite.com${netSuiteMcpPath}`,
    );
    expect(
      netSuiteSelectionForUrl(
        `https://td12345678-sb.suitetalk.api.netsuite.com${netSuiteMcpPath}`,
      ),
    ).toEqual({ netSuiteAccountId: "td12345678-sb" });
  });

  it("matches only the exact canonical account-specific endpoint", () => {
    const url = `https://123456-rp.suitetalk.api.netsuite.com${netSuiteMcpPath}`;
    expect(netSuiteSelectionForUrl(url)).toEqual({
      netSuiteAccountId: "123456-rp",
    });
    expect(
      netSuiteSelectionForUrl(
        `https://123456-RP.suitetalk.api.netsuite.com${netSuiteMcpPath}`,
      ),
    ).toEqual({ netSuiteAccountId: "123456-rp" });
    expect(netSuiteSelectionForUrl(`${url}/`)).toBeNull();
    expect(netSuiteSelectionForUrl(`${url}?x=1`)).toBeNull();
    expect(
      netSuiteSelectionForUrl(
        `https://123456-rp.suitetalk.api.netsuite.com/services/mcp/v1/other/../suiteapp/com.netsuite.mcpstandardtools`,
      ),
    ).toBeNull();
    expect(
      netSuiteSelectionForUrl(
        `https://123456-rp.suitetalk.api.netsuite.com:443${netSuiteMcpPath}`,
      ),
    ).toBeNull();
    expect(
      netSuiteSelectionForUrl(
        `https://user@123456-rp.suitetalk.api.netsuite.com${netSuiteMcpPath}`,
      ),
    ).toBeNull();
    expect(
      netSuiteSelectionForUrl(
        `https://123456-rp.suitetalk.api.netsuite.com.evil.test${netSuiteMcpPath}`,
      ),
    ).toBeNull();
  });

  it("requires account ID and Client ID, but no client secret", () => {
    const s = initialState("netsuite");
    s.step = "credentials";
    expect(validate(s).netSuiteAccountId).toBeTruthy();
    s.values.netSuiteAccountId = "123456";
    expect(validate(s).clientId).toBeTruthy();
    s.values.clientId = "public-client-id";
    expect(validate(s)).toEqual({});
  });

  it("invalidates the connection when the account changes", () => {
    let s = initialState("netsuite");
    s.values.netSuiteAccountId = "123456";
    s.values.clientId = "public-client-id";
    Object.assign(s, { saved: true, authorized: true, tested: true });
    expect(ready(s)).toBe(true);
    s = reduce(s, {
      type: "field",
      field: "netSuiteAccountId",
      value: "654321",
    });
    expect(s).toMatchObject({
      saved: false,
      authorized: false,
      tested: false,
      configChanged: true,
    });
    expect(s.values.clientId).toBe("");
  });
});

it("routes the catalogue, temporary install, and exact endpoints into setup", async () => {
  const { setupProviderForEntry, setupProviderForUrl } =
    await import("../../mcp/x/setup/provider-setup");
  const { accountCatalogProvider, pendingAccountProvider } =
    await import("../account-provider");
  expect(setupProviderForEntry("com.netsuite/mcp")).toBe("netsuite");
  expect(
    pendingAccountProvider("https://www.netsuite.com/speakeasy-mcp-setup"),
  ).toBe("netsuite");
  expect(
    accountCatalogProvider({
      registrySpecifier: "com.netsuite/mcp",
      remotes: [
        {
          url: "https://{account-id}.suitetalk.api.netsuite.com/services/mcp/v1/suiteapp/com.netsuite.mcpstandardtools",
          transportType: "streamable-http",
        },
      ],
    } as Parameters<typeof accountCatalogProvider>[0]),
  ).toBe("netsuite");
  expect(
    setupProviderForUrl(
      `https://123456.suitetalk.api.netsuite.com${netSuiteMcpPath}`,
    ),
  ).toBe("netsuite");
  expect(
    setupProviderForUrl(
      `https://123456-SB1.suitetalk.api.netsuite.com${netSuiteMcpPath}`,
    ),
  ).toBe("netsuite");
  expect(
    setupProviderForUrl(
      "https://123456.suitetalk.api.netsuite.com/services/mcp/v1/other",
    ),
  ).toBeNull();
});
