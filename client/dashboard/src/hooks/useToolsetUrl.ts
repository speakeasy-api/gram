import { useProject } from "@/contexts/Auth";
import { getServerURL } from "@/lib/utils";
import type { CustomDomain } from "@gram/client/models/components/customdomain.js";
import type { DomainDNSConfig } from "@gram/client/models/components/domaindnsconfig.js";
import type { McpEndpoint } from "@gram/client/models/components/mcpendpoint.js";
import type { ToolsetEntry } from "@gram/client/models/components/toolsetentry.js";
import { useListDomains } from "@gram/client/react-query/listDomains.js";
import { useMemo } from "react";

export function useCustomDomain(enabled = true): {
  domain: CustomDomain | undefined;
  dnsConfig: DomainDNSConfig | undefined;
  refetch: ReturnType<typeof useListDomains>["refetch"];
  isLoading: boolean;
} {
  const { data, isLoading, refetch } = useListDomains(undefined, undefined, {
    refetchOnWindowFocus: false,
    retry: false,
    throwOnError: false,
    enabled,
  });

  return {
    domain: data?.domains[0],
    dnsConfig: data?.dnsConfig,
    refetch,
    isLoading,
  };
}

export function useCustomDomains(enabled = true): {
  domains: CustomDomain[];
  isLoading: boolean;
  isError: boolean;
  refetch: ReturnType<typeof useListDomains>["refetch"];
} {
  const { data, isLoading, isError, refetch } = useListDomains(
    undefined,
    undefined,
    {
      refetchOnWindowFocus: false,
      retry: false,
      throwOnError: false,
      enabled,
    },
  );

  return { domains: data?.domains ?? [], isLoading, isError, refetch };
}

// useMcpEndpointUrl resolves the runtime MCP URL for a single mcp_endpoint
// row. Platform-domain endpoints (`custom_domain_id` empty) resolve under the
// Speakeasy-hosted `/mcp/<slug>` runtime path; custom-domain endpoints resolve
// under the matching `custom_domains.domain` value with the same suffix.
// Returns `undefined` when the endpoint has no slug or when its custom domain
// hasn't resolved yet (loading or denied), so callers can gracefully render an
// empty state.
function useMcpEndpointUrl(endpoint: McpEndpoint | undefined): {
  mcpUrl: string | undefined;
} {
  // Only fetch domain data when the endpoint actually has a custom domain so
  // platform-domain endpoints don't pay the round trip.
  const { domains } = useCustomDomains(!!endpoint?.customDomainId);

  if (!endpoint || !endpoint.slug) {
    return { mcpUrl: undefined };
  }

  let serverURL = getServerURL();
  if (endpoint.customDomainId) {
    const match = domains.find((d) => d?.id === endpoint.customDomainId);
    if (!match) {
      // Domain not yet resolved (loading or denied); avoid emitting a partial
      // URL that points at the Speakeasy domain when the customer expected their
      // custom domain.
      return { mcpUrl: undefined };
    }
    serverURL = `https://${match.domain}`;
  }

  return { mcpUrl: `${serverURL}/mcp/${endpoint.slug}` };
}

// Slug registered on the Speakeasy origin. Custom-domain endpoints share the slug
// column but live in another namespace, so using one of those slugs on
// getServerURL() 404s — including the first-party connect route.
export function platformEndpointSlug(
  endpoints: Array<Pick<McpEndpoint, "slug" | "customDomainId">>,
): string | undefined {
  return endpoints.find((endpoint) => endpoint.slug && !endpoint.customDomainId)
    ?.slug;
}

// Private and gateway install pages require sign-in and the session cookie is
// host-only, so they open on the Speakeasy origin. ?domain=<custom domain ID>
// resolves a custom-domain slug there, and only for the organization that owns
// the domain. Public pages open signed out on the MCP URL's own host
// instead, unless that host is an IP-allowlisted custom domain.
export function installPageUrl(
  urlSuffix: string,
  customDomainId?: string,
): string {
  const query = customDomainId
    ? `?domain=${encodeURIComponent(customDomainId)}`
    : "";
  return `${getServerURL()}/mcp/${urlSuffix}/install${query}`;
}

// useResolvedMcpServerUrl resolves the runtime MCP URL for an mcp_server from
// its endpoints, preferring a custom-domain endpoint. While that domain is
// unresolved, it falls back only to a separately registered platform endpoint;
// custom-domain slugs are not valid on the Speakeasy origin. First-party connect
// still needs a platform slug directly — use platformEndpointSlug.
export function useResolvedMcpServerUrl(
  endpoints: McpEndpoint[],
  isLoadingEndpoints: boolean,
  { isPublic = false }: { isPublic?: boolean } = {},
): {
  mcpUrl: string | undefined;
  installPageUrl: string | undefined;
  loading: boolean;
} {
  const customEndpoint = useMemo(
    () => endpoints.find((endpoint) => endpoint.customDomainId),
    [endpoints],
  );
  const platformEndpoint = useMemo(
    () => endpoints.find((endpoint) => !endpoint.customDomainId),
    [endpoints],
  );
  const { mcpUrl: customUrl } = useMcpEndpointUrl(customEndpoint);
  const { mcpUrl: platformUrl } = useMcpEndpointUrl(platformEndpoint);
  const mcpUrl = customUrl ?? platformUrl;
  const { domains } = useCustomDomains(!!customEndpoint?.customDomainId);
  // An IP-allowlisted domain refuses visitors outside the allowlist before the
  // install page runs, so its page is linked on the Speakeasy host instead.
  const customDomainAllowlisted = !!domains.find(
    (domain) => domain.id === customEndpoint?.customDomainId,
  )?.ipAllowlist?.length;
  // The install page must show the same endpoint as mcpUrl.
  let installUrl: string | undefined;
  if (isPublic && mcpUrl && !(customUrl && customDomainAllowlisted)) {
    installUrl = `${mcpUrl}/install`;
  } else if (customUrl && customEndpoint) {
    installUrl = installPageUrl(
      customEndpoint.slug,
      customEndpoint.customDomainId,
    );
  } else if (platformUrl && platformEndpoint) {
    installUrl = installPageUrl(platformEndpoint.slug);
  }

  return {
    mcpUrl,
    installPageUrl: installUrl,
    loading: isLoadingEndpoints,
  };
}

