import { firstPartyConnectUrl, getServerURL } from "@/lib/utils";
import { useQueries, useQuery } from "@tanstack/react-query";
import { useSdkClient } from "@/contexts/Sdk";
import { useOrganization, useSession } from "@/contexts/Auth";
import { mcpUrlSuffix } from "@/hooks/useToolsetUrl";
import { isKnownEnumValue } from "@/lib/enum";
import { McpServerVisibility } from "@gram/client/models/components/mcpserver.js";
import { useListMcpServersForOrg } from "@gram/client/react-query/listMcpServersForOrg.js";
import { useListToolsetsForOrg } from "@gram/client/react-query/listToolsetsForOrg.js";

/**
 * One MCP server as the provisioning flow needs it: what to show in a row and
 * what a grant has to name. Servers the gateway cannot serve an API key for
 * (unproxied, disabled, or in a project with no slug) never enter the list —
 * offering them would produce a key that cannot reach them.
 */
export interface InventoryServer {
  id: string;
  /** The id a policy selector names, which for a toolset is the toolset. */
  resourceId: string;
  name: string;
  /** The path under /mcp/ the server answers on. */
  slug: string;
  /**
   * The absolute URL a runtime calls this server at, or absent when it has no
   * addressable endpoint.
   */
  mcpUrl?: string;
  /**
   * Which of the public and private networks the server answers on. A gateway
   * reaches it only on a network both of them answer on.
   */
  networkAccessMode?: string;
  upstreamUrl?: string;
  description?: string;
  toolsetSlug?: string;
  recentToolCalls?: number;
  projectId: string;
  projectName: string;
  projectSlug: string;
  /**
   * The server's inbound session issuer, when it has one. An issuer can be
   * shared across the organization, so whether the server asks each person
   * to sign in comes from its own auth clients (see offersPersonalSignIn).
   */
  issuerId?: string;
  activityTarget?: string;
  connectUrl?: string;
  kind: "Hosted" | "Remote" | "Tunneled" | "Toolset";
}

export interface ServerInventory {
  servers: InventoryServer[];
  isLoading: boolean;
  isError: boolean;
  refetch: () => void;
}

/**
 * An MCP path on this deployment as an absolute URL. A runtime calls it from
 * outside the browser, so a path relative to the dashboard is no use to it;
 * getServerURL is empty when the build leaves it unset, and then the current
 * origin is what serves MCP.
 */
function platformMcpUrl(path: string): string {
  return new URL(`/mcp/${path}`, getServerURL() || window.location.origin).href;
}

