import { useProject } from "@/contexts/Auth";
import { useRBAC } from "@/hooks/useRBAC";
import type { Scope } from "@gram/client/models/components/rolegrant.js";

/**
 * Whether the viewer reads every member's MCP connection activity in
 * projectId, as the server decides: Manage MCP servers on every server of the
 * project, or View tool logs. An empty id is never a project.
 */
export function canViewConnectionActivity(
  hasScope: (scope: Scope, resourceId?: string, projectId?: string) => boolean,
  projectId: string,
): boolean {
  if (!projectId) return false;
  return (
    hasScope("mcp:write", projectId, projectId) ||
    hasScope("log:read", projectId)
  );
}

/**
 * How much MCP connection activity the viewer reads across the active project:
 * everyone's ("all", canViewConnectionActivity), only their own ("own", any
 * member who can view the project), or none. A server's own tab may still
 * answer "all" to mcp:write on that server. Support and impersonated sessions
 * read by their grants too; the server hides people from them. "pending"
 * until permissions load; a failed permissions read counts as none.
 */
export type ConnectionHealthAccess = "pending" | "none" | "own" | "all";

export function useConnectionHealthAccess(): ConnectionHealthAccess {
  const project = useProject();
  const { hasScope, isLoading } = useRBAC();
  if (isLoading) return "pending";
  if (!project.id || !hasScope("project:read", project.id)) return "none";
  return canViewConnectionActivity(hasScope, project.id) ? "all" : "own";
}
