import type { CatalogServer } from "./hooks";
import {
  isSnowflakeCatalogServer,
  snowflakeSetupUrl,
} from "./snowflake-install";
import {
  oktaRemoteTemplate,
  oktaSelectionForUrl,
  oktaSpecifier,
} from "./provider-setup/okta";
import {
  bambooHRRemoteTemplate,
  bambooHRSelectionForUrl,
  bambooHRSpecifier,
} from "./provider-setup/bamboohr";
import {
  netSuiteRemoteTemplate,
  netSuiteSelectionForUrl,
  netSuiteSpecifier,
} from "./provider-setup/netsuite";
import { snowflakeSelectionForUrl } from "./provider-setup/snowflake";
import {
  pigmentRemoteTemplate,
  pigmentSelectionForUrl,
  pigmentSpecifier,
} from "./provider-setup/pigment";

const accountProviders = [
  "snowflake",
  "okta",
  "bamboohr",
  "netsuite",
  "pigment",
] as const;
export type AccountProvider = (typeof accountProviders)[number];
type AccountCatalogCandidate = {
  registrySpecifier: string;
  remotes?:
    | readonly { url: string; transportType?: string | undefined }[]
    | null
    | undefined;
};
export const accountSpecifiers = {
  snowflake: "com.snowflake/cortex-mcp",
  okta: oktaSpecifier,
  bamboohr: bambooHRSpecifier,
  netsuite: netSuiteSpecifier,
  pigment: pigmentSpecifier,
};
export function accountCatalogProvider(
  server: AccountCatalogCandidate,
): AccountProvider | null {
  if (isSnowflakeCatalogServer(server as CatalogServer)) return "snowflake";
  if (
    server.registrySpecifier === bambooHRSpecifier &&
    server.remotes?.some(
      (r) =>
        r.url === bambooHRRemoteTemplate &&
        r.transportType === "streamable-http",
    )
  )
    return "bamboohr";
  if (
    server.registrySpecifier === pigmentSpecifier &&
    server.remotes?.some(
      (r) =>
        r.url === pigmentRemoteTemplate &&
        r.transportType === "streamable-http",
    )
  )
    return "pigment";
  if (
    server.registrySpecifier === netSuiteSpecifier &&
    server.remotes?.some(
      (r) =>
        r.url === netSuiteRemoteTemplate &&
        r.transportType === "streamable-http",
    )
  )
    return "netsuite";
  if (
    server.registrySpecifier === oktaSpecifier &&
    server.remotes?.some(
      (r) =>
        r.url === oktaRemoteTemplate && r.transportType === "streamable-http",
    )
  )
    return "okta";
  return null;
}

// Disabled-only source markers. Setup replaces these before OAuth or testing.
export const accountSetupUrls: Record<AccountProvider, string> = {
  snowflake: snowflakeSetupUrl,
  okta: "https://www.okta.com/speakeasy-mcp-setup",
  bamboohr: "https://www.bamboohr.com/speakeasy-mcp-setup",
  netsuite: "https://www.netsuite.com/speakeasy-mcp-setup",
  pigment: "https://pigment.app/speakeasy-mcp-setup",
};
export function pendingAccountProvider(
  url: string | undefined,
): AccountProvider | null {
  for (const provider of accountProviders) {
    if (url === accountSetupUrls[provider]) return provider;
  }
  return null;
}

/** Match an account-template catalogue entry to its pending or configured URL. */
export function accountCatalogUrlMatches(
  server: AccountCatalogCandidate,
  url: string,
): boolean {
  const provider = accountCatalogProvider(server);
  if (!provider) return false;
  if (url === accountSetupUrls[provider]) return true;
  switch (provider) {
    case "snowflake":
      return snowflakeSelectionForUrl(url) !== null;
    case "okta":
      return oktaSelectionForUrl(url) !== null;
    case "bamboohr":
      return bambooHRSelectionForUrl(url) !== null;
    case "netsuite":
      return netSuiteSelectionForUrl(url) !== null;
    case "pigment":
      return pigmentSelectionForUrl(url) !== null;
  }
}
