import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/components/ui/Collapsible";
import { ChevronRight } from "lucide-react";
import { Checkbox } from "@/components/ui/Checkbox";
import { Skeleton } from "@/components/ui/Skeleton";
import { Text } from "@/components/ui/Text";
import { useSession } from "@/contexts/Auth";
import { useProjectSlugForRequests, useSdkClient } from "@/contexts/Sdk";
import {
  getHttpStatusCode,
  isGramSessionUnauthorizedError,
} from "@/lib/route-errors";
import { invalidateAgentPolicy } from "@/pages/agents/agent-policy-grants";
import type { AgentPolicyGrant } from "@gram/client/models/components/agentpolicygrant.js";
import type { AgentPolicySelector } from "@gram/client/models/components/agentpolicyselector.js";
import type { AgentPolicyGrantCheck } from "@gram/client/models/components/agentpolicygrantcheck.js";
import type { McpServer } from "@gram/client/models/components/mcpserver.js";
import { useAgent } from "@gram/client/react-query/agent.js";
import { useAgentsCreatePolicyGrantMutation } from "@gram/client/react-query/agentsCreatePolicyGrant.js";
import { useAgentsDeletePolicyGrantMutation } from "@gram/client/react-query/agentsDeletePolicyGrant.js";
import {
  invalidateAgentsListPolicyGrants,
  useAgentsListPolicyGrants,
} from "@gram/client/react-query/agentsListPolicyGrants.js";
import { useMcpServers } from "@gram/client/react-query/mcpServers.js";
import {
  invalidateResourceAudience,
  useResourceAudience,
} from "@gram/client/react-query/resourceAudience.js";
import {
  type QueryClient,
  useQueries,
  useQueryClient,
} from "@tanstack/react-query";
import { useState, type JSX } from "react";

const CHECK_BATCH_SIZE = 100;

/** Who lacks the access, or "refused" when the check itself was refused. */
type Limit = AgentPolicyGrantCheck["limitedBy"] | "refused";

const POLICY_CHECK_QUERY_KEY = "agent-policy-check";

type ConnectCheck = { allowed: boolean; limitedBy?: Limit };
import { toast } from "sonner";
import { agentConnectAccess, directServerConnectGrants } from "./kitMCPAccess";
import { Section } from "./PanelSection";

export function AssistantKitMCPAccess({
  agentId,
}: {
  agentId?: string;
}): JSX.Element {
  return (
    <Section title="MCP servers">
      {agentId ? (
        <ProjectMCPAccess key={agentId} agentId={agentId} />
      ) : (
        <Text small muted>
          Set up this assistant's agent identity to manage its MCP access.
        </Text>
      )}
    </Section>
  );
}

function ProjectMCPAccess({ agentId }: { agentId: string }) {
  const gramProject = useProjectSlugForRequests();
  const servers = useMcpServers({ gramProject }, undefined, {
    throwOnError: false,
  });
  const agent = useAgent({ id: agentId }, undefined, { throwOnError: false });
  const canWrite = agent.data?.permissions.write === true;
  const grants = useAgentsListPolicyGrants({ agentId }, undefined, {
    enabled: canWrite,
    throwOnError: false,
  });
  const limits = useConnectLimits(
    agentId,
    canWrite && !grants.isError ? grants.data : undefined,
    servers.data?.mcpServers ?? [],
  );
  const ownerName = agent.data?.ownerProfile?.displayName;

  if (servers.isError)
    return (
      <Text small muted>
        Couldn't load project MCP servers.
      </Text>
    );
  if (!servers.data)
    return <Skeleton label="Loading project MCP servers" className="h-8" />;
  const available = [...servers.data.mcpServers].sort((a, b) =>
    serverName(a).localeCompare(serverName(b)),
  );
  if (available.length === 0)
    return (
      <Text small muted>
        No MCP servers in this project.
      </Text>
    );

  return (
    <div className="space-y-2">
      <Text small muted>
        Check a server to give the agent direct Connect access. Access from
        other rules can remain after you uncheck it.
      </Text>
      {agent.isError || grants.isError ? (
        <Text small muted>
          Couldn't load the agent's direct grants.
        </Text>
      ) : agent.data && !canWrite ? (
        <Text small muted>
          Only people who can change this agent can edit its direct grants.
        </Text>
      ) : null}
      <ul className="divide-border divide-y">
        {available.map((server) => (
          <ProjectMCPAccessRow
            key={server.id}
            agentId={agentId}
            server={server}
            grants={canWrite && !grants.isError ? grants.data : undefined}
            pending={limits.pending.has(serverResourceId(server))}
            limitedBy={limits.refused.get(serverResourceId(server))}
            ownerName={ownerName}
          />
        ))}
      </ul>
    </div>
  );
}

