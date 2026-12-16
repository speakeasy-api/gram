import { useOrganization } from "@/contexts/Auth";
import { getServerURL } from "@/lib/utils";
import { queryKeyListMcpServersForOrg } from "@gram/client/react-query/listMcpServersForOrg.core.js";
import { useListMcpServersForOrg } from "@gram/client/react-query/listMcpServersForOrg.js";
import { queryKeyListMetaMcpServersForOrg } from "@gram/client/react-query/listMetaMcpServersForOrg.core.js";
import { useListMetaMcpServersForOrg } from "@gram/client/react-query/listMetaMcpServersForOrg.js";
import { queryKeyListToolsetsForOrg } from "@gram/client/react-query/listToolsetsForOrg.core.js";
import { useListToolsetsForOrg } from "@gram/client/react-query/listToolsetsForOrg.js";
import { useQueryClient, type QueryKey } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";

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
  /**
   * Server / toolset IDs that exist in the org (e.g. toolsets with MCP
   * switched off or zero tools) and are intentionally omitted from `groups`.
   * Rules naming these IDs are preserved and must not be offered for
   * "deleted server" cleanup.
   */
  disabledServerIds?: ReadonlySet<string>;
  /** Retry every listing; used to recover from a transient read failure. */
  refetch: () => void;
}

const NO_GATEWAYS: GatewayRow[] = [];

/**
 * The org's MCP servers as the grant pickers see them: toolset entries keyed
 * by the id a `mcp` selector must carry, with mcp_servers rows folded in.
 * Shared by the role grant picker and the agent credential grant editor.
 * `includeGateways` adds every gateway in the org, for the role editor: a
 * gateway is read through a grant on its own id, which nothing else lists.
 * The gateway list is the org-wide one, not the editor's own readable list,
 * because narrowing a wide grant keeps only the gateways it knows about.
 */
export function useOrgMcpServers(
  enabled: boolean,
  { includeGateways = false }: { includeGateways?: boolean } = {},
): OrgMcpServers {
  const organization = useOrganization();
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
  const gatewaysWanted = enabled && includeGateways;
  const gateways = useListMetaMcpServersForOrg(undefined, undefined, {
    enabled: gatewaysWanted,
    throwOnError: false,
  });
  // Creating or deleting a server or gateway does not refresh these lists, so
  // a cached copy can miss a new one, and narrowing a wide grant from it would
  // silently drop it. Each opening cancels any read already in flight, since
  // it may have started before the opening, then reads every list again; the
  // inventory settles only once those reads succeed. A dialog that stays
  // mounted between openings counts each one.
  const queryClient = useQueryClient();
  const [freshOpening, setFreshOpening] = useState(false);
  // A background refetch can clear a query's error without settling the
  // opening, so the failed opening has to keep offering Retry on its own.
  const [openingFailed, setOpeningFailed] = useState(false);
  const openingRef = useRef(0);
  const refetchToolsets = toolsets.refetch;
  const refetchMcpServers = mcpServers.refetch;
  const refetchGateways = gateways.refetch;
  const readAll = useCallback(() => {
    // Each read, Retry included, is its own opening, so a superseded read can
    // neither settle the inventory nor report a failure over a newer one.
    const opening = ++openingRef.current;
    setFreshOpening(false);
    setOpeningFailed(false);
    const reread = async (
      queryKey: QueryKey,
      refetch: () => Promise<{ isSuccess: boolean }>,
    ) => {
      await queryClient.cancelQueries({ queryKey });
      return (await refetch()).isSuccess;
    };
    void Promise.all([
      reread(queryKeyListToolsetsForOrg({}), refetchToolsets),
      reread(queryKeyListMcpServersForOrg({}), refetchMcpServers),
      gatewaysWanted
        ? reread(queryKeyListMetaMcpServersForOrg({}), refetchGateways)
        : true,
    ]).then((succeeded) => {
      if (opening !== openingRef.current) return;
      const allSucceeded = succeeded.every(Boolean);
      setFreshOpening(allSucceeded);
      setOpeningFailed(!allSucceeded);
    });
  }, [
    gatewaysWanted,
    queryClient,
    refetchToolsets,
    refetchMcpServers,
    refetchGateways,
  ]);
  useEffect(() => {
    if (enabled) {
      readAll();
      return;
    }
    openingRef.current += 1;
    setFreshOpening(false);
    setOpeningFailed(false);
  }, [enabled, readAll]);
  const gatewayRows = includeGateways
    ? (gateways.data?.metaMcpServers ?? NO_GATEWAYS)
    : NO_GATEWAYS;
  const gatewaysSucceeded = !includeGateways || gateways.isSuccess;
  const gatewaysFailed = includeGateways && gateways.isError;
  const data = toolsets.data;
  const mcpServersData = mcpServers.data;

  const { groups, disabledServerIds } = useMemo((): {
    groups: ServerGroup[];
    disabledServerIds: Set<string>;
  } => {
    const projectInfo = new Map(
      organization.projects.map((p) => [p.id, { name: p.name, slug: p.slug }]),
    );
    const baseUrl = getServerURL();
    const byProject = new Map<string, ServerGroup>();
    const mcpDisabled = new Set<string>();
    const omittedIds = new Set<string>();
    for (const t of data?.toolsets ?? []) {
      // A toolset with MCP switched off serves nothing, so an mcp grant naming
      // it could never take effect. Absent stays listed: only an explicit
      // false is a decision.
      if (t.mcpEnabled === false) {
        mcpDisabled.add(t.id);
        omittedIds.add(t.id);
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
      if (tools.length === 0) {
        omittedIds.add(t.id);
        continue;
      }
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
    const mcpServerRows = (mcpServersData?.mcpServers ?? []).filter((row) => {
      if (row.toolsetId && mcpDisabled.has(row.toolsetId)) {
        omittedIds.add(row.id);
        return false;
      }
      return true;
    });
    const projectNames = new Map(
      organization.projects.map((p) => [p.id, p.name]),
    );
    const merged = mergeGatewaysIntoGroups(
      mergeMcpServersIntoGroups(
        [...byProject.values()],
        mcpServerRows,
        projectNames,
      ),
      gatewayRows,
      projectNames,
    );
    for (const g of merged) {
      for (const s of g.servers) {
        omittedIds.delete(s.id);
      }
    }
    return { groups: merged, disabledServerIds: omittedIds };
  }, [data, mcpServersData, gatewayRows, organization.projects]);

  // A background refetch after the opening read keeps that inventory, which
  // already has everything created before the editor opened. A refetch that
  // FAILS flips isError and withdraws the inventory immediately.
  const settled =
    freshOpening &&
    toolsets.isSuccess &&
    mcpServers.isSuccess &&
    gatewaysSucceeded &&
    !toolsets.isError &&
    !mcpServers.isError &&
    !gatewaysFailed;
  return {
    groups: settled ? groups : [],
    disabledServerIds: settled ? disabledServerIds : new Set(),
    settled,
    // A disabled query keeps its cached error, so a failed MCP read would
    // otherwise still be reported to a caller that is not asking for the
    // inventory at all — e.g. a project-scoped grant drawer.
    isError:
      enabled &&
      (openingFailed ||
        toolsets.isError ||
        mcpServers.isError ||
        gatewaysFailed),
    refetch: readAll,
  };
}
