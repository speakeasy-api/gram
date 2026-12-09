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
