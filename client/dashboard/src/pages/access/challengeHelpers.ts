import type { AuthzChallenge } from "@gram/client/models/components/authzchallenge.js";
import type { ChallengeBucket } from "@gram/client/models/components/challengebucket.js";

type Reason = AuthzChallenge["reason"];

/** Keep only buckets that have a scope and a fully-specified resource. */
export function isDisplayableBucket(b: ChallengeBucket): boolean {
  return !!b.scope && !!b.resourceKind && !!b.resourceId;
}

/**
 * How a resolved challenge was resolved, in the admin's words, or null when
 * it is unresolved. A temporary grant says whether it still applies.
 */
export function resolutionSummary(
  row: Pick<
    ChallengeBucket,
    | "resolvedAt"
    | "resolutionType"
    | "resolutionRoleSlug"
    | "resolutionTemporaryGrant"
  >,
  now: Date,
  formatDeadline: (deadline: Date) => string,
): string | null {
  if (!row.resolvedAt) return null;
  switch (row.resolutionType) {
    case "role_assigned":
      return row.resolutionRoleSlug
        ? `Role assigned: ${row.resolutionRoleSlug}`
        : "Role assigned";
    case "dismissed":
      return "Dismissed";
    case "temporary_grant": {
      const grant = row.resolutionTemporaryGrant;
      if (!grant || grant.status === "revoked") {
        return "Temporary access, revoked";
      }
      // The fetched status goes stale while the page stays open; the
      // deadline decides once it passes.
      if (
        grant.status === "expired" ||
        !grant.expiresAt ||
        grant.expiresAt <= now
      ) {
        return "Temporary access, expired";
      }
      return `Temporary access · ends ${formatDeadline(grant.expiresAt)}`;
    }
    case undefined:
      return "Resolved";
    default:
      return "Resolved";
  }
}

/** Whether the challenge was answered by a temporary grant that still applies. */
export function hasActiveTemporaryGrant(
  row: Pick<ChallengeBucket, "resolutionType" | "resolutionTemporaryGrant">,
  now: Date,
): boolean {
  const grant = row.resolutionTemporaryGrant;
  return (
    row.resolutionType === "temporary_grant" &&
    grant?.status === "active" &&
    grant.expiresAt !== undefined &&
    grant.expiresAt > now
  );
}

export function getInitials(identifier: string): string {
  const name = identifier.split("@")[0] ?? identifier;
  return name.slice(0, 2).toUpperCase();
}

export function canAssignChallengeRole(
  challenge: Pick<ChallengeBucket, "principalType" | "principalUrn">,
): boolean {
  return (
    challenge.principalType === "user" && challenge.principalUrn !== "user:all"
  );
}

/** What a workload row says when the agent it signs in as cannot be named. */
const UNKNOWN_AGENT_LABEL = "Unknown agent";

/** Whether the challenge was refused to an agent or to a workload signed in as one. */
export function isAgentChallenge(
  challenge: Pick<ChallengeBucket, "principalType">,
): boolean {
  return (
    challenge.principalType === "agent" ||
    challenge.principalType === "workload"
  );
}

/**
 * The agent a challenge belongs to: the agent itself, or the agent a workload
 * signs in as, which the server resolves. Null for other principals and for a
 * workload whose agent is gone or was never assigned.
 */
export function challengeAgentId(
  challenge: Pick<
    ChallengeBucket,
    "principalType" | "principalUrn" | "agentId"
  >,
): string | null {
  if (challenge.principalType === "agent") {
    return challenge.agentId ?? challenge.principalUrn.replace(/^agent:/, "");
  }
  if (challenge.principalType === "workload") {
    return challenge.agentId ?? null;
  }
  return null;
}

/**
 * How an agent or workload challenge names its agent. `readable` says the
 * agent resolved through the roster the reader may open, which is what lets a
 * row link to it. A workload never shows its own identifier as the label: when
 * its agent cannot be named it reads as an unknown agent.
 */
