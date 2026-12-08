import { useOrganization } from "@/contexts/Auth";
import { useRBAC } from "@/hooks/useRBAC";
import * as authz from "@/lib/authz.gen";

/** Shown by a session length control the viewer cannot change. */
export const SESSION_LENGTH_ADMIN_ONLY =
  "Only org admins can change session length.";

/** Shown by a group of session limits the viewer cannot change. */
export const SESSION_LIMITS_ADMIN_ONLY =
  "Only org admins can change these settings.";

/**
 * Whether the viewer may change session limits: an MCP sign-in's session
 * length, or a Client's connection limits (pass no projectId; the
 * organization update saves those). Mirrors the
 * server, which requires org:admin for it even on a project's own MCP sign-in,
 * whose other settings project:write changes. A project's own MCP sign-in is
 * saved through that project, so pass its projectId to also require write
 * access to it.
 *
 * `resolved` is false while the viewer's grants load, so a note explaining a
 * "no" can wait instead of flashing in.
 */
export function useSessionLengthAccess(projectId?: string): {
  canChange: boolean;
  resolved: boolean;
} {
  const organization = useOrganization();
  const { can, isLoading } = useRBAC();
  const orgAdmin = can(authz.org(organization.id).admin());
  const projectWrite =
    projectId === undefined || can(authz.project(projectId).write());
  return {
    canChange: orgAdmin && projectWrite,
    resolved: !isLoading,
  };
}
