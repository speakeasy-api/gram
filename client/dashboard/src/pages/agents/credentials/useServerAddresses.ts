import { useSdkClient } from "@/contexts/Sdk";
import type { AgentServerAddresses } from "@gram/client/models/components/agentserveraddresses.js";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

/**
 * Where the addresses of an agent's servers stand:
 *
 * - `waiting`: not answered yet, so nothing is said about any server;
 * - `ready`: answered, and `byServer` holds every server the reader may see;
 * - `refused`: the reader may not see this agent's addresses;
 * - `failed`: the read failed.
 *
 * `byServer` is empty in every state but `ready`.
 */
export interface ServerAddressesState {
  status: "waiting" | "ready" | "refused" | "failed";
  byServer: ReadonlyMap<string, AgentServerAddresses>;
  retry: () => void;
}

// The most servers one request may name.
const PAGE = 100;

const NONE: ReadonlyMap<string, AgentServerAddresses> = new Map();

/**
 * The addresses an agent can call its servers at, as the server answers them:
 * each server's own address and the gateways that serve it. The runtime that
 * serves those addresses decides them, so nothing is worked out here.
 *
 * An answer is used only while it is the latest one. A read that fails, is
 * refused, or cannot leave (offline) shows no address at all, including for
 * servers an earlier read answered: that answer may no longer be true, and a
 * failure is not allowed to bring it back.
 */
export function useServerAddresses(
  agentId: string | undefined,
  serverIds: string[],
): ServerAddressesState {
  const client = useSdkClient();
  // The same servers in another order are the same question.
  const key = [...new Set(serverIds)].sort().join(",");
  const query = useQuery({
    queryKey: ["agent-server-addresses", agentId ?? null, key],
    enabled: !!agentId && key !== "",
    retry: false,
    throwOnError: false,
    // Read again each time the tab is opened or returned to: a server
    // disabled or a domain locked down elsewhere closes its address at once.
    staleTime: 0,
    refetchOnWindowFocus: true,
    queryFn: async () => {
      const ids = key.split(",");
      const pages: string[][] = [];
      for (let start = 0; start < ids.length; start += PAGE) {
        pages.push(ids.slice(start, start + PAGE));
      }
      // All or nothing: one page failing fails the read, so a list is never
      // part answered.
      const results = await Promise.all(
        pages.map((mcpServerIds) =>
          client.agents.listServerAddresses({
            listAgentServerAddressesForm: {
              agentId: agentId ?? "",
              mcpServerIds,
            },
          }),
        ),
      );
      return results.flatMap((result) => result.servers);
    },
  });

  const { refetch } = query;
  // A refetch that cannot leave may wait for good, so the answer it would
  // replace is not relied on. One under way settles within moments and its
  // last answer stands until then.
  const usable =
    query.isSuccess && !query.isError && query.fetchStatus !== "paused";
  const servers = usable ? query.data : undefined;
  const refused =
    query.isError &&
    query.error instanceof GramError &&
    query.error.statusCode === 403;
  const status: ServerAddressesState["status"] = servers
    ? "ready"
    : refused
      ? "refused"
      : query.isError
        ? "failed"
        : "waiting";

  return useMemo(
    () => ({
      status,
      byServer: servers
        ? new Map(servers.map((entry) => [entry.mcpServerId, entry]))
        : NONE,
      retry: () => void refetch(),
    }),
    [status, servers, refetch],
  );
}