export function challengeAgentDisplay(
  challenge: Pick<
    ChallengeBucket,
    "principalType" | "principalUrn" | "agentId"
  >,
  agentsById: ReadonlyMap<string, { name: string }> | undefined,
): { agentId: string | null; label: string; readable: boolean } {
  const agentId = challengeAgentId(challenge);
  const agent = agentId ? agentsById?.get(agentId) : undefined;
  if (agent && agentId) {
    return { agentId, label: agent.name || `agent:${agentId}`, readable: true };
  }
  if (challenge.principalType === "agent" && agentId) {
    return { agentId, label: `agent:${agentId}`, readable: false };
  }
  return { agentId, label: UNKNOWN_AGENT_LABEL, readable: false };
}

/**
 * The label of an agent or workload in the principal filter. Options are plain
 * text, so an agent that cannot be named carries what tells it apart: the
 * agent id it resolved to, or else the subject of the workload, which its row
 * shows in the tooltip. Two unknown agents never share an option label.
 */
export function challengeAgentFilterLabel(
  challenge: Pick<
    ChallengeBucket,
    "principalType" | "principalUrn" | "agentId"
  >,
  agentsById: ReadonlyMap<string, { name: string }> | undefined,
): string {
  const { agentId, label } = challengeAgentDisplay(challenge, agentsById);
  if (label !== UNKNOWN_AGENT_LABEL) return label;
  // Ids are UUIDv7, whose leading digits are a timestamp, so the tail is what
  // tells two of them apart.
  if (agentId) return `${UNKNOWN_AGENT_LABEL} (agent …${agentId.slice(-12)})`;
  // workload:<issuer uuid>:<subject>
  const [, issuer = "", ...rest] = challenge.principalUrn.split(":");
  const subject = rest.join(":");
  if (!issuer || !subject) {
    return `${UNKNOWN_AGENT_LABEL} (${challenge.principalUrn})`;
  }
  return `${UNKNOWN_AGENT_LABEL} (workload …${issuer.slice(-12)}:${subject})`;
}

export function principalDisplayName(
  userEmail: string | undefined,
  principalUrn: string,
): string {
  if (userEmail) return userEmail;
  if (principalUrn === "user:all") return "All users";
  return principalUrn;
}

export function reasonLabel(reason: Reason): string {
  switch (reason) {
    case "grant_matched":
      return "Access granted — a matching role permission was found.";
    case "no_grants":
      return "No permissions configured for this identity.";
    case "scope_unsatisfied":
      return "The identity's roles don't include this permission.";
    case "deny_grant":
      return "Access denied — a deny grant explicitly blocks this permission.";
    case "invalid_check":
      return "The authorization check was malformed or invalid.";
    case "rbac_skipped_apikey":
      return "API keys bypass role checks — access was allowed directly.";
    case "dev_override":
      return "Access allowed via a development override.";
    case "connection_owner_mismatch":
      return "This connection belongs to another member and works only for them.";
  }
  return "Authorization status unavailable.";
}

/**
 * Filter challenges by principal and scope. When a filter is "all", it is
 * not applied — all challenges pass through.
 */
export function scopeChallenges(
  challenges: AuthzChallenge[],
  principalFilter: string,
  scopeFilter: string,
): AuthzChallenge[] {
  let base = challenges;
  if (principalFilter !== "all") {
    base = base.filter(
      (c) => (c.userEmail ?? c.principalUrn) === principalFilter,
    );
  }
  if (scopeFilter !== "all") {
    base = base.filter((c) => c.scope === scopeFilter);
  }
  return base;
}

export type ChallengeCounts = {
  all: number;
  deny: number;
  allow: number;
  resolved: number;
};

/**
 * Compute pill counts from a list of challenges.
 * Resolved challenges are counted separately regardless of outcome.
 */
export function countChallenges(challenges: AuthzChallenge[]): ChallengeCounts {
  const c: ChallengeCounts = {
    all: challenges.length,
    deny: 0,
    allow: 0,
    resolved: 0,
  };
  for (const ch of challenges) {
    if (ch.resolvedAt) {
      c.resolved++;
    } else if (ch.outcome === "deny") {
      c.deny++;
    } else if (ch.outcome === "allow") {
      c.allow++;
    }
  }
  return c;
}
