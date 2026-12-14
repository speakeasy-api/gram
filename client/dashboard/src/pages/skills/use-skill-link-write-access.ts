import { useProject } from "@/contexts/Auth";
import { hasScopeInGrants, useRBAC } from "@/hooks/useRBAC";
import type { Scope } from "@gram/client/models/components/rolegrant.js";
import type { SkillLinkTarget } from "./skill-links";

/** The scope and resource a change to a target's skill links is checked on. */
export type SkillLinkWriteCheck = {
  scope: Scope;
  resourceId: string;
  projectId: string;
};

/**
 * What the server checks before a target's skill links change: MCP write on
 * the server (its grants are keyed on the toolset it fronts), MCP write on the
 * gateway itself, and project write for the organization gateway.
 */
export function skillLinkWriteCheck(
  target: SkillLinkTarget,
  projectId: string,
  { grantResourceId }: { grantResourceId?: string } = {},
): SkillLinkWriteCheck {
  switch (target.kind) {
    case "mcp_server":
      return {
        scope: "mcp:write",
        resourceId: grantResourceId ?? target.mcpServerId,
        projectId,
      };
    case "meta_mcp_server":
      return {
        scope: "mcp:write",
        resourceId: target.metaMcpServerId,
        projectId,
      };
    case "organization_gateway":
      return { scope: "project:write", resourceId: projectId, projectId };
  }
}

/** Whether the caller may change which skills a target serves. */
export function useCanWriteSkillLinkTarget(
  target: SkillLinkTarget | undefined,
  options: { grantResourceId?: string } = {},
): boolean {
  const { grants, isLoading } = useRBAC();
  const project = useProject();
  if (isLoading || !grants || !target) return false;
  const check = skillLinkWriteCheck(target, project.id, options);
  return hasScopeInGrants(
    grants,
    check.scope,
    check.resourceId,
    check.projectId,
  );
}
