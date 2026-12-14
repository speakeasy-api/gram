import { useIsSupportSession } from "@/hooks/useIsSupportSession";
import { useUserSessionIssuer } from "@gram/client/react-query/userSessionIssuer.js";

import { useOrganization } from "@/contexts/Auth";
import { useRBAC } from "@/hooks/useRBAC";

/**
 * Whether the viewer may register OAuth clients against an issuer or edit their
 * redirect URIs. Mirrors the server: a project-owned issuer needs
 * project:write on its project, and an organization-owned issuer, which every
 * project in the organization shares, needs org:admin.
 *
 * Reads false until the issuer has loaded, so write controls never flash in
 * for someone who cannot use them.
 */
export function useCanManageIssuerClients(
  issuerId: string | undefined,
  gramProject?: string,
): boolean {
  return useIssuerClientManagement(issuerId, gramProject).canManage;
}

/**
 * The same answer as `useCanManageIssuerClients`, plus whether it is final.
 * `resolved` is false while the issuer or the viewer's grants are still
 * loading, so copy that depends on the answer can wait instead of showing the
 * "no" it reads as in the meantime.
 */
export function useIssuerClientManagement(
  issuerId: string | undefined,
  gramProject?: string,
): { canManage: boolean; resolved: boolean } {
  const { hasScope, isLoading: grantsLoading } = useRBAC();
  const isSupportSession = useIsSupportSession();
  const organization = useOrganization();
  const issuerQuery = useUserSessionIssuer(
    { id: issuerId ?? "", gramProject },
    undefined,
    { enabled: Boolean(issuerId) },
  );

  const issuer = issuerQuery.data;
  if (!issuer) {
    // Nothing to load, or loading failed: the answer stays no.
    const resolved = !issuerId || issuerQuery.isError;
    return { canManage: false, resolved };
  }
  if (grantsLoading) return { canManage: false, resolved: false };
  if (isSupportSession) return { canManage: false, resolved: true };

  const canManage = issuer.projectId
    ? hasScope("project:write", issuer.projectId)
    : hasScope("org:admin", organization.id);
  return { canManage, resolved: true };
}
