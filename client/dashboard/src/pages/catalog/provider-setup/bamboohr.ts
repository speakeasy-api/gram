export const bambooHRGuide =
  "https://documentation.bamboohr.com/docs/mcp-server";
export const bambooHRRemoteTemplate =
  "https://{your-subdomain}.bamboohr.com/api/mcp";
export const bambooHRSpecifier = "com.bamboohr/mcp";

const nonTenantSubdomains = new Set(["api", "www"]);

/** A BambooHR account subdomain, without a protocol or the bamboohr.com suffix. */
export function bambooHRSubdomain(value: string): string | null {
  const subdomain = value.trim().toLowerCase();
  if (
    nonTenantSubdomains.has(subdomain) ||
    !/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(subdomain)
  )
    return null;
  return subdomain;
}

/** Validated, deduplicated BambooHR entity scopes. */
export function bambooHREntityScopes(value: string): string[] | null {
  const scopes = value.trim().split(/\s+/).filter(Boolean);
  if (
    scopes.length === 0 ||
    scopes.length > 100 ||
    scopes.some(
      (scope) =>
        scope.length > 128 || !/^[A-Za-z0-9][A-Za-z0-9:_-]*$/.test(scope),
    )
  )
    return null;
  return [...new Set(scopes)];
}

export function bambooHRScopes(value: string): string[] | null {
  const entityScopes = bambooHREntityScopes(value);
  return entityScopes ? ["mcp", "offline_access", ...entityScopes] : null;
}

export function bambooHRSelectionForUrl(
  value: string | undefined,
): { bambooHRSubdomain: string } | null {
  try {
    const url = new URL(value ?? "");
    const match =
      /^([a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)\.bamboohr\.com$/.exec(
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
      url.pathname !== "/api/mcp"
    )
      return null;
    const subdomain = bambooHRSubdomain(match[1]!);
    return subdomain ? { bambooHRSubdomain: subdomain } : null;
  } catch {
    return null;
  }
}

export type BambooHRConnection = {
  name: string;
  url: string;
  issuer: string;
  authorizationEndpoint: string;
  tokenEndpoint: string;
  authMethod: "client_secret_post";
};

export function bambooHRConnection(values: {
  bambooHRSubdomain: string;
}): BambooHRConnection | null {
  const subdomain = bambooHRSubdomain(values.bambooHRSubdomain);
  if (!subdomain) return null;
  const origin = `https://${subdomain}.bamboohr.com`;
  return {
    name: "BambooHR",
    url: `${origin}/api/mcp`,
    issuer: origin,
    authorizationEndpoint: `${origin}/authorize.php?request=authorize&v=2`,
    tokenEndpoint: `${origin}/token.php?request=token`,
    authMethod: "client_secret_post" as const,
  };
}
