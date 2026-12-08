import { useNetworkIngressRollout } from "@/hooks/useNetworkIngressRollout";
import { privateMcpEndpointUrls } from "@/hooks/usePrivateMcpServerUrls";
import { customDomainMcpEndpointUrl } from "@/hooks/useToolsetUrl";
import { getServerURL } from "@/lib/utils";
import type { CustomDomain } from "@gram/client/models/components/customdomain.js";
import type { McpEndpoint } from "@gram/client/models/components/mcpendpoint.js";
import type { NetworkIngress } from "@gram/client/models/components/networkingress.js";
import { useListDomains } from "@gram/client/react-query/listDomains.js";
import { useMcpEndpoints } from "@gram/client/react-query/mcpEndpoints.js";
import { useNetworkIngress } from "@gram/client/react-query/networkIngress.js";
import { useMemo } from "react";
import type { ServerGateway } from "./useServerGateways";
import type { InventoryServer } from "./useServerInventory";

/** A gateway that serves a server, at an address an agent can call it on. */
export interface GatewayAddress {
  id: string;
  name: string;
  url: string;
}

/** Every address an agent can call a server at. */
export interface ReachableAddresses {
  /** The server's own address, absent when none can be shown to work. */
  server: string | undefined;
  gateways: GatewayAddress[];
  /** False while a read that decides the server's own address is out. */
  settled: boolean;
}

// A mode this build does not know is not one it can vouch for.
const answersPublic = (mode: string | undefined): boolean =>
  mode === "public_only" || mode === "dual";
const answersPrivate = (mode: string | undefined): boolean =>
  mode === "private_only" || mode === "dual";

// The Speakeasy hosts are closed to an organization's MCP traffic while its
// custom domain carries an IP allowlist, serving or not.
const speakeasyHostsClosed = (domains: CustomDomain[]): boolean =>
  domains.some((domain) => domain.ipAllowlist.length > 0);

// A custom domain is refused until it is verified and activated.
const servesMcp = (domain: CustomDomain | undefined): domain is CustomDomain =>
  domain !== undefined && domain.verified && domain.activated;

/**
 * The address the inventory gives for a server, when the same rules show it
 * is served. For a viewer who may read the server but not its project's
 * endpoints: the address is already theirs to see, and is checked rather
 * than rebuilt. A bare domain, with no endpoint path, is not vouched for.
 */
function listedAddress(
  url: string | undefined,
  mode: string | undefined,
  domains: CustomDomain[] | undefined,
): string | undefined {
  if (!url || !domains || !answersPublic(mode) || !URL.canParse(url)) {
    return undefined;
  }
  const { origin, hostname, pathname } = new URL(url);
  if (!pathname.startsWith("/mcp/")) return undefined;
  if (origin === new URL(getServerURL()).origin) {
    return speakeasyHostsClosed(domains) ? undefined : url;
  }
  return servesMcp(domains.find((domain) => domain.domain === hostname))
    ? url
    : undefined;
}

/**
 * The public address a set of endpoints serves on. A custom domain counts
 * only once it is verified and activated: until then it is refused. The
 * Speakeasy address counts only while the Speakeasy hosts are open.
 */
function publicAddress(
  endpoints: McpEndpoint[],
  domains: CustomDomain[],
): string | undefined {
  for (const endpoint of endpoints) {
    if (!endpoint.slug || !endpoint.customDomainId) continue;
    const domain = domains.find(
      (candidate) => candidate.id === endpoint.customDomainId,
    );
    // Always the endpoint's own path, also for the endpoint chosen as the
    // domain's root: the path serves as soon as the domain does, while the
    // bare domain serves only once its rewrite is live, which is not known
    // here.
    if (servesMcp(domain)) {
      return customDomainMcpEndpointUrl(domain.domain, endpoint.slug);
    }
  }
  if (speakeasyHostsClosed(domains)) return undefined;
  const platform = endpoints.find(
    (endpoint) => endpoint.slug && !endpoint.customDomainId,
  );
  return platform ? `${getServerURL()}/mcp/${platform.slug}` : undefined;
}

/**
 * One address for a set of endpoints: the public one where every mode given
 * answers on the public network, otherwise the private one where every mode
 * answers there. `domains` and `ingress` are absent until they are read.
 */