function serverName(server: McpServer): string {
  return server.name ?? server.slug ?? server.id;
}

function serverResourceId(server: McpServer): string {
  return server.toolsetId ?? server.id;
}

function connectSelector(server: McpServer): AgentPolicySelector {
  return {
    resourceKind: "mcp",
    resourceId: serverResourceId(server),
    projectId: server.projectId,
  };
}

type ConnectLimits = {
  /** Servers whose answer has not arrived yet. */
  pending: Set<string>;
  /** Servers the agent cannot be given, and whose access is missing. */
  refused: Map<string, Limit>;
};

/** Asks the server, before anyone ticks a box, which servers the agent
 * cannot be given because the owner or the editor lacks full Connect on
 * them. A batch whose check fails leaves its servers to the save, which
 * still decides. */
function useConnectLimits(
  agentId: string,
  grants: AgentPolicyGrant[] | undefined,
  servers: McpServer[],
): ConnectLimits {
  const sdk = useSdkClient();
  const unchecked = grants
    ? servers.filter(
        (server) =>
          server.visibility !== "disabled" &&
          directServerConnectGrants(
            grants,
            server.projectId,
            serverResourceId(server),
          ).length === 0,
      )
    : [];
  // Wrappers of one toolset share its answer, so each is asked once.
  const unique = [
    ...new Map(
      unchecked.map((server) => [serverResourceId(server), server]),
    ).values(),
  ];
  const batches: McpServer[][] = [];
  for (let at = 0; at < unique.length; at += CHECK_BATCH_SIZE) {
    batches.push(unique.slice(at, at + CHECK_BATCH_SIZE));
  }
  const queryClient = useQueryClient();
  const checks = useQueries({
    queries: batches.map((batch) => ({
      queryKey: [
        POLICY_CHECK_QUERY_KEY,
        agentId,
        "mcp-connect",
        batch.map(serverResourceId),
      ],
      queryFn: async ({
        signal,
        queryKey,
      }): Promise<(ConnectCheck | undefined)[]> => {
        try {
          const { results } = await sdk.agents.checkPolicyGrants(
            {
              checkAgentPolicyGrantsForm: {
                agentId,
                policyGrants: batch.map((server) => ({
                  effect: "allow",
                  scope: "mcp:connect",
                  selector: connectSelector(server),
                })),
              },
            },
            undefined,
            { signal },
          );
          return results;
        } catch (error) {
          if (isGramSessionUnauthorizedError(error)) {
            throw error;
          }
          // The save is authorized the same way, so it would be refused too.
          if (getHttpStatusCode(error) === 403) {
            return batch.map(() => ({
              allowed: false,
              limitedBy: "refused" as const,
            }));
          }
          // A failed recheck proves nothing new, so each server keeps its
          // latest answer from any batch; with none, the save still decides.
          const latest = latestConnectChecks(queryClient, queryKey.slice(0, 3));
          return batch.map((server) => latest.get(serverResourceId(server)));
        }
      },
      retry: false,
      throwOnError: false,
    })),
  });
  const pending = new Set<string>();
  const refused = new Map<string, Limit>();
  batches.forEach((batch, b) => {
    const check = checks[b];
    // A refetch over a cached allow must not let a new grant through
    // before the fresh answer arrives.
    if (!check || check.isPending || check.isFetching || check.isPaused) {
      for (const server of batch) {
        pending.add(serverResourceId(server));
      }
      return;
    }
    check.data?.forEach((answer, i) => {
      const server = batch[i];
      if (server && answer && !answer.allowed) {
        refused.set(serverResourceId(server), answer.limitedBy);
      }
    });
  });
  return { pending, refused };
}

function latestConnectChecks(
  queryClient: QueryClient,
  prefix: readonly unknown[],
): Map<string, ConnectCheck> {
  const latest = new Map<string, ConnectCheck>();
  const cached = queryClient
    .getQueryCache()
    .findAll({ queryKey: prefix })
    .filter((query) => query.state.data !== undefined)
    .sort((a, b) => a.state.dataUpdatedAt - b.state.dataUpdatedAt);
  for (const query of cached) {
    const ids = query.queryKey[3] as string[];
    const answers = query.state.data as (ConnectCheck | undefined)[];
    ids.forEach((id, i) => {
      const answer = answers[i];
      if (answer) {
        latest.set(id, answer);
      }
    });
  }
  return latest;
}

