import { useProject } from "@/contexts/Auth";
import { useRBAC } from "@/hooks/useRBAC";
import { getHttpStatusCode } from "@/lib/route-errors";
import { canViewConnectionActivity } from "@/pages/mcp-sessions/connection-health/access";
import { useProjectSuspectedProblems } from "@/pages/mcp-sessions/connection-health/api";
import { useConnectionHealthFlag } from "@/pages/mcp-sessions/connection-health/flag";
import type { ProjectSuspectedProblem } from "@/pages/mcp-sessions/connection-health/types";
import { useLogsEnabled } from "./home-widget-hooks";

/** Whether this viewer may ask for connection problems: the flag, logs not off and connection activity access. */
function useConnectionProblemsEligibility(): "pending" | "on" | "off" {
  const flag = useConnectionHealthFlag();
  const project = useProject();
  const logs = useLogsEnabled();
  const { hasScope, isLoading } = useRBAC();
  // Each gate: true, false, or undefined while unknown. Any known false wins.
  const gates = [
    flag === "pending" ? undefined : flag === "on",
    // An unreadable setting (no org:read) is not "off": the answer says.
    logs.pending ? undefined : !logs.off,
    isLoading ? undefined : canViewConnectionActivity(hasScope, project.id),
  ];
  if (gates.includes(false)) return "off";
  return gates.includes(undefined) ? "pending" : "on";
}

/**
 * The project's suspected MCP connection problems. `visible` is true once the
 * viewer is eligible, unless the API answers that they may not see them.
 * With `enabled` false nothing is read.
 */
export function useConnectionProblems(
  limit: number,
  enabled = true,
): {
  visible: boolean;
  problems: ProjectSuspectedProblem[];
  total: number;
  /** When the problems were read; links to Connection Logs end there. */
  asOf: Date;
  pending: boolean;
  /** A read is in flight, including a refresh behind cached rows. */
  fetching: boolean;
  error: boolean;
} {
  const eligibility = useConnectionProblemsEligibility();
  const on = enabled && eligibility === "on";
  const query = useProjectSuspectedProblems({ limit, enabled: on });
  // 404: connection health off for this organization; 403: this session may not read it.
  const status =
    on && query.isError ? getHttpStatusCode(query.error) : undefined;
  const off = status === 404 || status === 403;
  // A failed refetch keeps the last answer; use it only to keep a denial.
  const answer = on ? query.data : undefined;
  // Problems name other people: none with logging off or for own-scope readers.
  const denied =
    off ||
    (answer !== undefined &&
      (!answer.loggingEnabled || answer.viewerScope !== "all"));
  const error = on && query.isError && !denied;
  // Never show rows from a failed read.
  const shown = answer && !denied && !query.isError ? answer : undefined;
  return {
    visible: on && !denied,
    problems: shown?.problems ?? [],
    total: shown?.problemsTotal ?? 0,
    asOf: new Date(query.dataUpdatedAt),
    pending: (enabled && eligibility === "pending") || (on && query.isPending),
    fetching: on && query.isFetching,
    error,
  };
}
