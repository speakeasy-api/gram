export const netSuiteGuide =
  "https://docs.oracle.com/en/cloud/saas/netsuite/ns-online-help/section_0714080625.html";
export const netSuiteRemoteTemplate =
  "https://{account-id}.suitetalk.api.netsuite.com/services/mcp/v1/suiteapp/com.netsuite.mcpstandardtools";
export const netSuiteSpecifier = "com.netsuite/mcp";
export const netSuiteMcpPath =
  "/services/mcp/v1/suiteapp/com.netsuite.mcpstandardtools";

/** Normalize NetSuite account IDs to the domain form used by SuiteTalk hosts. */
export function netSuiteAccountId(value: string): string | null {
  const normalized = value.trim().toLowerCase().replace(/_/g, "-");
  if (!/^[a-z0-9]+(?:-(?:sb\d*|rp))?$/.test(normalized)) return null;
  return normalized;
}

export function netSuiteSelectionForUrl(
  value: string | undefined,
): { netSuiteAccountId: string } | null {
  try {
    const url = new URL(value ?? "");
    const match =
      /^([a-z0-9]+(?:-(?:sb\d*|rp))?)\.suitetalk\.api\.netsuite\.com$/.exec(
        url.hostname,
      );
    if (
      !match ||
      url.protocol !== "https:" ||
      url.port ||
      url.username ||
      url.password ||
      url.search ||
      url.hash ||
      url.pathname !== netSuiteMcpPath
    )
      return null;
    const raw = /^https:\/\/([^/?#]+)(\/[^?#]*)$/.exec(value ?? "");
    const accountId = netSuiteAccountId(match[1]!);
    return accountId &&
      raw?.[1]?.toLowerCase() === url.hostname &&
      raw[2] === netSuiteMcpPath
      ? { netSuiteAccountId: accountId }
      : null;
  } catch {
    return null;
  }
}

export type NetSuiteConnection = {
  name: string;
  url: string;
  issuer: string;
  authorizationEndpoint: string;
  tokenEndpoint: string;
  authMethod: "none";
};

export function netSuiteConnection(values: {
  netSuiteAccountId: string;
}): NetSuiteConnection | null {
  const accountId = netSuiteAccountId(values.netSuiteAccountId);
  if (!accountId) return null;
  const suiteTalk = `https://${accountId}.suitetalk.api.netsuite.com`;
  return {
    name: "NetSuite",
    url: `${suiteTalk}${netSuiteMcpPath}`,
    issuer: suiteTalk,
    authorizationEndpoint: `https://${accountId}.app.netsuite.com/app/login/oauth2/authorize.nl`,
    tokenEndpoint: `${suiteTalk}/services/rest/auth/oauth2/v1/token`,
    authMethod: "none",
  };
}