// Path suffix for a toolset-backed MCP URL. Prefers the custom mcpSlug; the
// legacy form requires the default environment — without both there is no
// routable MCP URL, so return undefined rather than an invalid
// /mcp/<project>/<toolset> path.
export function mcpUrlSuffix(
  project: { slug: string },
  toolset: Pick<ToolsetEntry, "slug" | "mcpSlug" | "defaultEnvironmentSlug">,
): string | undefined {
  if (toolset.mcpSlug) return toolset.mcpSlug;
  if (!toolset.defaultEnvironmentSlug) return undefined;
  return [project.slug, toolset.slug, toolset.defaultEnvironmentSlug].join("/");
}

export function useMcpUrl(
  toolset:
    | Pick<
        ToolsetEntry,
        "slug" | "customDomainId" | "mcpSlug" | "defaultEnvironmentSlug"
      >
    | undefined,
): {
  url: string | undefined;
  customServerURL: string | undefined;
} {
  // Only fetch domain data when the toolset actually has a custom domain
  // configured. This avoids a ~1s request on pages like Home where most
  // toolsets don't use custom domains.
  const { domain } = useCustomDomain(!!toolset?.customDomainId);
  const project = useProject();

  if (!toolset) return { url: undefined, customServerURL: undefined };

  // Determine which server URL to use
  let customServerURL: string | undefined;
  if (domain && toolset.customDomainId && domain.id == toolset.customDomainId) {
    customServerURL = `https://${domain.domain}`;
  }

  const urlSuffix = mcpUrlSuffix(project, toolset);
  if (!urlSuffix) {
    return { url: undefined, customServerURL };
  }

  return {
    url: `${
      toolset.mcpSlug && customServerURL ? customServerURL : getServerURL()
    }/mcp/${urlSuffix}`,
    customServerURL,
  };
}

/**
 * Formats the legacy toolset address without resolving a server identity.
 * Returns undefined when the toolset has no routable MCP URL (no mcpSlug and
 * no default environment).
 */
export function internalMcpUrl(
  project: { slug: string },
  toolset: Pick<ToolsetEntry, "slug" | "mcpSlug" | "defaultEnvironmentSlug">,
): string | undefined {
  const suffix = mcpUrlSuffix(project, toolset);
  return suffix ? `${getServerURL()}/mcp/${suffix}` : undefined;
}

/**
 * Formats the resolved URL for an MCP endpoint registered under a custom
 * domain. MCP endpoints are addressed at `https://<domain>/mcp/<slug>` — the
 * `/mcp/` segment is implicit and shared by both platform and custom-domain
 * endpoints.
 */
export function customDomainMcpEndpointUrl(
  domain: string,
  slug: string,
): string {
  return `https://${domain}/mcp/${slug}`;
}

/** One address a server answers on, and what kind it is. */
export interface McpServerAddress {
  url: string;
  label: string;
}

/**
 * Every public address a server's endpoints give it: its custom domains
 * first, then the Speakeasy one. A custom domain still resolving is left out
 * rather than shown on the wrong host.
 */
export function useMcpEndpointAddresses(
  endpoints: McpEndpoint[],
): McpServerAddress[] {
  const hasCustom = endpoints.some((endpoint) => endpoint.customDomainId);
  const { domains } = useCustomDomains(hasCustom);
  return useMemo(() => {
    const custom: McpServerAddress[] = [];
    const platform: McpServerAddress[] = [];
    for (const endpoint of endpoints) {
      if (!endpoint.slug) continue;
      if (endpoint.customDomainId) {
        const match = domains.find((d) => d?.id === endpoint.customDomainId);
        if (match) {
          // A domain-root endpoint also answers at the domain itself.
          if (endpoint.isDomainRoot) {
            custom.push({
              url: `https://${match.domain}/`,
              label: "Custom domain",
            });
          }
          custom.push({
            url: customDomainMcpEndpointUrl(match.domain, endpoint.slug),
            label: "Custom domain",
          });
        }
      } else {
        platform.push({
          url: `${getServerURL()}/mcp/${endpoint.slug}`,
          label: "Speakeasy URL",
        });
      }
    }
    return [...custom, ...platform];
  }, [endpoints, domains]);
}