export function useServerInventory({
  lookupOnly = false,
}: {
  /**
   * Only what finding a server by id needs. Skips the activity counts and
   * upstream URLs, which only the provisioning listing shows.
   */
  lookupOnly?: boolean;
} = {}): ServerInventory {
  const organization = useOrganization();
  const { user } = useSession();
  const sdk = useSdkClient();
  // One org-wide read rather than one per project: an organization with many
  // projects otherwise sent a burst of parallel telemetry reads.
  const activity = useQuery({
    // Per caller: the server filters it to the projects they can read.
    queryKey: ["agent-server-activity", organization.id, user.id],
    queryFn: ({ signal }) =>
      sdk.telemetry.getOrgMcpServerActivity(
        { getMcpServerActivityPayload: { recentWindowDays: 1 } },
        undefined,
        { signal },
      ),
    enabled: !lookupOnly,
    retry: false,
    throwOnError: false,
    staleTime: 60_000,
  });
  const calls = new Map<string, number>();
  for (const project of activity.data?.projects ?? []) {
    for (const row of project.activity) {
      calls.set(
        `${project.projectId}:${row.targetType}:${row.targetId}`,
        row.recentToolCalls,
      );
    }
  }
  const toolsets = useListToolsetsForOrg(undefined, undefined, {
    retry: false,
    throwOnError: false,
  });
  const servers = useListMcpServersForOrg(undefined, undefined, {
    retry: false,
    throwOnError: false,
  });

  const remoteSources = useQueries({
    queries: (organization.projects ?? [])
      .filter((project) => project.slug)
      .map((project) => ({
        queryKey: ["agent-remote-server-urls", organization.id, project.id],
        queryFn: ({ signal }: { signal: AbortSignal }) =>
          sdk.remoteMcp.listServers({ gramProject: project.slug }, undefined, {
            signal,
          }),
        enabled: !lookupOnly,
        retry: false,
        throwOnError: false,
        staleTime: 60_000,
      })),
  });
  const upstreamUrls = new Map(
    remoteSources.flatMap((query) =>
      (query.data?.remoteMcpServers ?? []).map(
        (server) => [server.id, server.url] as const,
      ),
    ),
  );

  const projects = new Map(
    (organization.projects ?? []).map((project) => [project.id, project]),
  );
  const servableServers = (servers.data?.mcpServers ?? []).filter(
    (server) =>
      !server.unproxiedMcpServerId &&
      isKnownEnumValue(McpServerVisibility, server.visibility) &&
      server.visibility !== "disabled" &&
      Boolean(projects.get(server.projectId)?.slug),
  );
  // A toolset already exposed as an MCP server would otherwise appear twice,
  // once under each name. Only a wrapper that is itself servable stands in for
  // the toolset: a disabled one would otherwise take the toolset off the list
  // with it, leaving nothing to provision.
  const servedToolsets = new Set(
    servableServers.flatMap((server) =>
      server.toolsetId ? [server.toolsetId] : [],
    ),
  );

  const inventory: InventoryServer[] = [
    ...servableServers.map((server) => ({
      id: server.id,
      resourceId: server.toolsetId ?? server.id,
      connectUrl: firstPartyConnectUrl(
        server.platformEndpointSlug
          ? `${getServerURL()}/mcp/${server.platformEndpointSlug}`
          : server.primaryEndpointUrl,
      ),
      // The server's own public URL first: on a custom domain it is the one
      // the server answers on, and a lockdown can refuse the platform host.
      mcpUrl:
        server.primaryEndpointUrl ??
        (server.platformEndpointSlug
          ? platformMcpUrl(server.platformEndpointSlug)
          : undefined),
      networkAccessMode: server.networkAccessMode,
      activityTarget: server.toolsetId
        ? `hosted_mcp_server:${toolsets.data?.toolsets?.find((toolset) => toolset.id === server.toolsetId)?.slug ?? ""}`
        : `tunneled_mcp_server:${server.slug ?? ""}`,
      upstreamUrl: server.remoteMcpServerId
        ? upstreamUrls.get(server.remoteMcpServerId)
        : undefined,
      description: server.toolset?.description,
      name: server.name ?? server.slug ?? "Unnamed server",
      slug: server.slug ?? "",
      projectId: server.projectId,
      projectName: projects.get(server.projectId)?.name ?? "",
      projectSlug: projects.get(server.projectId)?.slug ?? "",
      issuerId: server.userSessionIssuerId,
      kind: server.unproxiedMcpServerId
        ? ("Hosted" as const)
        : server.tunneledMcpServerId
          ? ("Tunneled" as const)
          : server.remoteMcpServerId
            ? ("Remote" as const)
            : ("Hosted" as const),
    })),
    ...(toolsets.data?.toolsets ?? [])
      .filter(
        (toolset) =>
          toolset.mcpEnabled === true && !servedToolsets.has(toolset.id),
      )
      .map((toolset) => {
        const projectSlug = projects.get(toolset.projectId)?.slug ?? "";
        const slug = mcpUrlSuffix({ slug: projectSlug }, toolset) ?? "";
        return {
          id: toolset.id,
          resourceId: toolset.id,
          activityTarget: `hosted_mcp_server:${toolset.slug}`,
          name: toolset.name,
          toolsetSlug: toolset.slug,
          // A toolset answers on its own mcpSlug, or on the legacy
          // project/toolset/environment route — never on the toolset slug by
          // itself, so the shared resolver decides the path.
          slug,
          mcpUrl: slug ? platformMcpUrl(slug) : undefined,
          projectId: toolset.projectId,
          projectName: projects.get(toolset.projectId)?.name ?? "",
          projectSlug,
          issuerId: undefined,
          kind: "Toolset" as const,
        };
      })
      // Both have to hold: the resolver returns nothing for a toolset that
      // answers on no route, and offering one would issue a key for an
      // endpoint the agent cannot reach.
      .filter(
        (toolset) => Boolean(toolset.projectSlug) && Boolean(toolset.slug),
      ),
  ];

  // A project the read could not answer for stays unmeasured, not zero.
  const measuredProjects = new Set(
    (activity.data?.projects ?? []).map((project) => project.projectId),
  );
  for (const server of inventory) {
    server.recentToolCalls = measuredProjects.has(server.projectId)
      ? (calls.get(`${server.projectId}:${server.activityTarget}`) ?? 0)
      : undefined;
  }

  return {
    servers: inventory.sort(
      (a, b) =>
        (calls.get(`${b.projectId}:${b.activityTarget}`) ?? 0) -
          (calls.get(`${a.projectId}:${a.activityTarget}`) ?? 0) ||
        a.name.localeCompare(b.name) ||
        a.id.localeCompare(b.id),
    ),
    isLoading: toolsets.isLoading || servers.isLoading,
    isError: toolsets.isError || servers.isError,
    refetch: () => {
      void toolsets.refetch();
      void servers.refetch();
      // refetch() runs even a disabled query.
      if (lookupOnly) return;
      for (const query of remoteSources) void query.refetch();
      void activity.refetch();
    },
  };
}