function reachableAddress(
  endpoints: McpEndpoint[],
  modes: Array<string | undefined>,
  domains: CustomDomain[] | undefined,
  ingress: NetworkIngress | undefined,
): string | undefined {
  const onPublic =
    domains && modes.every(answersPublic)
      ? publicAddress(endpoints, domains)
      : undefined;
  if (onPublic) return onPublic;
  return modes.every(answersPrivate)
    ? privateMcpEndpointUrls(ingress, endpoints)[0]
    : undefined;
}

/**
 * The addresses an agent can call a server at: the server's own, and one for
 * each gateway that serves it. An address is given only where the runtime
 * serves it:
 *
 * - on a network (public or private) that the server answers on, and for a
 *   gateway one that both answer on;
 * - on a custom domain only once it is verified and activated;
 * - on the Speakeasy host only while the organization's custom domain has no
 *   IP allowlist.
 *
 * An address that cannot be shown to work is left out, and so is every
 * address while the facts that decide it (the server's endpoints, the
 * organization's domains, its private network) are unread or unreadable.
 */
export function useReachableAddresses(
  server: InventoryServer,
  gateways: ServerGateway[],
): ReachableAddresses {
  // A toolset with no MCP server of its own answers at one public Speakeasy
  // address and has no endpoints to read.
  const toolset = server.kind === "Toolset";
  const serverMode = toolset ? "public_only" : server.networkAccessMode;
  const options = { retry: false, throwOnError: false };

  const endpointsQuery = useMcpEndpoints(
    { gramProject: server.projectSlug },
    undefined,
    {
      ...options,
      // The window the gateways' read of the same endpoints keeps.
      staleTime: 60_000,
      enabled: !toolset && server.projectSlug !== "",
    },
  );
  const serverEndpoints = useMemo(
    () =>
      endpointsQuery.isSuccess
        ? endpointsQuery.data.mcpEndpoints.filter(
            (endpoint) => endpoint.mcpServerId === server.id,
          )
        : undefined,
    [endpointsQuery.isSuccess, endpointsQuery.data, server.id],
  );

  const endpointsRefused = endpointsQuery.isError;

  const wantsPublic = answersPublic(serverMode);
  const wantsPrivate = answersPrivate(serverMode);
  // Read only once it succeeds: a request that has not answered, paused or
  // refused, says nothing about which hosts are open. Read again when the
  // viewer comes back to the window: an allowlist added elsewhere closes the
  // Speakeasy hosts at once.
  const domainsQuery = useListDomains(undefined, undefined, {
    ...options,
    staleTime: 0,
    refetchOnWindowFocus: true,
    enabled: wantsPublic,
  });
  // A refetch that cannot leave (offline) may wait for good, so the answer
  // it would replace is not relied on. One that is under way settles within
  // moments, and its last answer stands until then: dropping it would blink
  // every address off and on each time the viewer returns to the window.
  const domainsWaiting = domainsQuery.fetchStatus === "paused";
  const domains =
    wantsPublic && domainsQuery.isSuccess && !domainsWaiting
      ? domainsQuery.data.domains
      : undefined;
  const { canManageIngress } = useNetworkIngressRollout();
  const readsIngress = wantsPrivate && canManageIngress;
  const ingressQuery = useNetworkIngress(undefined, undefined, {
    ...options,
    enabled: readsIngress,
  });
  const ingress =
    readsIngress && ingressQuery.isSuccess
      ? ingressQuery.data?.ingress
      : undefined;

  const settled =
    (toolset || !endpointsQuery.isPending) &&
    (!wantsPublic || (!domainsQuery.isPending && !domainsWaiting)) &&
    (!readsIngress || !ingressQuery.isPending);

  return useMemo(() => {
    const own = toolset
      ? domains && !speakeasyHostsClosed(domains)
        ? server.mcpUrl
        : undefined
      : serverEndpoints
        ? reachableAddress(serverEndpoints, [serverMode], domains, ingress)
        : endpointsRefused
          ? listedAddress(server.mcpUrl, serverMode, domains)
          : undefined;
    return {
      server: own,
      gateways: gateways.flatMap((gateway) => {
        const url = reachableAddress(
          gateway.endpoints,
          [serverMode, gateway.networkAccessMode],
          domains,
          ingress,
        );
        return url ? [{ id: gateway.id, name: gateway.name, url }] : [];
      }),
      settled,
    };
  }, [
    toolset,
    server.mcpUrl,
    serverEndpoints,
    endpointsRefused,
    serverMode,
    gateways,
    domains,
    ingress,
    settled,
  ]);
}
