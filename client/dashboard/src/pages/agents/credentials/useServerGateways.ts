import { useSdkClient } from "@/contexts/Sdk";
import type { McpEndpoint } from "@gram/client/models/components/mcpendpoint.js";
import { useMcpEndpoints } from "@gram/client/react-query/mcpEndpoints.js";
import { buildMetaMcpMembersQuery } from "@gram/client/react-query/metaMcpMembers.core.js";
import { useMetaMcpServers } from "@gram/client/react-query/metaMcpServers.js";
import { useQueries } from "@tanstack/react-query";
import { useMemo } from "react";

/** A gateway that serves a server, and the endpoints it answers on. */
export interface ServerGateway {
  id: string;
  name: string;
  endpoints: McpEndpoint[];
  /** Which of the public and private networks the gateway answers on. */
  networkAccessMode: string;
}

// Gateway membership changes rarely, and every row of a list asks for it.
const STALE_TIME = 60_000;

/**
 * The gateways in a project, by the server each one serves. An agent that may
 * call a server reaches it at the address of every gateway that serves it, as
 * well as at the server's own.
 *
 * It reads the project's gateways and endpoints once, then one member list
 * per gateway. Whatever the viewer may not read, or that fails to load, is
 * left out: the server's own address is still true without it. That holds for
 * a read that worked before and is refused now, whose earlier answer is no
 * longer the viewer's to see. It reports no loading state because nothing
 * waits on it: a gateway joins a server's line when it is known.
 */
export function useServerGateways(
  projectSlug: string,
): ReadonlyMap<string, ServerGateway[]> {
  const client = useSdkClient();
  const enabled = projectSlug !== "";
  const options = { enabled, retry: false, throwOnError: false };
  // Read fresh each time the list is opened: a gateway's member count decides
  // whether its members are asked for, and adding a gateway's first member
  // elsewhere does not refresh this list.
  const gatewaysQuery = useMetaMcpServers(
    { gramProject: projectSlug },
    undefined,
    { ...options, staleTime: 0 },
  );
  const endpointsQuery = useMcpEndpoints(
    { gramProject: projectSlug },
    undefined,
    { ...options, staleTime: STALE_TIME },
  );
  const gatewayList = gatewaysQuery.isError
    ? undefined
    : gatewaysQuery.data?.metaMcpServers;
  const endpointList = endpointsQuery.isError
    ? undefined
    : endpointsQuery.data?.mcpEndpoints;
  const gateways = useMemo(
    () =>
      (gatewayList ?? []).filter(
        // A disabled gateway answers nobody, and one known to be empty
        // serves nothing worth asking about.
        (gateway) =>
          gateway.visibility !== "disabled" && gateway.memberCount !== 0,
      ),
    [gatewayList],
  );
  const memberQueries = useQueries({
    queries: gateways.map((gateway) => ({
      ...buildMetaMcpMembersQuery(client, {
        metaMcpServerId: gateway.id,
        gramProject: projectSlug,
      }),
      ...options,
      staleTime: STALE_TIME,
    })),
  });

  // The query results are new objects on every render; their data is not. A
  // refused refetch keeps the data it had, so the status is part of the key.
  const members = memberQueries.map((query) =>
    query.isError ? undefined : query.data,
  );
  const membersKey = memberQueries
    .map((query) => `${query.status}:${query.dataUpdatedAt}`)
    .join();
  return useMemo(() => {
    const result = new Map<string, ServerGateway[]>();
    gateways.forEach((gateway, index) => {
      const endpoints = (endpointList ?? []).filter(
        (endpoint) => endpoint.metaMcpServerId === gateway.id,
      );
      for (const member of members[index]?.members ?? []) {
        const serving = result.get(member.mcpServerId) ?? [];
        serving.push({
          id: gateway.id,
          name: gateway.name,
          endpoints,
          networkAccessMode: gateway.networkAccessMode,
        });
        result.set(member.mcpServerId, serving);
      }
    });
    for (const serving of result.values()) {
      serving.sort((a, b) => a.name.localeCompare(b.name));
    }
    return result;
    // eslint-disable-next-line react-hooks/exhaustive-deps -- members is keyed by membersKey
  }, [gateways, endpointList, membersKey]);
}
