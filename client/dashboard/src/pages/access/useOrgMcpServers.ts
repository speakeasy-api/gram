import { useOrganization } from "@/contexts/Auth";
import { useSdkClient } from "@/contexts/Sdk";
import { getServerURL } from "@/lib/utils";
import { useListMcpServersForOrg } from "@gram/client/react-query/listMcpServersForOrg.js";
import { useListToolsetsForOrg } from "@gram/client/react-query/listToolsetsForOrg.js";
import { buildMetaMcpServersQuery } from "@gram/client/react-query/metaMcpServers.js";
import type { ListMetaMcpServersResult } from "@gram/client/models/components/listmetamcpserversresult.js";
import { useQueries, type UseQueryResult } from "@tanstack/react-query";
import { useMemo } from "react";

import {
  mergeGatewaysIntoGroups,
  mergeMcpServersIntoGroups,
  type GatewayRow,
  type ServerGroup,
} from "./serverMerge";

export interface OrgMcpServers {
  /**
   * The org's servers, or empty until every listing has succeeded (servers,
   * toolsets and, when asked for, each project's gateways). The reads are
   * parts of one inventory: serving some while another failed would let a
   * picker narrow a grant against servers it cannot see, so a partial
   * inventory is published as no inventory.
   */
  groups: ServerGroup[];
  /**
   * Whether `groups` is authoritative. An empty `groups` means "this
   * organization has no grantable servers" only when this is true; callers
   * that narrow a grant must not treat a pending or failed read as an empty
   * inventory.
   */
  settled: boolean;
  /**
   * A listing failed while the inventory was actually being read. `groups`
   * is empty and narrowing must be withheld. Always false when disabled.
   */
  isError: boolean;
  /** Retry every listing; used to recover from a transient read failure. */
  refetch: () => void;
}

const NO_GATEWAYS: GatewayRow[] = [];

function combineGatewayLists(
  results: UseQueryResult<ListMetaMcpServersResult>[],
) {
  return {
    rows: results.flatMap((result) => result.data?.metaMcpServers ?? []),
    succeeded: results.every((result) => result.isSuccess),
    failed: results.some((result) => result.isError),
    refetch: () => {
      for (const result of results) void result.refetch();
    },
  };
}

/**
 * The org's MCP servers as the grant pickers see them: toolset entries keyed
 * by the id a `mcp` selector must carry, with mcp_servers rows folded in.
 * Shared by the role grant picker and the agent credential grant editor.
 * `includeGateways` adds each project's gateways, for the role editor: a
 * gateway is read through a grant on its own id, which nothing else lists.
 */
export function useOrgMcpServers(
  enabled: boolean,
  { includeGateways = false }: { includeGateways?: boolean } = {},
): OrgMcpServers {
  const organization = useOrganization();
  const sdk = useSdkClient();
  // A failed inventory read is a safe empty inventory for both pickers, which
  // report it through `settled`; it must not escalate to the page error
  // boundary via the shared query error policy.
  const toolsets = useListToolsetsForOrg(undefined, undefined, {
    enabled,
    throwOnError: false,
  });
  const mcpServers = useListMcpServersForOrg(undefined, undefined, {
    enabled,
    throwOnError: false,
  });
  // There is no org-wide gateway list, so each project is read on its own.
  const gateways = useQueries({
    queries: organization.projects.map((project) => {
      const query = buildMetaMcpServersQuery(sdk, {
        gramProject: project.slug,
      });
      return {
        ...query,
        // A slug can be reused after a project is deleted; the id cannot.
        queryKey: [...query.queryKey, organization.id, project.id],
        enabled: enabled && includeGateways,
        throwOnError: false,
      };
    }),
    combine: combineGatewayLists,
  });
  const gatewayRows = includeGateways ? gateways.rows : NO_GATEWAYS;
  const gatewaysSucceeded = !includeGateways || gateways.succeeded;
  const gatewaysFailed = includeGateways && gateways.failed;
  const data = toolsets.data;
  const mcpServersData = mcpServers.data;

  const groups = useMemo((): ServerGroup[] => {
    const projectInfo = new Map(
      organization.projects.map((p) => [p.id, { name: p.name, slug: p.slug }]),
    );
    const baseUrl = getServerURL();
    const byProject = new Map<string, ServerGroup>();
    const mcpDisabled = new Set<string>();
    for (const t of data?.toolsets ?? []) {
      // A toolset with MCP switched off serves nothing, so an mcp grant naming
      // it could never take effect. Absent stays listed: only an explicit
      // false is a decision.
      if (t.mcpEnabled === false) {
        mcpDisabled.add(t.id);
        continue;
      }
      const project = projectInfo.get(t.projectId);
      const projectName = project?.name ?? "Unknown";
      let group = byProject.get(t.projectId);
      if (!group) {
        group = { projectId: t.projectId, projectName, servers: [] };
        byProject.set(t.projectId, group);
      }
      const fullUrl = t.mcpSlug
        ? `${baseUrl}/mcp/${t.mcpSlug}`
        : `${baseUrl}/mcp/${project?.slug ?? ""}/${t.slug}/${t.defaultEnvironmentSlug ?? ""}`;
      const mcpUrl = fullUrl.replace(/^https?:\/\//, "");
      const tools = t.tools.map((tool) => ({
        id: tool.id,
        name: tool.name,
        type: tool.type,
        httpMethod: tool.httpMethod,
        annotations: tool.annotations,
      }));
      // Skip servers with nothing grantable.
      if (tools.length === 0) continue;
      group.servers.push({
        id: t.id,
        name: t.name,
        slug: mcpUrl,
        mcpSlug: t.mcpSlug ?? undefined,
        tools,
        dynamicTools: false,
        remoteBacked: false,
      });
    }
    // Fold in mcp_servers rows (remote/tunneled and toolset-backed servers
    // the toolset list doesn't cover). See serverMerge.ts for the grant id
    // invariant this maintains. The merge only skips rows it has already seen,
    // so a disabled toolset skipped above would otherwise return through its
    // own mcp_servers row — drop those rows before merging.
    const mcpServerRows = (mcpServersData?.mcpServers ?? []).filter(
      (row) => !(row.toolsetId && mcpDisabled.has(row.toolsetId)),
    );
    const projectNames = new Map(
      organization.projects.map((p) => [p.id, p.name]),
    );
    return mergeGatewaysIntoGroups(
      mergeMcpServersIntoGroups(
        [...byProject.values()],
        mcpServerRows,
        projectNames,
      ),
      gatewayRows,
      projectNames,
    );
  }, [data, mcpServersData, gatewayRows, organization.projects]);

  // A refetch that has not landed yet keeps the last complete inventory: it may
  // be stale, but every id in it was real, so the worst case is a narrower
  // grant than intended — and issuance revalidates. A refetch that FAILS flips
  // isError and withdraws the inventory immediately.
  const settled =
    toolsets.isSuccess &&
    mcpServers.isSuccess &&
    gatewaysSucceeded &&
    !toolsets.isError &&
    !mcpServers.isError &&
    !gatewaysFailed;
  return {
    groups: settled ? groups : [],
    settled,
    // A disabled query keeps its cached error, so a failed MCP read would
    // otherwise still be reported to a caller that is not asking for the
    // inventory at all — e.g. a project-scoped grant drawer.
    isError:
      enabled && (toolsets.isError || mcpServers.isError || gatewaysFailed),
    refetch: () => {
      void toolsets.refetch();
      void mcpServers.refetch();
      if (includeGateways) gateways.refetch();
    },
  };
}
