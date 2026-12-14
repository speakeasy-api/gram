import type { CatalogServer } from "./hooks";
import {
  isSnowflakeCatalogServer,
  snowflakeSetupUrl,
} from "./snowflake-install";
import { oktaRemoteTemplate, oktaSpecifier } from "./provider-setup/okta";
import {
  bambooHRRemoteTemplate,
  bambooHRSpecifier,
} from "./provider-setup/bamboohr";

export type AccountProvider = "snowflake" | "okta" | "bamboohr";
export const accountSpecifiers = {
  snowflake: "com.snowflake/cortex-mcp",
  okta: oktaSpecifier,
  bamboohr: bambooHRSpecifier,
};
export function accountCatalogProvider(
  server: CatalogServer,
): AccountProvider | null {
  if (isSnowflakeCatalogServer(server)) return "snowflake";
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
};
export function pendingAccountProvider(
  url: string | undefined,
): AccountProvider | null {
  for (const provider of ["snowflake", "okta", "bamboohr"] as const) {
    if (url === accountSetupUrls[provider]) return provider;
  }
  return null;
}
