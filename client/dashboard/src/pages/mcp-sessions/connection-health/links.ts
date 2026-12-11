import { mcpServerRouteParam } from "@/lib/sources";
import { mcpServerTabHref } from "@/pages/mcp/x/MCPServerDetailsRouting";
import type { useRoutes } from "@/routes";
import { logsSearch, PROBLEM_PARAM, type TimeRangePreset } from "./filters";
import type { ProjectSuspectedProblem, StepGroup } from "./types";

/** The page that lists the problem, opened on it where that page can. */
export function connectionProblemHref(
  routes: ReturnType<typeof useRoutes>,
  problem: ProjectSuspectedProblem,
  asOf: Date,
): string {
  const open = `?${PROBLEM_PARAM}=${encodeURIComponent(problem.id)}`;
  if (problem.server) {
    return `${mcpServerTabHref(routes, mcpServerRouteParam(problem.server), "sessions")}${open}`;
  }
  const issuer = problem.userSessionIssuerId;
  if (issuer && problem.part === "speakeasy") {
    return `${routes.mcpSessions.provider.overview.href(issuer)}${open}`;
  }
  if (issuer) {
    return `${routes.mcpSessions.provider.connectionLogs.href(issuer)}${logsSearch(problem.filters, asOf)}`;
  }
  return routes.mcpSessions.href();
}

/**
 * Where a problem's panel reads it, as its page does: the server's tab, else its MCP sign-in.
 * None without an MCP sign-in, which the panel needs.
 */
export function connectionProblemScope(
  problem: ProjectSuspectedProblem,
): { providerId: string; serverId?: string } | null {
  const providerId = problem.userSessionIssuerId;
  if (!providerId) return null;
  return problem.server
    ? { providerId, serverId: problem.server.id }
    : { providerId };
}

/** The client-admission refusals the API lists as denied clients. */
const DENIED_CLIENT_REASONS = [
  "cimd_admission_denied",
  "ai_tool_blocked",
  "client_not_cimd",
  "registration_disabled",
] as const;

/** The steps the API counts a refusal of the app at. */
const DENIED_CLIENT_STEPS: readonly StepGroup[] = [
  "connect",
  "sign_in",
  "sign_in_renewal",
];

/** Opens Connection Logs on the refusals the Denied clients list counts. */
export function deniedClientsSearch(range: TimeRangePreset, now: Date): string {
  return logsSearch(
    {
      range,
      outcomes: ["blocked"],
      steps: [...DENIED_CLIENT_STEPS],
      reasons: [...DENIED_CLIENT_REASONS],
    },
    now,
  );
}