function limitReason(
  limit: Limit,
  server: string,
  ownerName: string | undefined,
): string {
  if (limit === "refused") {
    return `${server} can't be given to the agent right now: the access check was refused.`;
  }
  if (limit === "owner") {
    const owner = ownerName ?? "This agent's owner";
    return `${owner} owns this agent and doesn't have full Connect access to ${server}, so the agent can't be given it.`;
  }
  return `You don't have full Connect access to ${server}, so you can't give it to the agent.`;
}

function ProjectMCPAccessRow({
  agentId,
  server,
  grants,
  pending,
  limitedBy,
  ownerName,
}: {
  agentId: string;
  server: McpServer;
  grants: AgentPolicyGrant[] | undefined;
  pending: boolean;
  limitedBy: Limit;
  ownerName: string | undefined;
}) {
  const session = useSession();
  const queryClient = useQueryClient();
  const resourceId = serverResourceId(server);
  const resource = { resourceKind: "mcp", resourceId } as const;
  const add = useAgentsCreatePolicyGrantMutation();
  const remove = useAgentsDeletePolicyGrantMutation();
  const [saving, setSaving] = useState(false);
  const direct = directServerConnectGrants(
    grants ?? [],
    server.projectId,
    resourceId,
  );
  const checked = direct.length > 0;
  const refused = !checked && limitedBy !== undefined;
  const awaitingCheck = !checked && pending;

  const save = async (next: boolean) => {
    if (!grants || saving || checked === next) return;
    setSaving(true);
    try {
      if (next) {
        await add.mutateAsync({
          request: {
            createAgentPolicyGrantForm: {
              agentId,
              effect: "allow",
              scope: "mcp:connect",
              selector: connectSelector(server),
            },
          },
        });
      } else {
        for (const { id: grantId, scope, selector } of direct) {
          await remove.mutateAsync({
            request: {
              deleteAgentPolicyGrantForm: {
                agentId,
                grantId,
                expectedPolicy: { scope, selector },
              },
            },
          });
        }
      }
    } catch {
      toast.error("Couldn't update the agent's Connect access.");
      // A refused save may mean access changed since the last check. Not
      // awaited, so a slow check never holds up the grant list refresh.
      void queryClient.invalidateQueries({
        queryKey: [POLICY_CHECK_QUERY_KEY, agentId],
      });
    } finally {
      await Promise.all([
        invalidateAgentsListPolicyGrants(queryClient, [{ agentId }]),
        invalidateResourceAudience(queryClient, [resource]),
        invalidateAgentPolicy(
          queryClient,
          session.activeOrganizationId,
          session.user.id,
          agentId,
        ),
      ]);
      setSaving(false);
    }
  };

  return (
    <li className="flex items-start gap-2 py-2">
      {grants !== undefined && (
        <Checkbox
          aria-label={`Direct Connect access to ${serverName(server)}`}
          checked={checked}
          disabled={
            saving ||
            refused ||
            awaitingCheck ||
            (server.visibility === "disabled" && !checked)
          }
          onCheckedChange={(value) => void save(value === true)}
        />
      )}
      <div className="min-w-0">
        <Text small>{serverName(server)}</Text>
        {refused ? (
          <Text small muted>
            {limitReason(limitedBy, serverName(server), ownerName)}
          </Text>
        ) : null}
        {server.visibility === "disabled" ? (
          <Text small muted>
            Server disabled
          </Text>
        ) : (
          <Collapsible>
            <CollapsibleTrigger
              aria-label={`Check agent access to ${serverName(server)}`}
              className="text-muted-foreground hover:text-foreground flex items-center gap-1 text-xs [&[data-state=open]>svg]:rotate-90"
            >
              <ChevronRight className="size-3" aria-hidden />
              Check agent access
            </CollapsibleTrigger>
            <CollapsibleContent>
              <AgentConnectAccess agentId={agentId} resourceId={resourceId} />
            </CollapsibleContent>
          </Collapsible>
        )}
      </div>
    </li>
  );
}

function AgentConnectAccess({
  agentId,
  resourceId,
}: {
  agentId: string;
  resourceId: string;
}): JSX.Element {
  const audience = useResourceAudience(
    { resourceKind: "mcp", resourceId },
    undefined,
    {
      retry: false,
      throwOnError: false,
    },
  );
  const access = audience.isError
    ? "Access unavailable"
    : audience.data
      ? agentConnectAccess(audience.data.entries, agentId)
      : "Checking access…";
  return (
    <Text small muted>
      Agent access: {access}
    </Text>
  );
}
