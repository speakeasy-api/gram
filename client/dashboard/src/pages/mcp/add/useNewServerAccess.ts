import { useIsSupportSession } from "@/hooks/useIsSupportSession";
import { useOrganization, useProject, useUser } from "@/contexts/Auth";
import { useSdkClient } from "@/contexts/Sdk";
import { useRBAC } from "@/hooks/useRBAC";
import { useResourceAudience } from "@gram/client/react-query/resourceAudience.js";
import { useState } from "react";
import {
  accessPicks,
  agentPickerLimits,
  agentsUsingEveryServer,
  audienceAfterCreate,
  everyServerRulesWithoutAgentUse,
  nobodyCanConnect,
  type NewServerAccessPicked,
  type NewServerAccessPicker,
  type NewServerAccessRow,
} from "./newServerAccess";

export type NewServerAccessOutcome =
  | { status: "skipped" }
  | { status: "shared"; count: number }
  | { status: "failed"; message: string };

/**
 * The Access section of a create-server form: who can use, view and manage
 * the server, each picked as roles, people or (for use) agents. The server's
 * own grant for its creator is written by the create call (Manage, and Connect
 * only when they pick themselves under use); everyone else an org admin picks
 * needs the server's id, so `applyTo` saves them only after it exists. A
 * failure there never undoes the server and is returned for the caller to
 * show, since they can be added again from its Team access tab.
 */
export interface NewServerAccess {
  status: "loading" | "ready" | "failed";
  blocked: { manage: boolean; connect: boolean };
  /** Whether the creator picked themselves under use, and may. */
  creatorConnects: boolean;
  /** The creator's principal URN; always shown under manage. */
  creatorKey: string;
  /** People, roles and everyone that a rule on every server reaches. */
  everyServerRules: NewServerAccessRow[];
  /** Agents whose own rule on every server lets them use it. */
  everyServerAgents: NewServerAccessRow[];
  /** What the picker withholds or marks as covered among agents. */
  agentPicker: ReturnType<typeof agentPickerLimits>;
  agentsOffered: boolean;
  /** Who is picked in each box; manage leaves out the creator. */
  picked: NewServerAccessPicked;
  setPicked: (picker: NewServerAccessPicker, principalUrns: string[]) => void;
  /** No person or agent could connect, after blocks; false until loaded. */
  nobodyCanConnect: boolean;
  /** Org admins can name roles and people on a server; others only see. */
  canShare: boolean;
  /**
   * Holds submit until the preview has answered, so nobody creates a server
   * without seeing who it reaches, and while the creator is blocked from
   * managing servers here. A failed preview does not hold it.
   */
  validation: { ok: boolean };
  applyTo: (resourceId: string) => Promise<NewServerAccessOutcome>;
}

export function useNewServerAccess(): NewServerAccess {
  const client = useSdkClient();
  const project = useProject();
  const organization = useOrganization();
  const { hasScope } = useRBAC();
  const isSupportSession = useIsSupportSession();
  const canShare = !isSupportSession && hasScope("org:admin", organization.id);
  const preview = useResourceAudience(
    { resourceKind: "mcp", projectId: project.id },
    undefined,
    { throwOnError: false },
  );
  // A failed refresh keeps the last result in data; none of it is current.
  const answer = preview.isError ? undefined : preview.data;
  const user = useUser();
  const creatorKey = `user:${user.id}`;
  const [picked, setPickedState] = useState<NewServerAccessPicked>({
    use: [],
    view: [],
    manage: [],
  });
  // Only an org admin can name others on a server, so anyone else's picks
  // stop at themselves.
  const picks = canShare ? accessPicks(picked, creatorKey) : [];

  const blocked = {
    manage: answer?.creatorBlocks?.manage ?? false,
    connect: answer?.creatorBlocks?.connect ?? false,
  };

  const connects = picked.use.includes(creatorKey) && !blocked.connect;
  const agents = agentsUsingEveryServer(answer?.entries ?? []);

  const applyTo = async (
    resourceId: string,
  ): Promise<NewServerAccessOutcome> => {
    if (picks.length === 0) return { status: "skipped" };
    try {
      const current = await client.access.listResourceAudience({
        resourceKind: "mcp",
        resourceId,
      });
      await client.access.setResourceAudience({
        setResourceAudienceForm: {
          resourceKind: "mcp",
          resourceId,
          entries: audienceAfterCreate(
            current.entries.filter((entry) => entry.appliesTo === "resource"),
            picks,
          ),
          expectedVersion: current.version,
        },
      });
      return { status: "shared", count: picks.length };
    } catch (err) {
      return {
        status: "failed",
        message: err instanceof Error ? err.message : String(err),
      };
    }
  };

  return {
    status: preview.isError ? "failed" : answer ? "ready" : "loading",
    blocked,
    creatorConnects: connects,
    creatorKey,
    everyServerRules: everyServerRulesWithoutAgentUse(answer?.entries ?? []),
    everyServerAgents: agents,
    agentPicker: agentPickerLimits(answer?.entries ?? []),
    // Agents' limits come from the preview, so they are offered only once it
    // has answered.
    agentsOffered: answer !== undefined,
    picked,
    setPicked: (picker, principalUrns) =>
      setPickedState((current) => ({
        ...current,
        [picker]: principalUrns.filter(
          (key) => picker !== "manage" || key !== creatorKey,
        ),
      })),
    canShare,
    nobodyCanConnect:
      answer !== undefined && nobodyCanConnect(answer.entries, picks, connects),
    validation: { ok: !preview.isPending && !blocked.manage },
    applyTo,
  };
}

/** The user-facing sentence for people and roles that could not be added. */
export function accessFailureMessage(
  outcome: Extract<NewServerAccessOutcome, { status: "failed" }>,
): string {
  return `MCP server added, but the people, roles or agents you picked could not be given access: ${outcome.message}. Add them from its Team access tab.`;
}
